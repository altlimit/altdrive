package mount

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path"
	"strings"
	"time"

	"golang.org/x/net/webdav"

	"github.com/altlimit/altdrive/internal/protocol"
	"github.com/altlimit/altdrive/internal/vfs"
)

// MountWebDAV starts a zero-driver, pure-Go loopback WebDAV server on 127.0.0.1
// backed directly by the streaming VFS client. Works on Windows, macOS, and Linux
// without kernel extensions or third-party drivers.
func MountWebDAV(ctx context.Context, client *vfs.Client, opts Options) (*Handle, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("mount: webdav listen: %w", err)
	}
	handler := &webdav.Handler{
		FileSystem: &vfsWebDAV{client: client},
		LockSystem: webdav.NewMemLS(),
	}
	srv := &http.Server{Handler: handler}
	go func() {
		_ = srv.Serve(ln)
	}()
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()

	url := "http://" + ln.Addr().String() + "/"
	return &Handle{
		Target:  opts.Target,
		Backend: "webdav-loopback",
		URL:     url,
		Unmount: func() error {
			return srv.Close()
		},
	}, nil
}

type vfsWebDAV struct {
	client *vfs.Client
}

func (d *vfsWebDAV) Mkdir(ctx context.Context, name string, perm os.FileMode) error {
	_, err := d.client.Mkdir(ctx, cleanDAV(name), uint32(perm))
	return mapDAVError(err)
}

func (d *vfsWebDAV) OpenFile(ctx context.Context, name string, flag int, perm os.FileMode) (webdav.File, error) {
	rel := cleanDAV(name)
	if flag&(os.O_CREATE|os.O_TRUNC) != 0 {
		if _, err := d.client.WriteAt(ctx, rel, nil, 0, flag&os.O_CREATE != 0, flag&os.O_TRUNC != 0, uint32(perm)); err != nil {
			return nil, mapDAVError(err)
		}
	}
	ent, err := d.client.Stat(ctx, rel)
	if err != nil {
		return nil, mapDAVError(err)
	}
	return &davFile{client: d.client, rel: rel, ent: ent}, nil
}

func (d *vfsWebDAV) RemoveAll(ctx context.Context, name string) error {
	return mapDAVError(d.client.Remove(ctx, cleanDAV(name), true))
}

func (d *vfsWebDAV) Rename(ctx context.Context, oldName, newName string) error {
	return mapDAVError(d.client.Rename(ctx, cleanDAV(oldName), cleanDAV(newName)))
}

func (d *vfsWebDAV) Stat(ctx context.Context, name string) (os.FileInfo, error) {
	ent, err := d.client.Stat(ctx, cleanDAV(name))
	if err != nil {
		return nil, mapDAVError(err)
	}
	return entryFileInfo{ent: ent}, nil
}

type davFile struct {
	client  *vfs.Client
	rel     string
	ent     protocol.Entry
	offset  int64
	dirIdx  int
	dirList []protocol.Entry
}

func (f *davFile) Close() error { return nil }

func (f *davFile) Read(p []byte) (int, error) {
	n, err := f.client.ReadAt(context.Background(), f.rel, p, f.offset)
	f.offset += int64(n)
	return n, err
}

func (f *davFile) Seek(offset int64, whence int) (int64, error) {
	var next int64
	switch whence {
	case io.SeekStart:
		next = offset
	case io.SeekCurrent:
		next = f.offset + offset
	case io.SeekEnd:
		ent, err := f.client.Stat(context.Background(), f.rel)
		if err != nil {
			return 0, mapDAVError(err)
		}
		next = ent.Size + offset
	default:
		return 0, os.ErrInvalid
	}
	if next < 0 {
		return 0, os.ErrInvalid
	}
	f.offset = next
	return next, nil
}

func (f *davFile) Write(p []byte) (int, error) {
	n, err := f.client.WriteAt(context.Background(), f.rel, p, f.offset, false, false, 0)
	f.offset += int64(n)
	return n, mapDAVError(err)
}

func (f *davFile) Readdir(count int) ([]fs.FileInfo, error) {
	if f.dirList == nil {
		entries, err := f.client.ListDir(context.Background(), f.rel)
		if err != nil {
			return nil, mapDAVError(err)
		}
		f.dirList = entries
	}
	if count <= 0 {
		out := make([]fs.FileInfo, 0, len(f.dirList)-f.dirIdx)
		for _, e := range f.dirList[f.dirIdx:] {
			out = append(out, entryFileInfo{ent: e})
		}
		f.dirIdx = len(f.dirList)
		return out, nil
	}
	if f.dirIdx >= len(f.dirList) {
		return nil, io.EOF
	}
	end := f.dirIdx + count
	if end > len(f.dirList) {
		end = len(f.dirList)
	}
	out := make([]fs.FileInfo, 0, end-f.dirIdx)
	for _, e := range f.dirList[f.dirIdx:end] {
		out = append(out, entryFileInfo{ent: e})
	}
	f.dirIdx = end
	return out, nil
}

func (f *davFile) Stat() (fs.FileInfo, error) {
	ent, err := f.client.Stat(context.Background(), f.rel)
	if err != nil {
		return nil, mapDAVError(err)
	}
	return entryFileInfo{ent: ent}, nil
}

type entryFileInfo struct {
	ent protocol.Entry
}

func (i entryFileInfo) Name() string {
	if i.ent.Name == "" {
		return "/"
	}
	return i.ent.Name
}
func (i entryFileInfo) Size() int64        { return i.ent.Size }
func (i entryFileInfo) Mode() fs.FileMode  { return fs.FileMode(i.ent.Mode) }
func (i entryFileInfo) ModTime() time.Time { return time.Unix(0, i.ent.ModTime) }
func (i entryFileInfo) IsDir() bool        { return i.ent.IsDir }
func (i entryFileInfo) Sys() any           { return nil }

func cleanDAV(p string) string {
	c := path.Clean("/" + p)
	c = strings.TrimPrefix(c, "/")
	if c == "." {
		return ""
	}
	return c
}

func mapDAVError(err error) error {
	if err == nil {
		return nil
	}
	var we *protocol.WireError
	if errors.As(err, &we) {
		switch we.Status {
		case protocol.StatusNotFound:
			return os.ErrNotExist
		case protocol.StatusPermDenied:
			return os.ErrPermission
		case protocol.StatusExists:
			return os.ErrExist
		}
	}
	return err
}
