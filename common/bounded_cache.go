package common

import (
	"sync"
	"sync/atomic"
)

// BoundedCache is for small, recreatable values (regexes, routing counters).
// Hits don't wait for the writer. Only a capacity miss scans for the least
// recently used entry. Locks or credentials must not be stored here.
type BoundedCache[K comparable, V any] struct {
	entries sync.Map
	mu      sync.Mutex
	clock   atomic.Uint64
	size    int
}

const boundedEntries = 256

type recencyEntry[V any] struct {
	value V
	last  atomic.Uint64
}

func (c *BoundedCache[K, V]) Load(key K) (V, bool) {
	if v, ok := c.entries.Load(key); ok {
		item := v.(*recencyEntry[V])
		item.last.Store(c.clock.Add(1))
		return item.value, true
	}
	var zero V
	return zero, false
}
func (c *BoundedCache[K, V]) LoadOrStore(key K, value V) (V, bool) {
	if v, ok := c.Load(key); ok {
		return v, true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if v, ok := c.Load(key); ok {
		return v, true
	}
	if c.size >= boundedEntries {
		var first K
		oldest := ^uint64(0)
		c.entries.Range(func(k, v any) bool {
			if t := v.(*recencyEntry[V]).last.Load(); t < oldest {
				oldest = t
				first = k.(K)
			}
			return true
		})
		c.entries.Delete(first)
		c.size--
	}
	e := &recencyEntry[V]{value: value}
	e.last.Store(c.clock.Add(1))
	c.entries.Store(key, e)
	c.size++
	return value, false
}
