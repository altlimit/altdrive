package vfs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/altlimit/altdrive/internal/protocol"
	"github.com/altlimit/altdrive/internal/transport"
)

const (
	metaCacheTTL      = 3 * time.Second
	readAheadBlocks   = 3
	maxPrefetchInFlgt = 16
)

type cachedStat struct {
	entry   protocol.Entry
	expires time.Time
}

type cachedDir struct {
	entries []protocol.Entry
	expires time.Time
}

// Client is a streaming virtual filesystem backed by a remote AltDrive peer.
type Client struct {
	conn      transport.MuxConn
	shareID   string
	shareName string
	readOnly  bool
	blockSize int64
	cache     *BlockCache

	metaMu   sync.RWMutex
	statMap  map[string]cachedStat
	dirMap   map[string]cachedDir
	inflight sync.Map // blockKey -> struct{}

	prefetchSem chan struct{}
	stopCh      chan struct{}
	stopOnce    sync.Once

	bytesDownloaded atomic.Uint64
	bytesUploaded   atomic.Uint64
	cacheHits       atomic.Uint64
	cacheMisses     atomic.Uint64
}

// Options configures a streaming VFS client.
type Options struct {
	ShareID       string
	CacheMaxBytes int64
	BlockSize     int64
}

// NewClient performs the handshake with the host peer and starts listening for
// live filesystem change notifications.
func NewClient(ctx context.Context, conn transport.MuxConn, opts Options) (*Client, error) {
	bs := opts.BlockSize
	if bs <= 0 {
		bs = DefaultBlockSize
	}
	c := &Client{
		conn:        conn,
		shareID:     opts.ShareID,
		blockSize:   bs,
		cache:       NewBlockCache(opts.CacheMaxBytes),
		statMap:     make(map[string]cachedStat),
		dirMap:      make(map[string]cachedDir),
		prefetchSem: make(chan struct{}, maxPrefetchInFlgt),
		stopCh:      make(chan struct{}),
	}
	var resp protocol.HandshakeResp
	if _, err := c.rpc(ctx, protocol.OpHandshake, protocol.HandshakeReq{
		ShareID: opts.ShareID,
		Version: "0.1.0",
	}, nil, &resp); err != nil {
		return nil, fmt.Errorf("vfs: handshake: %w", err)
	}
	c.shareID = resp.ShareID
	c.shareName = resp.ShareName
	c.readOnly = resp.ReadOnly
	c.putStat("", resp.Root)

	go c.eventLoop()
	return c, nil
}

func (c *Client) ShareID() string         { return c.shareID }
func (c *Client) ShareName() string       { return c.shareName }
func (c *Client) ReadOnly() bool          { return c.readOnly }
func (c *Client) TransportKind() transport.Kind { return c.conn.Kind() }

// Metrics reports streaming throughput and cache effectiveness.
type Metrics struct {
	BytesDownloaded uint64 `json:"bytes_downloaded"`
	BytesUploaded   uint64 `json:"bytes_uploaded"`
	CacheHits       uint64 `json:"cache_hits"`
	CacheMisses     uint64 `json:"cache_misses"`
	CachedBytes     int64  `json:"cached_bytes"`
	CachedBlocks    int    `json:"cached_blocks"`
}

func (c *Client) Metrics() Metrics {
	cb, blks := c.cache.Stats()
	return Metrics{
		BytesDownloaded: c.bytesDownloaded.Load(),
		BytesUploaded:   c.bytesUploaded.Load(),
		CacheHits:       c.cacheHits.Load(),
		CacheMisses:     c.cacheMisses.Load(),
		CachedBytes:     cb,
		CachedBlocks:    blks,
	}
}

// Close shuts down the event subscription and underlying peer connection.
func (c *Client) Close() error {
	c.stopOnce.Do(func() {
		close(c.stopCh)
	})
	return c.conn.Close()
}

// Stat returns metadata for a relative path, using the short-lived cache.
func (c *Client) Stat(ctx context.Context, rel string) (protocol.Entry, error) {
	rel = cleanRel(rel)
	if ent, ok := c.getStat(rel); ok {
		return ent, nil
	}
	var resp protocol.StatResp
	if _, err := c.rpc(ctx, protocol.OpStat, protocol.PathReq{Path: rel}, nil, &resp); err != nil {
		return protocol.Entry{}, err
	}
	c.putStat(rel, resp.Entry)
	return resp.Entry, nil
}

// ListDir returns directory children and populates their individual stat entries.
func (c *Client) ListDir(ctx context.Context, rel string) ([]protocol.Entry, error) {
	rel = cleanRel(rel)
	c.metaMu.RLock()
	if cd, ok := c.dirMap[rel]; ok && time.Now().Before(cd.expires) {
		c.metaMu.RUnlock()
		return cd.entries, nil
	}
	c.metaMu.RUnlock()

	var resp protocol.ListDirResp
	if _, err := c.rpc(ctx, protocol.OpListDir, protocol.PathReq{Path: rel}, nil, &resp); err != nil {
		return nil, err
	}
	now := time.Now().Add(metaCacheTTL)
	c.metaMu.Lock()
	c.dirMap[rel] = cachedDir{entries: resp.Entries, expires: now}
	for _, e := range resp.Entries {
		c.statMap[cleanRel(e.Path)] = cachedStat{entry: e, expires: now}
	}
	c.metaMu.Unlock()
	return resp.Entries, nil
}

// ReadAt streams the requested byte range on demand using the sparse block cache
// and asynchronous sequential read-ahead prefetching.
func (c *Client) ReadAt(ctx context.Context, rel string, dest []byte, offset int64) (int, error) {
	rel = cleanRel(rel)
	if offset < 0 {
		return 0, errors.New("vfs: negative read offset")
	}
	if len(dest) == 0 {
		return 0, nil
	}
	st, err := c.Stat(ctx, rel)
	if err != nil {
		return 0, err
	}
	if offset >= st.Size {
		return 0, io.EOF
	}

	written := 0
	for written < len(dest) && offset+int64(written) < st.Size {
		pos := offset + int64(written)
		blkIdx := pos / c.blockSize
		blkOff := pos % c.blockSize

		blkData, err := c.fetchBlock(ctx, rel, st.ETag, blkIdx)
		if err != nil {
			if written > 0 {
				return written, nil
			}
			return 0, err
		}
		if blkOff >= int64(len(blkData)) {
			break
		}
		n := copy(dest[written:], blkData[blkOff:])
		written += n

		// Trigger sequential read-ahead for subsequent blocks.
		c.schedulePrefetch(rel, st.ETag, st.Size, blkIdx+1)
	}
	if written == 0 {
		return 0, io.EOF
	}
	if offset+int64(written) >= st.Size && written < len(dest) {
		return written, io.EOF
	}
	return written, nil
}

func (c *Client) fetchBlock(ctx context.Context, rel, etag string, idx int64) ([]byte, error) {
	if data, ok := c.cache.Get(rel, etag, idx); ok {
		c.cacheHits.Add(1)
		return data, nil
	}
	c.cacheMisses.Add(1)

	var resp protocol.ReadRangeResp
	data, err := c.rpc(ctx, protocol.OpReadRange, protocol.ReadRangeReq{
		Path:   rel,
		Offset: idx * c.blockSize,
		Length: int(c.blockSize),
	}, nil, &resp)
	if err != nil {
		return nil, err
	}
	c.bytesDownloaded.Add(uint64(len(data)))
	effectiveETag := resp.ETag
	if effectiveETag == "" {
		effectiveETag = etag
	}
	c.cache.Put(rel, effectiveETag, idx, data)
	return data, nil
}

func (c *Client) schedulePrefetch(rel, etag string, fileSize, startIdx int64) {
	for i := int64(0); i < readAheadBlocks; i++ {
		idx := startIdx + i
		if idx*c.blockSize >= fileSize {
			return
		}
		if _, ok := c.cache.Get(rel, etag, idx); ok {
			continue
		}
		k := blockKey{path: rel, etag: etag, index: idx}
		if _, loaded := c.inflight.LoadOrStore(k, struct{}{}); loaded {
			continue
		}
		select {
		case c.prefetchSem <- struct{}{}:
			go func(bi int64, key blockKey) {
				defer func() {
					<-c.prefetchSem
					c.inflight.Delete(key)
				}()
				pctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_, _ = c.fetchBlock(pctx, rel, etag, bi)
			}(idx, k)
		default:
			c.inflight.Delete(k)
			return
		}
	}
}

// WriteAt writes bytes directly to the host peer and updates local caches.
func (c *Client) WriteAt(ctx context.Context, rel string, data []byte, offset int64, create, truncate bool, mode uint32) (int, error) {
	rel = cleanRel(rel)
	if c.readOnly {
		return 0, &protocol.WireError{Status: protocol.StatusPermDenied, Message: "share is read-only"}
	}
	written := 0
	first := true
	for written < len(data) || (len(data) == 0 && first) {
		end := written + protocol.MaxPayloadBytes
		if end > len(data) {
			end = len(data)
		}
		chunk := data[written:end]
		var resp protocol.WriteRangeResp
		_, err := c.rpc(ctx, protocol.OpWriteRange, protocol.WriteRangeReq{
			Path:     rel,
			Offset:   offset + int64(written),
			Create:   create && first,
			Truncate: truncate && first,
			Mode:     mode,
		}, chunk, &resp)
		if err != nil {
			return written, err
		}
		written += resp.Written
		c.bytesUploaded.Add(uint64(resp.Written))
		c.putStat(rel, resp.Entry)
		first = false
	}
	c.invalidate(rel)
	return written, nil
}

// Mkdir creates a directory on the host peer.
func (c *Client) Mkdir(ctx context.Context, rel string, mode uint32) (protocol.Entry, error) {
	rel = cleanRel(rel)
	var resp protocol.StatResp
	if _, err := c.rpc(ctx, protocol.OpMkdir, protocol.MkdirReq{Path: rel, Mode: mode}, nil, &resp); err != nil {
		return protocol.Entry{}, err
	}
	c.invalidate(rel)
	c.putStat(rel, resp.Entry)
	return resp.Entry, nil
}

// Remove deletes a file or directory on the host peer.
func (c *Client) Remove(ctx context.Context, rel string, recursive bool) error {
	rel = cleanRel(rel)
	if _, err := c.rpc(ctx, protocol.OpRemove, protocol.RemoveReq{Path: rel, Recursive: recursive}, nil, nil); err != nil {
		return err
	}
	c.invalidate(rel)
	return nil
}

// Rename moves a file or directory on the host peer.
func (c *Client) Rename(ctx context.Context, oldRel, newRel string) error {
	oldRel = cleanRel(oldRel)
	newRel = cleanRel(newRel)
	if _, err := c.rpc(ctx, protocol.OpRename, protocol.RenameReq{OldPath: oldRel, NewPath: newRel}, nil, nil); err != nil {
		return err
	}
	c.invalidate(oldRel)
	c.invalidate(newRel)
	return nil
}

// Truncate resizes a file on the host peer.
func (c *Client) Truncate(ctx context.Context, rel string, size int64) (protocol.Entry, error) {
	rel = cleanRel(rel)
	var resp protocol.StatResp
	if _, err := c.rpc(ctx, protocol.OpTruncate, protocol.TruncateReq{Path: rel, Size: size}, nil, &resp); err != nil {
		return protocol.Entry{}, err
	}
	c.invalidate(rel)
	c.putStat(rel, resp.Entry)
	return resp.Entry, nil
}

func (c *Client) eventLoop() {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-c.stopCh
		cancel()
	}()
	stream, err := c.conn.OpenStream(ctx)
	if err != nil {
		return
	}
	defer stream.Close()

	if err := protocol.WriteRequest(stream, protocol.OpSubscribeEvents, nil, nil); err != nil {
		return
	}
	if _, err := protocol.ReadResponse(stream, nil); err != nil {
		return
	}
	for {
		var ev protocol.ChangeEvent
		if _, err := protocol.ReadResponse(stream, &ev); err != nil {
			return
		}
		c.invalidate(ev.Path)
		if ev.NewPath != "" {
			c.invalidate(ev.NewPath)
		}
		if ev.Entry != nil && ev.Op != "remove" {
			c.putStat(cleanRel(ev.Path), *ev.Entry)
		}
	}
}

func (c *Client) rpc(ctx context.Context, op protocol.Op, reqMeta any, payload []byte, respMeta any) ([]byte, error) {
	stream, err := c.conn.OpenStream(ctx)
	if err != nil {
		return nil, err
	}
	defer stream.Close()

	if err := protocol.WriteRequest(stream, op, reqMeta, payload); err != nil {
		return nil, err
	}
	return protocol.ReadResponse(stream, respMeta)
}

func (c *Client) getStat(rel string) (protocol.Entry, bool) {
	c.metaMu.RLock()
	defer c.metaMu.RUnlock()
	cs, ok := c.statMap[rel]
	if !ok || time.Now().After(cs.expires) {
		return protocol.Entry{}, false
	}
	return cs.entry, true
}

func (c *Client) putStat(rel string, ent protocol.Entry) {
	c.metaMu.Lock()
	c.statMap[rel] = cachedStat{entry: ent, expires: time.Now().Add(metaCacheTTL)}
	c.metaMu.Unlock()
}

func (c *Client) invalidate(rel string) {
	rel = cleanRel(rel)
	parent := parentRel(rel)
	c.cache.InvalidatePath(rel)
	c.metaMu.Lock()
	delete(c.statMap, rel)
	delete(c.dirMap, rel)
	delete(c.dirMap, parent)
	c.metaMu.Unlock()
}

func cleanRel(p string) string {
	c := path.Clean("/" + strings.ReplaceAll(p, "\\", "/"))
	c = strings.TrimPrefix(c, "/")
	if c == "." {
		return ""
	}
	return c
}

func parentRel(rel string) string {
	if rel == "" {
		return ""
	}
	d := path.Dir(rel)
	if d == "." || d == "/" {
		return ""
	}
	return d
}

var _ = json.Unmarshal
