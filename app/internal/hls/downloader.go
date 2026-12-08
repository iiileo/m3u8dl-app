package hls

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	appffmpeg "m3u8dl/internal/ffmpeg"
)

type Status string

const (
	StatusIdle        Status = "idle"
	StatusParsing     Status = "parsing"
	StatusDownloading Status = "downloading"
	StatusMerging     Status = "merging"
	StatusDone        Status = "done"
	StatusError       Status = "error"
	StatusCancelled   Status = "cancelled"
)

type Progress struct {
	Status     Status  `json:"status"`
	Total      int     `json:"total"`
	Completed  int     `json:"completed"`
	Percent    float64 `json:"percent"`
	Bytes      int64   `json:"bytes"`
	Speed      string  `json:"speed"`
	Message    string  `json:"message"`
	OutputPath string  `json:"outputPath"`
}

type Options struct {
	URL         string
	Output      string
	Concurrency int
	Headers     map[string]string
	OnProgress  func(Progress)
}

type Downloader struct {
	client *http.Client
}

func NewDownloader() *Downloader {
	return &Downloader{
		client: &http.Client{Timeout: 60 * time.Second},
	}
}

func (d *Downloader) Run(ctx context.Context, opt Options) error {
	if opt.URL == "" {
		return fmt.Errorf("m3u8 URL 不能为空")
	}
	if opt.Output == "" {
		return fmt.Errorf("输出路径不能为空")
	}
	if opt.Concurrency <= 0 {
		opt.Concurrency = 8
	}
	if opt.Concurrency > 64 {
		opt.Concurrency = 64
	}

	emit := func(p Progress) {
		if opt.OnProgress != nil {
			opt.OnProgress(p)
		}
	}

	emit(Progress{Status: StatusParsing, Message: "正在读取列表…"})

	base, err := url.Parse(opt.URL)
	if err != nil {
		return fmt.Errorf("无效 URL: %w", err)
	}

	pl, err := d.fetchPlaylist(ctx, opt.URL, base, opt.Headers)
	if err != nil {
		return err
	}
	if pl.IsMaster {
		v := pl.BestVariant()
		if v == nil {
			return fmt.Errorf("主播放列表没有可用码率")
		}
		emit(Progress{
			Status:  StatusParsing,
			Message: fmt.Sprintf("已选清晰度 %s", orDefault(v.Resolution, fmt.Sprintf("%d kbps", v.Bandwidth/1000))),
		})
		mediaBase, err := url.Parse(v.URI)
		if err != nil {
			return err
		}
		pl, err = d.fetchPlaylist(ctx, v.URI, mediaBase, opt.Headers)
		if err != nil {
			return err
		}
		if pl.IsMaster {
			return fmt.Errorf("嵌套主播放列表暂不支持")
		}
	}

	total := len(pl.Segments)
	if total == 0 {
		return fmt.Errorf("没有可下载的分片")
	}

	tmpDir, err := os.MkdirTemp("", "m3u8dl-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)

	var (
		completed atomic.Int32
		bytesDown atomic.Int64
		start     = time.Now()
		keyCache  sync.Map
		errOnce   sync.Once
		firstErr  error
		fail      = func(e error) {
			errOnce.Do(func() { firstErr = e })
		}
	)

	emit(Progress{
		Status:    StatusDownloading,
		Total:     total,
		Completed: 0,
		Percent:   0,
		Message:   fmt.Sprintf("共 %d 段，开始下载", total),
	})

	jobs := make(chan int, total)
	var wg sync.WaitGroup
	workers := opt.Concurrency
	if workers > total {
		workers = total
	}
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if ctx.Err() != nil {
					fail(ctx.Err())
					return
				}
				seg := pl.Segments[idx]
				data, err := d.downloadSegment(ctx, seg, opt.Headers, &keyCache)
				if err != nil {
					fail(fmt.Errorf("分片 %d: %w", idx, err))
					return
				}
				path := filepath.Join(tmpDir, fmt.Sprintf("%08d.ts", idx))
				if err := os.WriteFile(path, data, 0o644); err != nil {
					fail(err)
					return
				}
				n := int(completed.Add(1))
				b := bytesDown.Add(int64(len(data)))
				elapsed := time.Since(start).Seconds()
				speed := float64(b) / maxFloat(elapsed, 0.001)
				emit(Progress{
					Status:    StatusDownloading,
					Total:     total,
					Completed: n,
					Percent:   float64(n) / float64(total) * 100,
					Bytes:     b,
					Speed:     formatSpeed(speed),
					Message:   fmt.Sprintf("已下载 %d / %d", n, total),
				})
			}
		}()
	}

	for i := range pl.Segments {
		select {
		case <-ctx.Done():
			close(jobs)
			wg.Wait()
			emit(Progress{Status: StatusCancelled, Message: "已停止，临时文件已清理"})
			return ctx.Err()
		case jobs <- i:
		}
		if firstErr != nil {
			break
		}
	}
	close(jobs)
	wg.Wait()

	if ctx.Err() != nil {
		emit(Progress{Status: StatusCancelled, Message: "已停止，临时文件已清理"})
		return ctx.Err()
	}
	if firstErr != nil {
		emit(Progress{Status: StatusError, Message: firstErr.Error()})
		return firstErr
	}

	emit(Progress{
		Status:    StatusMerging,
		Total:     total,
		Completed: total,
		Percent:   100,
		Bytes:     bytesDown.Load(),
		Message:   "正在拼接…",
	})

	output := ensureMP4Ext(opt.Output)
	if err := os.MkdirAll(filepath.Dir(output), 0o755); err != nil {
		return err
	}

	mergedTS := filepath.Join(tmpDir, "merged.ts")
	if err := mergeSegments(tmpDir, total, pl.MapURI, mergedTS, opt.Headers, d, ctx); err != nil {
		emit(Progress{Status: StatusError, Message: err.Error()})
		return err
	}

	ffmpegBin, err := appffmpeg.Ensure(ctx, func(message string, percent float64) {
		emit(Progress{
			Status:    StatusMerging,
			Total:     total,
			Completed: total,
			Percent:   percent,
			Bytes:     bytesDown.Load(),
			Message:   message,
		})
	})
	if err != nil {
		emit(Progress{Status: StatusError, Message: err.Error()})
		return err
	}

	emit(Progress{
		Status:    StatusMerging,
		Total:     total,
		Completed: total,
		Percent:   100,
		Bytes:     bytesDown.Load(),
		Message:   "正在导出 MP4…",
	})
	if err := appffmpeg.RemuxToMP4(ctx, ffmpegBin, mergedTS, output); err != nil {
		emit(Progress{Status: StatusError, Message: err.Error()})
		return err
	}

	emit(Progress{
		Status:     StatusDone,
		Total:      total,
		Completed:  total,
		Percent:    100,
		Bytes:      bytesDown.Load(),
		Speed:      formatSpeed(float64(bytesDown.Load()) / maxFloat(time.Since(start).Seconds(), 0.001)),
		Message:    "已保存",
		OutputPath: output,
	})
	return nil
}

func (d *Downloader) fetchPlaylist(ctx context.Context, rawURL string, base *url.URL, headers map[string]string) (*Playlist, error) {
	body, err := d.getBytes(ctx, rawURL, headers)
	if err != nil {
		return nil, fmt.Errorf("获取播放列表失败: %w", err)
	}
	return ParsePlaylist(string(body), base)
}

func (d *Downloader) downloadSegment(ctx context.Context, seg Segment, headers map[string]string, keyCache *sync.Map) ([]byte, error) {
	data, err := d.getBytes(ctx, seg.URI, headers)
	if err != nil {
		return nil, err
	}
	if seg.Key == nil || seg.Key.Method == KeyNone {
		return data, nil
	}
	if seg.Key.Method != KeyAES128 {
		return nil, fmt.Errorf("不支持的加密方式: %s", seg.Key.Method)
	}
	key, err := d.loadKey(ctx, seg.Key.URI, headers, keyCache)
	if err != nil {
		return nil, err
	}
	iv := seg.Key.IV
	if iv == nil {
		iv = defaultIV(seg.Seq)
	}
	return decryptAES128(data, key, iv)
}

func (d *Downloader) loadKey(ctx context.Context, keyURL string, headers map[string]string, cache *sync.Map) ([]byte, error) {
	if v, ok := cache.Load(keyURL); ok {
		return v.([]byte), nil
	}
	key, err := d.getBytes(ctx, keyURL, headers)
	if err != nil {
		return nil, fmt.Errorf("下载密钥失败: %w", err)
	}
	if len(key) != 16 {
		return nil, fmt.Errorf("密钥长度异常: %d", len(key))
	}
	actual, _ := cache.LoadOrStore(keyURL, key)
	return actual.([]byte), nil
}

func (d *Downloader) getBytes(ctx context.Context, rawURL string, headers map[string]string) ([]byte, error) {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := d.client.Do(req)
		if err != nil {
			lastErr = err
			time.Sleep(time.Duration(attempt+1) * 300 * time.Millisecond)
			continue
		}
		body, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}
		if resp.StatusCode >= 400 {
			lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
			time.Sleep(time.Duration(attempt+1) * 300 * time.Millisecond)
			continue
		}
		return body, nil
	}
	return nil, lastErr
}

func mergeSegments(tmpDir string, total int, mapURI, output string, headers map[string]string, d *Downloader, ctx context.Context) error {
	out, err := os.Create(output)
	if err != nil {
		return err
	}
	defer out.Close()

	if mapURI != "" {
		initData, err := d.getBytes(ctx, mapURI, headers)
		if err != nil {
			return fmt.Errorf("下载 init 分片失败: %w", err)
		}
		if _, err := out.Write(initData); err != nil {
			return err
		}
	}

	for i := 0; i < total; i++ {
		path := filepath.Join(tmpDir, fmt.Sprintf("%08d.ts", i))
		f, err := os.Open(path)
		if err != nil {
			return fmt.Errorf("读取分片 %d 失败: %w", i, err)
		}
		_, copyErr := io.Copy(out, f)
		f.Close()
		if copyErr != nil {
			return copyErr
		}
	}
	return nil
}

func formatSpeed(bps float64) string {
	const (
		kb = 1024
		mb = 1024 * 1024
	)
	switch {
	case bps >= mb:
		return fmt.Sprintf("%.2f MB/s", bps/mb)
	case bps >= kb:
		return fmt.Sprintf("%.1f KB/s", bps/kb)
	default:
		return fmt.Sprintf("%.0f B/s", bps)
	}
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func ensureMP4Ext(path string) string {
	lower := strings.ToLower(path)
	switch {
	case strings.HasSuffix(lower, ".mp4"):
		return path
	case strings.HasSuffix(lower, ".ts"):
		return strings.TrimSuffix(path, filepath.Ext(path)) + ".mp4"
	default:
		return path + ".mp4"
	}
}
