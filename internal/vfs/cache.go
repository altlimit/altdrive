// Package vfs implements the on-demand streaming virtual filesystem client
// with sparse LRU block caching, sequential read-ahead prefetching, and live
// push invalidation from the host peer.
package vfs

import (
	"container/list"
	"sync"
)

// DefaultBlockSize is 256 KiB — balances low random-seek latency with high
// streaming throughput over both LAN QUIC and AltEngine ChannelStream relays.
const DefaultBlockSize = 256 << 10

type blockKey struct {
	path  string
	etag  string
	index int64
}

type blockEntry struct {
	key  blockKey
	data []byte
}

// BlockCache is a concurrency-safe, byte-bounded LRU cache for file blocks.
type BlockCache struct {
	mu       sync.Mutex
	maxBytes int64
	curBytes int64
	ll       *list.List
	items    map[blockKey]*list.Element
}

// NewBlockCache creates a bounded LRU block cache (defaults to 128 MiB if <= 0).
func NewBlockCache(maxBytes int64) *BlockCache {
	if maxBytes <= 0 {
		maxBytes = 128 << 20
	}
	return &BlockCache{
		maxBytes: maxBytes,
		ll:       list.New(),
		items:    make(map[blockKey]*list.Element),
	}
}

// Get retrieves a cached block by (path, etag, blockIndex).
func (c *BlockCache) Get(path, etag string, index int64) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := blockKey{path: path, etag: etag, index: index}
	el, ok := c.items[k]
	if !ok {
		return nil, false
	}
	c.ll.MoveToFront(el)
	return el.Value.(*blockEntry).data, true
}

// Put stores a copy of data in the cache, evicting oldest entries past maxBytes.
func (c *BlockCache) Put(path, etag string, index int64, data []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := blockKey{path: path, etag: etag, index: index}
	cp := make([]byte, len(data))
	copy(cp, data)

	if el, ok := c.items[k]; ok {
		entry := el.Value.(*blockEntry)
		c.curBytes -= int64(len(entry.data))
		entry.data = cp
		c.curBytes += int64(len(cp))
		c.ll.MoveToFront(el)
	} else {
		el := c.ll.PushFront(&blockEntry{key: k, data: cp})
		c.items[k] = el
		c.curBytes += int64(len(cp))
	}
	for c.curBytes > c.maxBytes && c.ll.Len() > 0 {
		oldest := c.ll.Back()
		c.ll.Remove(oldest)
		e := oldest.Value.(*blockEntry)
		delete(c.items, e.key)
		c.curBytes -= int64(len(e.data))
	}
}

// InvalidatePath removes all cached blocks for a given relative path.
func (c *BlockCache) InvalidatePath(path string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, el := range c.items {
		if k.path == path {
			c.ll.Remove(el)
			c.curBytes -= int64(len(el.Value.(*blockEntry).data))
			delete(c.items, k)
		}
	}
}

// Stats returns current cached bytes and block count.
func (c *BlockCache) Stats() (bytes int64, blocks int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.curBytes, len(c.items)
}
