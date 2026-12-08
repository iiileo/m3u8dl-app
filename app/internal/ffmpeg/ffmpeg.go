package ffmpeg

import (
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	proxyPrefix = "https://edgeone.gh-proxy.org/"
	releaseTag  = "b6.1.1"
	releaseBase = "https://github.com/eugeneware/ffmpeg-static/releases/download/" + releaseTag + "/"
)

// DirName is the on-disk folder that stores platform ffmpeg binaries.
const DirName = "ffmpeg"

type ProgressFunc func(message string, percent float64)

type State string

const (
	StateMissing     State = "missing"
	StateReady       State = "ready"
	StateDownloading State = "downloading"
	StateError       State = "error"
)

type Status struct {
	State    State   `json:"state"`
	Path     string  `json:"path"`
	Platform string  `json:"platform"`
	Message  string  `json:"message"`
	Percent  float64 `json:"percent"`
}

// Probe reports whether the local platform ffmpeg binary is available.
func Probe() Status {
	path, err := BinaryPath()
	if err != nil {
		return Status{
			State:    StateError,
			Platform: platformKey(),
			Message:  err.Error(),
		}
	}
	st, err := os.Stat(path)
	if err != nil || st.Size() <= 1024*1024 {
		return Status{
			State:    StateMissing,
			Path:     path,
			Platform: platformKey(),
			Message:  "未安装",
		}
	}
	return Status{
		State:    StateReady,
		Path:     path,
		Platform: platformKey(),
		Message:  "已就绪",
		Percent:  100,
	}
}

func platformKey() string {
	arch := runtime.GOARCH
	if arch == "amd64" {
		arch = "x64"
	}
	return runtime.GOOS + "-" + arch
}

func assetName() (string, error) {
	switch {
	case runtime.GOOS == "darwin" && runtime.GOARCH == "arm64":
		return "ffmpeg-darwin-arm64.gz", nil
	case runtime.GOOS == "darwin" && runtime.GOARCH == "amd64":
		return "ffmpeg-darwin-x64.gz", nil
	case runtime.GOOS == "linux" && runtime.GOARCH == "arm64":
		return "ffmpeg-linux-arm64.gz", nil
	case runtime.GOOS == "linux" && runtime.GOARCH == "amd64":
		return "ffmpeg-linux-x64.gz", nil
	case runtime.GOOS == "windows" && runtime.GOARCH == "amd64":
		return "ffmpeg-win32-x64.gz", nil
	default:
		return "", fmt.Errorf("当前平台暂不支持自动下载 ffmpeg: %s/%s", runtime.GOOS, runtime.GOARCH)
	}
}

func binaryName() string {
	if runtime.GOOS == "windows" {
		return "ffmpeg.exe"
	}
	return "ffmpeg"
}

// BaseDir returns the app-managed ffmpeg root directory.
// Layout: <base>/<os>-<arch>/ffmpeg
// Preference: ./ffmpeg (app cwd) → next to executable → user config.
func BaseDir() (string, error) {
	if wd, err := os.Getwd(); err == nil {
		dir := filepath.Join(wd, DirName)
		if writableDir(dir) {
			return dir, nil
		}
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Join(filepath.Dir(exe), DirName)
		if writableDir(dir) {
			return dir, nil
		}
	}
	cfg, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cfg, "m3u8dl", DirName), nil
}

func PlatformDir() (string, error) {
	base, err := BaseDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, platformKey()), nil
}

func BinaryPath() (string, error) {
	dir, err := PlatformDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, binaryName()), nil
}

func writableDir(dir string) bool {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false
	}
	probe := filepath.Join(dir, ".write_test")
	if err := os.WriteFile(probe, []byte("ok"), 0o644); err != nil {
		return false
	}
	_ = os.Remove(probe)
	return true
}

// Ensure makes sure a platform ffmpeg binary exists locally, downloading via
// edgeone gh-proxy when missing.
func Ensure(ctx context.Context, onProgress ProgressFunc) (string, error) {
	path, err := BinaryPath()
	if err != nil {
		return "", err
	}
	if st, err := os.Stat(path); err == nil && st.Size() > 1024*1024 {
		if err := os.Chmod(path, 0o755); err != nil && runtime.GOOS != "windows" {
			return "", err
		}
		return path, nil
	}

	asset, err := assetName()
	if err != nil {
		return "", err
	}
	if onProgress != nil {
		onProgress("首次使用，正在准备转换组件…", 0)
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}

	url := proxyPrefix + releaseBase + asset
	tmp := path + ".download"
	if err := downloadFile(ctx, url, tmp, onProgress); err != nil {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("下载 ffmpeg 失败: %w", err)
	}
	if err := gunzipFile(tmp, path); err != nil {
		_ = os.Remove(tmp)
		_ = os.Remove(path)
		return "", fmt.Errorf("解压 ffmpeg 失败: %w", err)
	}
	_ = os.Remove(tmp)
	if err := os.Chmod(path, 0o755); err != nil && runtime.GOOS != "windows" {
		return "", err
	}
	if onProgress != nil {
		onProgress("转换组件已就绪", 100)
	}
	return path, nil
}

func downloadFile(ctx context.Context, url, dest string, onProgress ProgressFunc) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 10 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	defer out.Close()

	var written int64
	total := resp.ContentLength
	buf := make([]byte, 32*1024)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, err := out.Write(buf[:n]); err != nil {
				return err
			}
			written += int64(n)
			if onProgress != nil && total > 0 {
				pct := float64(written) / float64(total) * 100
				onProgress(fmt.Sprintf("准备转换组件 %.0f%%", pct), pct)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return nil
}

func gunzipFile(src, dest string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	zr, err := gzip.NewReader(in)
	if err != nil {
		return err
	}
	defer zr.Close()

	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	defer out.Close()

	_, err = io.Copy(out, zr)
	return err
}

// RemuxToMP4 remuxes an MPEG-TS (or fMP4 concat) file into MP4 without re-encoding.
func RemuxToMP4(ctx context.Context, ffmpegBin, input, output string) error {
	if err := os.MkdirAll(filepath.Dir(output), 0o755); err != nil {
		return err
	}
	tmpOut := output + ".partial.mp4"
	_ = os.Remove(tmpOut)

	attempts := [][]string{
		{"-y", "-loglevel", "error", "-i", input, "-c", "copy", "-bsf:a", "aac_adtstoasc", "-movflags", "+faststart", tmpOut},
		{"-y", "-loglevel", "error", "-i", input, "-c", "copy", "-movflags", "+faststart", tmpOut},
	}

	var lastErr error
	for _, args := range attempts {
		_ = os.Remove(tmpOut)
		cmd := exec.CommandContext(ctx, ffmpegBin, args...)
		out, err := cmd.CombinedOutput()
		if err == nil {
			_ = os.Remove(output)
			if err := os.Rename(tmpOut, output); err != nil {
				_ = os.Remove(tmpOut)
				return err
			}
			return nil
		}
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		lastErr = fmt.Errorf("%s", msg)
	}
	_ = os.Remove(tmpOut)
	return fmt.Errorf("ffmpeg 转封装失败: %w", lastErr)
}
