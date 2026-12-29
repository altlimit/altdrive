//go:build linux

package mount

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"

	"github.com/altlimit/altdrive/internal/protocol"
	"github.com/altlimit/altdrive/internal/vfs"
)

func mountPlatform(ctx context.Context, client *vfs.Client, opts Options) (*Handle, error) {
	if opts.Target == "" {
		return nil, errors.New("mount: target directory is required")
	}
	if err := os.MkdirAll(opts.Target, 0o755); err != nil {
		return nil, fmt.Errorf("mount: create target dir: %w", err)
	}

	root := &fuseNode{
		client: client,
		rel:    "",
	}
	sec := time.Second
	fuseOpts := &fs.Options{
		MountOptions: fuse.MountOptions{
			Name:   "altdrive",
			FsName: "altdrive:" + opts.ShareName,
		},
		EntryTimeout: &sec,
		AttrTimeout:  &sec,
	}
	server, err := fs.Mount(opts.Target, root, fuseOpts)
	if err != nil {
		return nil, fmt.Errorf("mount: linux fuse mount on %s: %w", opts.Target, err)
	}

	go func() {
		<-ctx.Done()
		_ = server.Unmount()
	}()

	return &Handle{
		Target:  opts.Target,
		Backend: "fuse",
		Unmount: func() error {
			return server.Unmount()
		},
	}, nil
}

type fuseNode struct {
	fs.Inode
	client *vfs.Client
	rel    string
}

var (
	_ = (fs.NodeGetattrer)((*fuseNode)(nil))
	_ = (fs.NodeLookuper)((*fuseNode)(nil))
	_ = (fs.NodeReaddirer)((*fuseNode)(nil))
	_ = (fs.NodeOpener)((*fuseNode)(nil))
	_ = (fs.NodeCreater)((*fuseNode)(nil))
	_ = (fs.NodeMkdirer)((*fuseNode)(nil))
	_ = (fs.NodeUnlinker)((*fuseNode)(nil))
	_ = (fs.NodeRmdirer)((*fuseNode)(nil))
	_ = (fs.NodeRenamer)((*fuseNode)(nil))
	_ = (fs.NodeSetattrer)((*fuseNode)(nil))
)

func (n *fuseNode) childPath(name string) string {
	if n.rel == "" {
		return name
	}
	return path.Join(n.rel, name)
}

func fillAttr(e protocol.Entry, out *fuse.Attr) {
	out.Size = uint64(e.Size)
	if e.IsDir {
		out.Mode = syscall.S_IFDIR | (e.Mode & 0o777)
		if out.Mode&0o777 == 0 {
			out.Mode |= 0o755
		}
		out.Nlink = 2
	} else {
		out.Mode = syscall.S_IFREG | (e.Mode & 0o777)
		if out.Mode&0o777 == 0 {
			out.Mode |= 0o644
		}
		out.Nlink = 1
	}
	mt := time.Unix(0, e.ModTime)
	out.SetTimes(&mt, &mt, &mt)
	out.Blksize = 4096
}

func mapErrno(err error) syscall.Errno {
	if err == nil {
		return 0
	}
	var we *protocol.WireError
	if errors.As(err, &we) {
		switch we.Status {
		case protocol.StatusNotFound:
			return syscall.ENOENT
		case protocol.StatusPermDenied:
			return syscall.EACCES
		case protocol.StatusExists:
			return syscall.EEXIST
		case protocol.StatusInvalid:
			return syscall.EINVAL
		default:
			return syscall.EIO
		}
	}
	if errors.Is(err, os.ErrNotExist) {
		return syscall.ENOENT
	}
	if errors.Is(err, os.ErrPermission) {
		return syscall.EACCES
	}
	return syscall.EIO
}

func (n *fuseNode) Getattr(ctx context.Context, _ fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	ent, err := n.client.Stat(ctx, n.rel)
	if err != nil {
		return mapErrno(err)
	}
	fillAttr(ent, &out.Attr)
	return 0
}

func (n *fuseNode) Lookup(ctx context.Context, name string, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	rel := n.childPath(name)
	ent, err := n.client.Stat(ctx, rel)
	if err != nil {
		return nil, mapErrno(err)
	}
	fillAttr(ent, &out.Attr)
	stable := fs.StableAttr{Mode: out.Attr.Mode}
	child := n.NewInode(ctx, &fuseNode{client: n.client, rel: rel}, stable)
	return child, 0
}

func (n *fuseNode) Readdir(ctx context.Context) (fs.DirStream, syscall.Errno) {
	entries, err := n.client.ListDir(ctx, n.rel)
	if err != nil {
		return nil, mapErrno(err)
	}
	out := make([]fuse.DirEntry, 0, len(entries))
	for _, e := range entries {
		mode := uint32(syscall.S_IFREG)
		if e.IsDir {
			mode = syscall.S_IFDIR
		}
		out = append(out, fuse.DirEntry{Name: e.Name, Mode: mode})
	}
	return fs.NewListDirStream(out), 0
}

func (n *fuseNode) Open(_ context.Context, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	if n.client.ReadOnly() && (flags&(syscall.O_WRONLY|syscall.O_RDWR|syscall.O_TRUNC) != 0) {
		return nil, 0, syscall.EROFS
	}
	return &fuseFileHandle{client: n.client, rel: n.rel}, fuse.FOPEN_KEEP_CACHE, 0
}

func (n *fuseNode) Create(ctx context.Context, name string, _ uint32, mode uint32, out *fuse.EntryOut) (*fs.Inode, fs.FileHandle, uint32, syscall.Errno) {
	if n.client.ReadOnly() {
		return nil, nil, 0, syscall.EROFS
	}
	rel := n.childPath(name)
	if _, err := n.client.WriteAt(ctx, rel, nil, 0, true, true, mode&0o777); err != nil {
		return nil, nil, 0, mapErrno(err)
	}
	ent, err := n.client.Stat(ctx, rel)
	if err != nil {
		return nil, nil, 0, mapErrno(err)
	}
	fillAttr(ent, &out.Attr)
	child := n.NewInode(ctx, &fuseNode{client: n.client, rel: rel}, fs.StableAttr{Mode: out.Attr.Mode})
	return child, &fuseFileHandle{client: n.client, rel: rel}, 0, 0
}

func (n *fuseNode) Mkdir(ctx context.Context, name string, mode uint32, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	if n.client.ReadOnly() {
		return nil, syscall.EROFS
	}
	rel := n.childPath(name)
	ent, err := n.client.Mkdir(ctx, rel, mode&0o777)
	if err != nil {
		return nil, mapErrno(err)
	}
	fillAttr(ent, &out.Attr)
	return n.NewInode(ctx, &fuseNode{client: n.client, rel: rel}, fs.StableAttr{Mode: syscall.S_IFDIR}), 0
}

func (n *fuseNode) Unlink(ctx context.Context, name string) syscall.Errno {
	if n.client.ReadOnly() {
		return syscall.EROFS
	}
	return mapErrno(n.client.Remove(ctx, n.childPath(name), false))
}

func (n *fuseNode) Rmdir(ctx context.Context, name string) syscall.Errno {
	if n.client.ReadOnly() {
		return syscall.EROFS
	}
	return mapErrno(n.client.Remove(ctx, n.childPath(name), false))
}

func (n *fuseNode) Rename(ctx context.Context, name string, newParent fs.InodeEmbedder, newName string, _ uint32) syscall.Errno {
	if n.client.ReadOnly() {
		return syscall.EROFS
	}
	np, ok := newParent.(*fuseNode)
	if !ok {
		return syscall.EINVAL
	}
	return mapErrno(n.client.Rename(ctx, n.childPath(name), np.childPath(newName)))
}

func (n *fuseNode) Setattr(ctx context.Context, _ fs.FileHandle, in *fuse.SetAttrIn, out *fuse.AttrOut) syscall.Errno {
	if sz, ok := in.GetSize(); ok {
		if n.client.ReadOnly() {
			return syscall.EROFS
		}
		ent, err := n.client.Truncate(ctx, n.rel, int64(sz))
		if err != nil {
			return mapErrno(err)
		}
		fillAttr(ent, &out.Attr)
		return 0
	}
	ent, err := n.client.Stat(ctx, n.rel)
	if err != nil {
		return mapErrno(err)
	}
	fillAttr(ent, &out.Attr)
	return 0
}

type fuseFileHandle struct {
	client *vfs.Client
	rel    string
}

var (
	_ = (fs.FileReader)((*fuseFileHandle)(nil))
	_ = (fs.FileWriter)((*fuseFileHandle)(nil))
)

func (h *fuseFileHandle) Read(ctx context.Context, dest []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	n, err := h.client.ReadAt(ctx, h.rel, dest, off)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, mapErrno(err)
	}
	return fuse.ReadResultData(dest[:n]), 0
}

func (h *fuseFileHandle) Write(ctx context.Context, data []byte, off int64) (uint32, syscall.Errno) {
	n, err := h.client.WriteAt(ctx, h.rel, data, off, false, false, 0)
	if err != nil {
		return 0, mapErrno(err)
	}
	return uint32(n), 0
}
