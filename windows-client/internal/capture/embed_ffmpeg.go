package capture

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"io"
	"os"
	"path/filepath"
)

//go:embed ffmpeg.exe.gz
var embeddedFFmpegGz []byte

func extractEmbeddedFFmpeg() (string, error) {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		base = os.TempDir()
	}
	dir := filepath.Join(base, "YuanChengV1")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", err
	}
	target := filepath.Join(dir, "ffmpeg.exe")
	if info, err := os.Stat(target); err == nil && info.Size() > 1024*1024 {
		return target, nil
	}

	gz, err := gzip.NewReader(bytes.NewReader(embeddedFFmpegGz))
	if err != nil {
		return "", err
	}
	defer gz.Close()

	tmp := target + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(f, gz); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return "", err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	if err := os.Rename(tmp, target); err != nil {
		return "", err
	}
	return target, nil
}
