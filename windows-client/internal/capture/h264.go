package capture

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"
)

type FrameCallback func(annexBFrame []byte, encodeDuration time.Duration)

func FindFFmpeg() (string, error) {
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		for _, cand := range []string{
			filepath.Join(dir, "ffmpeg.exe"),
			filepath.Join(dir, "ffmpeg", "ffmpeg.exe"),
		} {
			if _, err := os.Stat(cand); err == nil {
				return cand, nil
			}
		}
	}
	if _, err := os.Stat("ffmpeg.exe"); err == nil {
		abs, _ := filepath.Abs("ffmpeg.exe")
		return abs, nil
	}
	if extracted, err := extractEmbeddedFFmpeg(); err == nil {
		return extracted, nil
	}
	p, err := exec.LookPath("ffmpeg")
	if err != nil {
		return "", fmt.Errorf("ffmpeg.exe not found beside executable or in PATH: %w", err)
	}
	return p, nil
}

// DetectBestEncoder probes NVIDIA NVENC -> Intel QSV -> AMD AMF -> libx264.
func DetectBestEncoder(ffmpegBin string) string {
	candidates := []string{"h264_nvenc", "h264_qsv", "h264_amf", "libx264"}
	for _, enc := range candidates {
		cmd := exec.Command(
			ffmpegBin, "-hide_banner", "-loglevel", "error",
			"-f", "lavfi", "-i", "color=c=black:s=128x128:r=30",
			"-frames:v", "1", "-c:v", enc, "-f", "null", "-",
		)
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		if err := cmd.Run(); err == nil {
			return enc
		}
	}
	return "libx264"
}

func encoderArgs(encoder string, fps, bitrateMbps int) []string {
	br := fmt.Sprintf("%dM", bitrateMbps)
	maxBr := fmt.Sprintf("%dM", bitrateMbps+2)
	switch encoder {
	case "h264_nvenc":
		return []string{
			"-c:v", "h264_nvenc",
			"-preset", "p1",
			"-tune", "ull",
			"-zerolatency", "1",
			"-profile:v", "baseline",
			"-b:v", br, "-maxrate", maxBr, "-bufsize", br,
			"-g", strconv.Itoa(fps),
		}
	case "h264_qsv":
		return []string{
			"-c:v", "h264_qsv",
			"-preset", "veryfast",
			"-profile:v", "baseline",
			"-b:v", br,
			"-g", strconv.Itoa(fps),
		}
	case "h264_amf":
		return []string{
			"-c:v", "h264_amf",
			"-usage", "ultralowlatency",
			"-quality", "speed",
			"-profile:v", "baseline",
			"-b:v", br,
			"-g", strconv.Itoa(fps),
		}
	default:
		return []string{
			"-c:v", "libx264",
			"-preset", "superfast",
			"-tune", "zerolatency",
			"-profile:v", "high",
			"-x264-params", fmt.Sprintf("annexb=1:repeat-headers=1:aud=1:slices=1:keyint=%d:min-keyint=%d:qcomp=0.8", fps, fps),
			"-crf", "16",
			"-maxrate", br, "-bufsize", maxBr,
			"-g", strconv.Itoa(fps),
		}
	}
}

type H264Streamer struct {
	ffmpegBin string
	encoder   string
	onFrame   FrameCallback

	mu      sync.Mutex
	cmd     *exec.Cmd
	running bool
}

func NewH264Streamer(ffmpegBin, encoder string, onFrame FrameCallback) *H264Streamer {
	return &H264Streamer{
		ffmpegBin: ffmpegBin,
		encoder:   encoder,
		onFrame:   onFrame,
	}
}

func (s *H264Streamer) Start(srcW, srcH, width, height, fps, bitrateMbps int) error {
	s.Stop()
	s.mu.Lock()
	defer s.mu.Unlock()

	if fps < 15 {
		fps = 15
	} else if fps > 120 {
		fps = 120
	}
	if bitrateMbps < 2 {
		bitrateMbps = 2
	} else if bitrateMbps > 25 {
		bitrateMbps = 25
	}

	args := []string{
		"-hide_banner", "-loglevel", "warning",
		"-fflags", "nobuffer", "-flags", "low_delay",
		"-f", "gdigrab",
		"-framerate", strconv.Itoa(fps),
		"-offset_x", "0", "-offset_y", "0",
		"-video_size", fmt.Sprintf("%dx%d", srcW, srcH),
		"-draw_mouse", "1",
		"-i", "desktop",
	}
	if width != srcW || height != srcH {
		args = append(args, "-vf", fmt.Sprintf("scale=%d:%d:flags=lanczos:force_original_aspect_ratio=decrease,pad=%d:%d:(ow-iw)/2:(oh-ih)/2", width, height, width, height))
	}
	args = append(args, "-pix_fmt", "yuv420p")
	args = append(args, encoderArgs(s.encoder, fps, bitrateMbps)...)
	args = append(args, "-f", "h264", "pipe:1")

	cmd := exec.Command(s.ffmpegBin, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}

	s.cmd = cmd
	s.running = true
	log.Printf("[Capture] Started %dx%d @ %dFPS (%dMbps) using %s", width, height, fps, bitrateMbps, s.encoder)

	go s.readLoop(cmd, stdout)
	return nil
}

func (s *H264Streamer) Stop() {
	s.mu.Lock()
	s.running = false
	cmd := s.cmd
	s.cmd = nil
	s.mu.Unlock()

	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}
}

func findStartCode(buf []byte, from int) (idx int, codeLen int) {
	if from >= len(buf) {
		return -1, 0
	}
	sub := buf[from:]
	i3 := bytes.Index(sub, []byte{0, 0, 1})
	if i3 < 0 {
		return -1, 0
	}
	abs := from + i3
	if abs > 0 && buf[abs-1] == 0 {
		return abs - 1, 4
	}
	return abs, 3
}

// readLoop splits raw Annex-B H.264 stream into Access Units (frames) on AUD / IDR / Slice boundaries.
func (s *H264Streamer) readLoop(cmd *exec.Cmd, r io.Reader) {
	buf := make([]byte, 0, 512*1024)
	tmp := make([]byte, 65536)
	lastFrameTime := time.Now()

	for {
		n, err := r.Read(tmp)
		if n > 0 {
			buf = append(buf, tmp[:n]...)
			for {
				idx1, cl1 := findStartCode(buf, 0)
				if idx1 < 0 {
					break
				}
				if idx1 > 0 {
					buf = buf[idx1:]
				}
				searchFrom := cl1
				frameEnd := -1
				hasSlice := false
				for {
					if searchFrom >= len(buf) {
						break
					}
					nalType := buf[searchFrom] & 0x1F
					if nalType == 1 || nalType == 5 {
						hasSlice = true
					}
					nextIdx, nextCl := findStartCode(buf, searchFrom)
					if nextIdx < 0 {
						break
					}
					var nextNalType uint8
					if nextIdx+nextCl < len(buf) {
						nextNalType = buf[nextIdx+nextCl] & 0x1F
					}
					if hasSlice && (nextNalType == 9 || nextNalType == 7) {
						frameEnd = nextIdx
						break
					}
					searchFrom = nextIdx + nextCl
				}
				if frameEnd <= 0 {
					break
				}
				frame := make([]byte, frameEnd)
				copy(frame, buf[:frameEnd])
				buf = buf[frameEnd:]

				now := time.Now()
				dur := now.Sub(lastFrameTime)
				lastFrameTime = now
				s.onFrame(frame, dur)
			}
		}
		if err != nil {
			break
		}
	}
}
