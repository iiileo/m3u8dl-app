package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	appffmpeg "m3u8dl/internal/ffmpeg"
	"m3u8dl/internal/hls"

	"github.com/wailsapp/wails/v3/pkg/application"
)

func init() {
	application.RegisterEvent[hls.Progress]("download:progress")
	application.RegisterEvent[appffmpeg.Status]("ffmpeg:status")
}

type DownloadOptions struct {
	URL         string `json:"url"`
	Output      string `json:"output"`
	Concurrency int    `json:"concurrency"`
}

type DownloadService struct {
	mu           sync.Mutex
	cancel       context.CancelFunc
	busy         bool
	ffmpegBusy   bool
	ffmpegCancel context.CancelFunc
}

func (s *DownloadService) DefaultOutput() string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	name := fmt.Sprintf("video_%s.mp4", time.Now().Format("20060102_150405"))
	return filepath.Join(home, "Downloads", name)
}

func (s *DownloadService) PickSavePath(suggested string) (string, error) {
	if suggested == "" {
		suggested = s.DefaultOutput()
	}
	filename := filepath.Base(suggested)
	dir := filepath.Dir(suggested)
	result, err := application.Get().Dialog.SaveFile().
		SetMessage("选择保存位置").
		SetFilename(filename).
		CanCreateDirectories(true).
		SetDirectory(dir).
		AddFilter("MP4", "*.mp4").
		AddFilter("所有文件", "*").
		PromptForSingleSelection()
	if err != nil {
		return "", err
	}
	return result, nil
}

func (s *DownloadService) IsRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.busy
}

func (s *DownloadService) FFmpegStatus() appffmpeg.Status {
	return appffmpeg.Probe()
}

func (s *DownloadService) EnsureFFmpeg() error {
	s.mu.Lock()
	if s.ffmpegBusy {
		s.mu.Unlock()
		return nil
	}
	status := appffmpeg.Probe()
	if status.State == appffmpeg.StateReady {
		s.mu.Unlock()
		s.emitFFmpeg(status)
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	s.ffmpegBusy = true
	s.ffmpegCancel = cancel
	s.mu.Unlock()

	s.emitFFmpeg(appffmpeg.Status{
		State:    appffmpeg.StateDownloading,
		Path:     status.Path,
		Platform: status.Platform,
		Message:  "正在下载…",
		Percent:  0,
	})

	go func() {
		defer func() {
			s.mu.Lock()
			s.ffmpegBusy = false
			s.ffmpegCancel = nil
			s.mu.Unlock()
		}()

		path, err := appffmpeg.Ensure(ctx, func(message string, percent float64) {
			s.emitFFmpeg(appffmpeg.Status{
				State:    appffmpeg.StateDownloading,
				Path:     status.Path,
				Platform: status.Platform,
				Message:  message,
				Percent:  percent,
			})
		})
		if err != nil {
			if ctx.Err() != nil {
				s.emitFFmpeg(appffmpeg.Status{
					State:    appffmpeg.StateMissing,
					Path:     status.Path,
					Platform: status.Platform,
					Message:  "已取消下载",
				})
				return
			}
			s.emitFFmpeg(appffmpeg.Status{
				State:    appffmpeg.StateError,
				Path:     status.Path,
				Platform: status.Platform,
				Message:  err.Error(),
			})
			return
		}
		s.emitFFmpeg(appffmpeg.Status{
			State:    appffmpeg.StateReady,
			Path:     path,
			Platform: status.Platform,
			Message:  "已就绪",
			Percent:  100,
		})
	}()

	return nil
}

func (s *DownloadService) emitFFmpeg(status appffmpeg.Status) {
	application.Get().Event.Emit("ffmpeg:status", status)
}

func (s *DownloadService) Start(opt DownloadOptions) error {
	s.mu.Lock()
	if s.busy {
		s.mu.Unlock()
		return fmt.Errorf("当前已有任务在下载")
	}
	url := strings.TrimSpace(opt.URL)
	if url == "" {
		s.mu.Unlock()
		return fmt.Errorf("请先填写链接")
	}
	output := strings.TrimSpace(opt.Output)
	if output == "" {
		output = s.DefaultOutput()
	}
	if !strings.HasSuffix(strings.ToLower(output), ".mp4") {
		if strings.HasSuffix(strings.ToLower(output), ".ts") {
			output = strings.TrimSuffix(output, filepath.Ext(output)) + ".mp4"
		} else {
			output += ".mp4"
		}
	}
	concurrency := opt.Concurrency
	if concurrency <= 0 {
		concurrency = 8
	}

	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.busy = true
	s.mu.Unlock()

	go func() {
		defer func() {
			s.mu.Lock()
			s.busy = false
			s.cancel = nil
			s.mu.Unlock()
		}()

		dl := hls.NewDownloader()
		err := dl.Run(ctx, hls.Options{
			URL:         url,
			Output:      output,
			Concurrency: concurrency,
			OnProgress: func(p hls.Progress) {
				application.Get().Event.Emit("download:progress", p)
			},
		})
		if err != nil && ctx.Err() == nil {
			application.Get().Event.Emit("download:progress", hls.Progress{
				Status:  hls.StatusError,
				Message: err.Error(),
			})
		}
	}()

	return nil
}

func (s *DownloadService) Cancel() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		s.cancel()
	}
}

func (s *DownloadService) OpenOutput(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("路径为空")
	}
	return application.Get().Env.OpenFileManager(path, true)
}
