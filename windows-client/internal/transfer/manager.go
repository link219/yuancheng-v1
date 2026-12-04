package transfer

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/pion/webrtc/v4"
)

const chunkSize = 64 * 1024

type ControlMsg struct {
	Type    string     `json:"type"`
	ID      string     `json:"id,omitempty"`
	Path    string     `json:"path,omitempty"`
	RelPath string     `json:"relPath,omitempty"`
	DestDir string     `json:"destDir,omitempty"`
	Size    int64      `json:"size,omitempty"`
	IsDir   bool       `json:"isDir,omitempty"`
	Entries []DirEntry `json:"entries,omitempty"`
	OK      bool       `json:"ok,omitempty"`
	Error   string     `json:"error,omitempty"`
}

type DirEntry struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	IsDir bool   `json:"isDir"`
	Size  int64  `json:"size"`
}

type ProgressEvent struct {
	Direction string `json:"direction"` // send, recv
	RelPath   string `json:"relPath"`
	DoneBytes int64  `json:"doneBytes"`
	TotalBytes int64 `json:"totalBytes"`
	Completed bool   `json:"completed"`
	Error     string `json:"error,omitempty"`
}

type incomingFile struct {
	relPath string
	dest    string
	size    int64
	written int64
	file    *os.File
}

type Manager struct {
	SaveRoot   string
	OnProgress func(ProgressEvent)
	OnDirList  func(path string, entries []DirEntry, err string)

	mu      sync.Mutex
	dc      *webrtc.DataChannel
	sendMu  sync.Mutex
	inFiles map[string]*incomingFile
}

func NewManager(saveRoot string) *Manager {
	if saveRoot == "" {
		home, _ := os.UserHomeDir()
		saveRoot = filepath.Join(home, "Downloads", "YuanCheng")
	}
	_ = os.MkdirAll(saveRoot, 0o755)
	return &Manager{
		SaveRoot: saveRoot,
		inFiles:  make(map[string]*incomingFile),
	}
}

func (m *Manager) BindChannel(dc *webrtc.DataChannel) {
	m.mu.Lock()
	m.dc = dc
	m.mu.Unlock()

	dc.OnMessage(func(msg webrtc.DataChannelMessage) {
		if !msg.IsString {
			m.handleBinaryChunk(msg.Data)
			return
		}
		var ctrl ControlMsg
		if json.Unmarshal(msg.Data, &ctrl) != nil {
			return
		}
		switch ctrl.Type {
		case "ls_req":
			m.handleListDir(ctrl.Path)
		case "ls_resp":
			if m.OnDirList != nil {
				m.OnDirList(ctrl.Path, ctrl.Entries, ctrl.Error)
			}
		case "pull_req":
			go func(p string, isDir bool) {
				if isDir {
					_ = m.SendFolder(p, "")
				} else {
					_ = m.SendFile(p, filepath.Base(p), "")
				}
			}(ctrl.Path, ctrl.IsDir)
		case "file_start":
			m.handleFileStart(ctrl)
		case "file_end":
			m.handleFileEnd(ctrl.ID)
		}
	})
}

func (m *Manager) sendJSON(v ControlMsg) error {
	m.mu.Lock()
	dc := m.dc
	m.mu.Unlock()
	if dc == nil || dc.ReadyState() != webrtc.DataChannelStateOpen {
		return fmt.Errorf("file-transfer datachannel not open")
	}
	raw, _ := json.Marshal(v)
	m.sendMu.Lock()
	defer m.sendMu.Unlock()
	return dc.SendText(string(raw))
}

func (m *Manager) sendChunk(id string, data []byte) error {
	m.mu.Lock()
	dc := m.dc
	m.mu.Unlock()
	if dc == nil || dc.ReadyState() != webrtc.DataChannelStateOpen {
		return fmt.Errorf("file-transfer datachannel not open")
	}
	// Backpressure if WebRTC SCTP buffer > 1MB
	for dc.BufferedAmount() > 1024*1024 {
		if dc.ReadyState() != webrtc.DataChannelStateOpen {
			return fmt.Errorf("datachannel closed")
		}
	}
	idBytes := []byte(id)
	pkt := make([]byte, 4+len(idBytes)+len(data))
	binary.BigEndian.PutUint32(pkt[0:4], uint32(len(idBytes)))
	copy(pkt[4:4+len(idBytes)], idBytes)
	copy(pkt[4+len(idBytes):], data)

	m.sendMu.Lock()
	defer m.sendMu.Unlock()
	return dc.Send(pkt)
}

func (m *Manager) RequestListDir(path string) error {
	return m.sendJSON(ControlMsg{Type: "ls_req", Path: path})
}

func (m *Manager) RequestPull(remotePath string, isDir bool) error {
	return m.sendJSON(ControlMsg{Type: "pull_req", Path: remotePath, IsDir: isDir})
}

func (m *Manager) handleListDir(reqPath string) {
	p := strings.TrimSpace(reqPath)
	if p == "" {
		home, _ := os.UserHomeDir()
		p = filepath.Join(home, "Desktop")
	}
	entries, err := os.ReadDir(p)
	if err != nil {
		_ = m.sendJSON(ControlMsg{Type: "ls_resp", Path: p, Error: err.Error()})
		return
	}
	var out []DirEntry
	for _, e := range entries {
		info, _ := e.Info()
		var sz int64
		if info != nil && !e.IsDir() {
			sz = info.Size()
		}
		out = append(out, DirEntry{
			Name:  e.Name(),
			Path:  filepath.Join(p, e.Name()),
			IsDir: e.IsDir(),
			Size:  sz,
		})
	}
	_ = m.sendJSON(ControlMsg{Type: "ls_resp", Path: p, Entries: out})
}

func newTransferID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (m *Manager) SendFile(localPath, relPath, destDir string) error {
	f, err := os.Open(localPath)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	id := newTransferID()
	rel := filepath.ToSlash(relPath)
	if err := m.sendJSON(ControlMsg{
		Type:    "file_start",
		ID:      id,
		RelPath: rel,
		DestDir: destDir,
		Size:    info.Size(),
	}); err != nil {
		return err
	}

	buf := make([]byte, chunkSize)
	var sent int64
	for {
		n, rerr := f.Read(buf)
		if n > 0 {
			if err := m.sendChunk(id, buf[:n]); err != nil {
				return err
			}
			sent += int64(n)
			if m.OnProgress != nil {
				m.OnProgress(ProgressEvent{
					Direction:  "send",
					RelPath:    rel,
					DoneBytes:  sent,
					TotalBytes: info.Size(),
				})
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	if err := m.sendJSON(ControlMsg{Type: "file_end", ID: id}); err != nil {
		return err
	}
	if m.OnProgress != nil {
		m.OnProgress(ProgressEvent{
			Direction:  "send",
			RelPath:    rel,
			DoneBytes:  sent,
			TotalBytes: info.Size(),
			Completed:  true,
		})
	}
	return nil
}

// SendFolder recursively streams an entire directory without zipping, preserving relative paths.
func (m *Manager) SendFolder(localDir, destDir string) error {
	baseName := filepath.Base(localDir)
	return filepath.WalkDir(localDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(localDir, path)
		if err != nil {
			return err
		}
		fullRel := filepath.ToSlash(filepath.Join(baseName, rel))
		return m.SendFile(path, fullRel, destDir)
	})
}

// SendMemoryFile streams a file uploaded from the local browser UI (e.g. webkitdirectory folder upload).
func (m *Manager) SendMemoryFile(relPath, destDir string, data []byte) error {
	id := newTransferID()
	rel := filepath.ToSlash(relPath)
	total := int64(len(data))
	if err := m.sendJSON(ControlMsg{
		Type:    "file_start",
		ID:      id,
		RelPath: rel,
		DestDir: destDir,
		Size:    total,
	}); err != nil {
		return err
	}
	for off := 0; off < len(data); off += chunkSize {
		end := off + chunkSize
		if end > len(data) {
			end = len(data)
		}
		if err := m.sendChunk(id, data[off:end]); err != nil {
			return err
		}
		if m.OnProgress != nil {
			m.OnProgress(ProgressEvent{Direction: "send", RelPath: rel, DoneBytes: int64(end), TotalBytes: total})
		}
	}
	_ = m.sendJSON(ControlMsg{Type: "file_end", ID: id})
	if m.OnProgress != nil {
		m.OnProgress(ProgressEvent{Direction: "send", RelPath: rel, DoneBytes: total, TotalBytes: total, Completed: true})
	}
	return nil
}

func (m *Manager) handleFileStart(ctrl ControlMsg) {
	cleanRel := filepath.Clean(filepath.FromSlash(ctrl.RelPath))
	cleanRel = strings.TrimLeft(cleanRel, `/\`)
	if strings.Contains(cleanRel, "..") || cleanRel == "" {
		return
	}
	base := m.SaveRoot
	if ctrl.DestDir != "" {
		base = ctrl.DestDir
	}
	dest := filepath.Join(base, cleanRel)
	_ = os.MkdirAll(filepath.Dir(dest), 0o755)
	f, err := os.Create(dest)
	if err != nil {
		if m.OnProgress != nil {
			m.OnProgress(ProgressEvent{Direction: "recv", RelPath: ctrl.RelPath, Error: err.Error()})
		}
		return
	}
	m.mu.Lock()
	m.inFiles[ctrl.ID] = &incomingFile{
		relPath: ctrl.RelPath,
		dest:    dest,
		size:    ctrl.Size,
		file:    f,
	}
	m.mu.Unlock()
}

func (m *Manager) handleBinaryChunk(pkt []byte) {
	if len(pkt) < 4 {
		return
	}
	idLen := int(binary.BigEndian.Uint32(pkt[0:4]))
	if idLen <= 0 || len(pkt) < 4+idLen {
		return
	}
	id := string(pkt[4 : 4+idLen])
	payload := pkt[4+idLen:]

	m.mu.Lock()
	inf := m.inFiles[id]
	m.mu.Unlock()
	if inf == nil {
		return
	}
	n, _ := inf.file.Write(payload)
	inf.written += int64(n)
	if m.OnProgress != nil {
		m.OnProgress(ProgressEvent{
			Direction:  "recv",
			RelPath:    inf.relPath,
			DoneBytes:  inf.written,
			TotalBytes: inf.size,
		})
	}
}

func (m *Manager) handleFileEnd(id string) {
	m.mu.Lock()
	inf := m.inFiles[id]
	if inf != nil {
		delete(m.inFiles, id)
	}
	m.mu.Unlock()
	if inf != nil {
		_ = inf.file.Close()
		if m.OnProgress != nil {
			m.OnProgress(ProgressEvent{
				Direction:  "recv",
				RelPath:    inf.relPath,
				DoneBytes:  inf.written,
				TotalBytes: inf.size,
				Completed:  true,
			})
		}
	}
}
