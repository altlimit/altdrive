// Package host exports a local directory over AltDrive MuxConn connections
// with strict path traversal protection and live fsnotify change notifications.
package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/fsnotify/fsnotify"

	"github.com/altlimit/altdrive/internal/protocol"
	"github.com/altlimit/altdrive/internal/transport"
)

// ShareConfig configures one shared host directory.
type ShareConfig struct {
	ID       string
	Name     string
	RootDir  string
	ReadOnly bool
}

// Server serves one shared folder to any number of authenticated remote peers.
type Server struct {
	cfg      ShareConfig
	rootAbs  string
	watcher  *fsnotify.Watcher
	stopCh   chan struct{}
	stopOnce sync.Once

	subsMu sync.Mutex
	subs   map[chan protocol.ChangeEvent]struct{}

	bytesSent atomic.Uint64
	bytesRecv atomic.Uint64
	peers     atomic.Int32
}

// NewServer creates a share server anchored at cfg.RootDir.
func NewServer(cfg ShareConfig) (*Server, error) {
	if cfg.RootDir == "" {
		return nil, errors.New("host: RootDir is required")
	}
	abs, err := filepath.Abs(cfg.RootDir)
	if err != nil {
		return nil, err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, fmt.Errorf("host: resolve root %s: %w", abs, err)
	}
	st, err := os.Stat(resolved)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("host: %s is not a directory", resolved)
	}
	if cfg.Name == "" {
		cfg.Name = filepath.Base(resolved)
	}
	s := &Server{
		cfg:     cfg,
		rootAbs: resolved,
		stopCh:  make(chan struct{}),
		subs:    make(map[chan protocol.ChangeEvent]struct{}),
	}
	if w, err := fsnotify.NewWatcher(); err == nil {
		s.watcher = w
		s.watchRecursive(resolved)
		go s.watchLoop()
	}
	return s, nil
}

// Stats returns live host transfer counters and active peer count.
func (s *Server) Stats() (bytesSent, bytesRecv uint64, peers int) {
	return s.bytesSent.Load(), s.bytesRecv.Load(), int(s.peers.Load())
}

// Close stops the filesystem watcher and notifies subscribers.
func (s *Server) Close() error {
	var err error
	s.stopOnce.Do(func() {
		close(s.stopCh)
		if s.watcher != nil {
			err = s.watcher.Close()
		}
	})
	return err
}

// ServeConn handles all multiplexed VFS streams on one authenticated peer connection.
func (s *Server) ServeConn(ctx context.Context, conn transport.MuxConn) error {
	s.peers.Add(1)
	defer s.peers.Add(-1)
	defer conn.Close()

	for {
		stream, err := conn.AcceptStream(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go s.handleStream(ctx, stream)
	}
}

func (s *Server) handleStream(ctx context.Context, stream io.ReadWriteCloser) {
	defer stream.Close()

	op, meta, payload, err := protocol.ReadRequest(stream)
	if err != nil {
		return
	}

	switch op {
	case protocol.OpHandshake:
		s.handleHandshake(stream, meta)
	case protocol.OpStat:
		s.handleStat(stream, meta)
	case protocol.OpListDir:
		s.handleListDir(stream, meta)
	case protocol.OpReadRange:
		s.handleReadRange(stream, meta)
	case protocol.OpWriteRange:
		s.handleWriteRange(stream, meta, payload)
	case protocol.OpMkdir:
		s.handleMkdir(stream, meta)
	case protocol.OpRemove:
		s.handleRemove(stream, meta)
	case protocol.OpRename:
		s.handleRename(stream, meta)
	case protocol.OpTruncate:
		s.handleTruncate(stream, meta)
	case protocol.OpSubscribeEvents:
		s.handleSubscribeEvents(ctx, stream)
	default:
		_ = protocol.WriteError(stream, protocol.StatusInvalid, fmt.Sprintf("unknown op %d", op))
	}
}

func (s *Server) handleHandshake(w io.Writer, meta []byte) {
	var req protocol.HandshakeReq
	if len(meta) > 0 {
		_ = json.Unmarshal(meta, &req)
	}
	if req.ShareID != "" && s.cfg.ID != "" && req.ShareID != s.cfg.ID {
		_ = protocol.WriteError(w, protocol.StatusNotFound, "share id mismatch")
		return
	}
	st, err := os.Stat(s.rootAbs)
	if err != nil {
		s.writeOSError(w, err)
		return
	}
	_ = protocol.WriteResponse(w, protocol.StatusOK, protocol.HandshakeResp{
		ShareID:   s.cfg.ID,
		ShareName: s.cfg.Name,
		ReadOnly:  s.cfg.ReadOnly,
		Root:      entryFromInfo("", st),
	}, nil)
}

func (s *Server) handleStat(w io.Writer, meta []byte) {
	var req protocol.PathReq
	if err := json.Unmarshal(meta, &req); err != nil {
		_ = protocol.WriteError(w, protocol.StatusInvalid, err.Error())
		return
	}
	full, rel, err := s.resolvePath(req.Path)
	if err != nil {
		_ = protocol.WriteError(w, protocol.StatusPermDenied, err.Error())
		return
	}
	st, err := os.Stat(full)
	if err != nil {
		s.writeOSError(w, err)
		return
	}
	_ = protocol.WriteResponse(w, protocol.StatusOK, protocol.StatResp{Entry: entryFromInfo(rel, st)}, nil)
}

func (s *Server) handleListDir(w io.Writer, meta []byte) {
	var req protocol.PathReq
	if err := json.Unmarshal(meta, &req); err != nil {
		_ = protocol.WriteError(w, protocol.StatusInvalid, err.Error())
		return
	}
	full, rel, err := s.resolvePath(req.Path)
	if err != nil {
		_ = protocol.WriteError(w, protocol.StatusPermDenied, err.Error())
		return
	}
	des, err := os.ReadDir(full)
	if err != nil {
		s.writeOSError(w, err)
		return
	}
	entries := make([]protocol.Entry, 0, len(des))
	for _, de := range des {
		info, err := de.Info()
		if err != nil {
			continue
		}
		childRel := de.Name()
		if rel != "" {
			childRel = rel + "/" + de.Name()
		}
		entries = append(entries, entryFromInfo(childRel, info))
	}
	_ = protocol.WriteResponse(w, protocol.StatusOK, protocol.ListDirResp{Entries: entries}, nil)
}

func (s *Server) handleReadRange(w io.Writer, meta []byte) {
	var req protocol.ReadRangeReq
	if err := json.Unmarshal(meta, &req); err != nil {
		_ = protocol.WriteError(w, protocol.StatusInvalid, err.Error())
		return
	}
	if req.Offset < 0 || req.Length < 0 || req.Length > protocol.MaxPayloadBytes {
		_ = protocol.WriteError(w, protocol.StatusInvalid, "invalid read range")
		return
	}
	full, _, err := s.resolvePath(req.Path)
	if err != nil {
		_ = protocol.WriteError(w, protocol.StatusPermDenied, err.Error())
		return
	}
	f, err := os.Open(full)
	if err != nil {
		s.writeOSError(w, err)
		return
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		s.writeOSError(w, err)
		return
	}
	if st.IsDir() {
		_ = protocol.WriteError(w, protocol.StatusInvalid, "cannot read directory")
		return
	}
	buf := make([]byte, req.Length)
	n, rerr := f.ReadAt(buf, req.Offset)
	eof := errors.Is(rerr, io.EOF) || req.Offset+int64(n) >= st.Size()
	if rerr != nil && !errors.Is(rerr, io.EOF) {
		s.writeOSError(w, rerr)
		return
	}
	s.bytesSent.Add(uint64(n))
	_ = protocol.WriteResponse(w, protocol.StatusOK, protocol.ReadRangeResp{
		Size:    st.Size(),
		ModTime: st.ModTime().UnixNano(),
		EOF:     eof,
		ETag:    etagFor(st),
	}, buf[:n])
}

func (s *Server) handleWriteRange(w io.Writer, meta []byte, payload []byte) {
	if s.cfg.ReadOnly {
		_ = protocol.WriteError(w, protocol.StatusPermDenied, "share is read-only")
		return
	}
	var req protocol.WriteRangeReq
	if err := json.Unmarshal(meta, &req); err != nil {
		_ = protocol.WriteError(w, protocol.StatusInvalid, err.Error())
		return
	}
	if req.Offset < 0 {
		_ = protocol.WriteError(w, protocol.StatusInvalid, "negative offset")
		return
	}
	full, rel, err := s.resolvePath(req.Path)
	if err != nil {
		_ = protocol.WriteError(w, protocol.StatusPermDenied, err.Error())
		return
	}
	flags := os.O_RDWR
	if req.Create {
		flags |= os.O_CREATE
	}
	if req.Truncate {
		flags |= os.O_TRUNC
	}
	perm := fs.FileMode(req.Mode)
	if perm == 0 {
		perm = 0o644
	}
	f, err := os.OpenFile(full, flags, perm)
	if err != nil {
		s.writeOSError(w, err)
		return
	}
	defer f.Close()

	n := 0
	if len(payload) > 0 {
		n, err = f.WriteAt(payload, req.Offset)
		if err != nil {
			s.writeOSError(w, err)
			return
		}
		s.bytesRecv.Add(uint64(n))
	}
	st, err := f.Stat()
	if err != nil {
		s.writeOSError(w, err)
		return
	}
	ent := entryFromInfo(rel, st)
	s.broadcast(protocol.ChangeEvent{Op: "write", Path: rel, Entry: &ent})
	_ = protocol.WriteResponse(w, protocol.StatusOK, protocol.WriteRangeResp{Written: n, Entry: ent}, nil)
}

func (s *Server) handleMkdir(w io.Writer, meta []byte) {
	if s.cfg.ReadOnly {
		_ = protocol.WriteError(w, protocol.StatusPermDenied, "share is read-only")
		return
	}
	var req protocol.MkdirReq
	if err := json.Unmarshal(meta, &req); err != nil {
		_ = protocol.WriteError(w, protocol.StatusInvalid, err.Error())
		return
	}
	full, rel, err := s.resolvePath(req.Path)
	if err != nil {
		_ = protocol.WriteError(w, protocol.StatusPermDenied, err.Error())
		return
	}
	perm := fs.FileMode(req.Mode)
	if perm == 0 {
		perm = 0o755
	}
	if err := os.Mkdir(full, perm); err != nil {
		s.writeOSError(w, err)
		return
	}
	if s.watcher != nil {
		_ = s.watcher.Add(full)
	}
	st, _ := os.Stat(full)
	var ent protocol.Entry
	if st != nil {
		ent = entryFromInfo(rel, st)
	}
	s.broadcast(protocol.ChangeEvent{Op: "create", Path: rel, Entry: &ent})
	_ = protocol.WriteResponse(w, protocol.StatusOK, protocol.StatResp{Entry: ent}, nil)
}

func (s *Server) handleRemove(w io.Writer, meta []byte) {
	if s.cfg.ReadOnly {
		_ = protocol.WriteError(w, protocol.StatusPermDenied, "share is read-only")
		return
	}
	var req protocol.RemoveReq
	if err := json.Unmarshal(meta, &req); err != nil {
		_ = protocol.WriteError(w, protocol.StatusInvalid, err.Error())
		return
	}
	full, rel, err := s.resolvePath(req.Path)
	if err != nil || rel == "" {
		_ = protocol.WriteError(w, protocol.StatusPermDenied, "cannot remove share root")
		return
	}
	if req.Recursive {
		err = os.RemoveAll(full)
	} else {
		err = os.Remove(full)
	}
	if err != nil {
		s.writeOSError(w, err)
		return
	}
	s.broadcast(protocol.ChangeEvent{Op: "remove", Path: rel})
	_ = protocol.WriteResponse(w, protocol.StatusOK, struct{}{}, nil)
}

func (s *Server) handleRename(w io.Writer, meta []byte) {
	if s.cfg.ReadOnly {
		_ = protocol.WriteError(w, protocol.StatusPermDenied, "share is read-only")
		return
	}
	var req protocol.RenameReq
	if err := json.Unmarshal(meta, &req); err != nil {
		_ = protocol.WriteError(w, protocol.StatusInvalid, err.Error())
		return
	}
	oldFull, oldRel, err := s.resolvePath(req.OldPath)
	if err != nil || oldRel == "" {
		_ = protocol.WriteError(w, protocol.StatusPermDenied, "invalid source path")
		return
	}
	newFull, newRel, err := s.resolvePath(req.NewPath)
	if err != nil || newRel == "" {
		_ = protocol.WriteError(w, protocol.StatusPermDenied, "invalid target path")
		return
	}
	if err := os.Rename(oldFull, newFull); err != nil {
		s.writeOSError(w, err)
		return
	}
	s.broadcast(protocol.ChangeEvent{Op: "rename", Path: oldRel, NewPath: newRel})
	_ = protocol.WriteResponse(w, protocol.StatusOK, struct{}{}, nil)
}

func (s *Server) handleTruncate(w io.Writer, meta []byte) {
	if s.cfg.ReadOnly {
		_ = protocol.WriteError(w, protocol.StatusPermDenied, "share is read-only")
		return
	}
	var req protocol.TruncateReq
	if err := json.Unmarshal(meta, &req); err != nil {
		_ = protocol.WriteError(w, protocol.StatusInvalid, err.Error())
		return
	}
	if req.Size < 0 {
		_ = protocol.WriteError(w, protocol.StatusInvalid, "negative truncate size")
		return
	}
	full, rel, err := s.resolvePath(req.Path)
	if err != nil {
		_ = protocol.WriteError(w, protocol.StatusPermDenied, err.Error())
		return
	}
	if err := os.Truncate(full, req.Size); err != nil {
		s.writeOSError(w, err)
		return
	}
	st, err := os.Stat(full)
	if err != nil {
		s.writeOSError(w, err)
		return
	}
	ent := entryFromInfo(rel, st)
	s.broadcast(protocol.ChangeEvent{Op: "write", Path: rel, Entry: &ent})
	_ = protocol.WriteResponse(w, protocol.StatusOK, protocol.StatResp{Entry: ent}, nil)
}

func (s *Server) handleSubscribeEvents(ctx context.Context, stream io.ReadWriteCloser) {
	ch := make(chan protocol.ChangeEvent, 128)
	s.subsMu.Lock()
	s.subs[ch] = struct{}{}
	s.subsMu.Unlock()
	defer func() {
		s.subsMu.Lock()
		delete(s.subs, ch)
		s.subsMu.Unlock()
	}()

	// Acknowledge subscription.
	if err := protocol.WriteResponse(stream, protocol.StatusOK, struct{}{}, nil); err != nil {
		return
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-s.stopCh:
			return
		case ev := <-ch:
			if err := protocol.WriteResponse(stream, protocol.StatusOK, ev, nil); err != nil {
				return
			}
		}
	}
}

func (s *Server) broadcast(ev protocol.ChangeEvent) {
	s.subsMu.Lock()
	defer s.subsMu.Unlock()
	for ch := range s.subs {
		select {
		case ch <- ev:
		default:
			// Drop if a slow peer fell behind; its metadata TTL still refreshes.
		}
	}
}

func (s *Server) watchRecursive(dir string) {
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			_ = s.watcher.Add(p)
		}
		return nil
	})
}

func (s *Server) watchLoop() {
	for {
		select {
		case <-s.stopCh:
			return
		case ev, ok := <-s.watcher.Events:
			if !ok {
				return
			}
			rel, err := filepath.Rel(s.rootAbs, ev.Name)
			if err != nil || strings.HasPrefix(rel, "..") {
				continue
			}
			rel = filepath.ToSlash(rel)
			if rel == "." {
				rel = ""
			}
			opName := "write"
			switch {
			case ev.Has(fsnotify.Remove):
				opName = "remove"
			case ev.Has(fsnotify.Rename):
				opName = "rename"
			case ev.Has(fsnotify.Create):
				opName = "create"
				if st, err := os.Stat(ev.Name); err == nil && st.IsDir() {
					s.watchRecursive(ev.Name)
				}
			}
			var entPtr *protocol.Entry
			if st, err := os.Stat(ev.Name); err == nil {
				e := entryFromInfo(rel, st)
				entPtr = &e
			}
			s.broadcast(protocol.ChangeEvent{Op: opName, Path: rel, Entry: entPtr})
		case _, ok := <-s.watcher.Errors:
			if !ok {
				return
			}
		}
	}
}

// resolvePath strictly confines a slash-separated relative path within s.rootAbs,
// rejecting path traversal ("..") and symlinks escaping the share root.
func (s *Server) resolvePath(relPath string) (string, string, error) {
	cleaned := path.Clean("/" + strings.ReplaceAll(relPath, "\\", "/"))
	trimmed := strings.TrimPrefix(cleaned, "/")
	if trimmed == "." {
		trimmed = ""
	}
	candidate := filepath.Join(s.rootAbs, filepath.FromSlash(trimmed))
	relCheck, err := filepath.Rel(s.rootAbs, candidate)
	if err != nil || strings.HasPrefix(relCheck, "..") {
		return "", "", errors.New("path escapes share root")
	}
	// If the target exists, ensure resolving symlinks stays inside rootAbs.
	if resolved, err := filepath.EvalSymlinks(candidate); err == nil {
		if r2, err := filepath.Rel(s.rootAbs, resolved); err != nil || strings.HasPrefix(r2, "..") {
			return "", "", errors.New("symlink escapes share root")
		}
	} else {
		// For not-yet-created files, verify parent directory stays inside rootAbs.
		parent := filepath.Dir(candidate)
		if resolvedParent, err := filepath.EvalSymlinks(parent); err == nil {
			if r2, err := filepath.Rel(s.rootAbs, resolvedParent); err != nil || strings.HasPrefix(r2, "..") {
				return "", "", errors.New("parent escapes share root")
			}
		}
	}
	return candidate, trimmed, nil
}

func (s *Server) writeOSError(w io.Writer, err error) {
	switch {
	case errors.Is(err, os.ErrNotExist):
		_ = protocol.WriteError(w, protocol.StatusNotFound, err.Error())
	case errors.Is(err, os.ErrPermission):
		_ = protocol.WriteError(w, protocol.StatusPermDenied, err.Error())
	case errors.Is(err, os.ErrExist):
		_ = protocol.WriteError(w, protocol.StatusExists, err.Error())
	default:
		_ = protocol.WriteError(w, protocol.StatusInternal, err.Error())
	}
}

func entryFromInfo(rel string, info fs.FileInfo) protocol.Entry {
	name := info.Name()
	if rel == "" {
		name = ""
	}
	return protocol.Entry{
		Name:    name,
		Path:    rel,
		IsDir:   info.IsDir(),
		Size:    info.Size(),
		Mode:    uint32(info.Mode()),
		ModTime: info.ModTime().UnixNano(),
		ETag:    etagFor(info),
	}
}

func etagFor(info fs.FileInfo) string {
	return fmt.Sprintf("%x-%x", info.Size(), info.ModTime().UnixNano())
}
