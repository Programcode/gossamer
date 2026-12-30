package main

import (
	"container/list"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Results are keyed by the hash of the original bytes plus the settings used.
// There is no staleness to get wrong: a changed file is a different key.
type cacheKey [32]byte

func keyOf(body []byte, params ...int) cacheKey {
	h := sha256.New()
	h.Write(body)
	for _, p := range params {
		h.Write(binary.LittleEndian.AppendUint64(nil, uint64(p)))
	}
	return cacheKey(h.Sum(nil))
}

// result is an optimized body. An empty body means "keep the original".
type result struct {
	body     []byte
	typ, enc string
}

type cacheEntry struct {
	key cacheKey
	r   result
}

type cache struct {
	mu        sync.Mutex
	ll        *list.List
	m         map[cacheKey]*list.Element
	size, max int
	dir       string
	diskMax   int64
	calls     map[cacheKey]*call
}

type call struct {
	done chan struct{}
	r    result
}

func newCache(dir string, memMB, diskMB int) *cache {
	c := &cache{ll: list.New(), m: map[cacheKey]*list.Element{}, max: memMB << 20, dir: dir, diskMax: int64(diskMB) << 20, calls: map[cacheKey]*call{}}
	os.MkdirAll(dir, 0o700)
	return c
}

func (c *cache) get(k cacheKey) (result, bool) {
	c.mu.Lock()
	if e, ok := c.m[k]; ok {
		c.ll.MoveToFront(e)
		c.mu.Unlock()
		return e.Value.(*cacheEntry).r, true
	}
	c.mu.Unlock()
	b, err := os.ReadFile(c.file(k))
	if err != nil || len(b) < 2 {
		return result{}, false
	}
	t, e := int(b[0]), int(b[1])
	if len(b) < 2+t+e {
		return result{}, false
	}
	r := result{typ: string(b[2 : 2+t]), enc: string(b[2+t : 2+t+e]), body: b[2+t+e:]}
	c.remember(k, r)
	return r, true
}

func (c *cache) file(k cacheKey) string { return filepath.Join(c.dir, hex.EncodeToString(k[:16])) }

func (c *cache) remember(k cacheKey, r result) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.m[k]; ok {
		c.size -= len(e.Value.(*cacheEntry).r.body) + 256
		c.ll.Remove(e)
	}
	c.m[k] = c.ll.PushFront(&cacheEntry{k, r})
	c.size += len(r.body) + 256
	for c.size > c.max && c.ll.Len() > 1 {
		e := c.ll.Back()
		old := c.ll.Remove(e).(*cacheEntry)
		c.size -= len(old.r.body) + 256
		delete(c.m, old.key)
	}
}

func (c *cache) put(k cacheKey, r result) {
	c.remember(k, r)
	if c.diskMax > 0 && len(r.typ) < 256 {
		b := append([]byte{byte(len(r.typ)), byte(len(r.enc))}, r.typ+r.enc...)
		writeFile(c.file(k), append(b, r.body...))
	}
}

// busy marks an answer that was given up on and must not be remembered.
const busy = "busy"

// do runs fn once per key however many requests want the answer.
func (c *cache) do(k cacheKey, fn func() result) result {
	if r, ok := c.get(k); ok {
		return r
	}
	c.mu.Lock()
	if w, ok := c.calls[k]; ok {
		c.mu.Unlock()
		<-w.done
		if w.r.enc == busy {
			return result{}
		}
		return w.r
	}
	w := &call{done: make(chan struct{})}
	c.calls[k] = w
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.calls, k)
		c.mu.Unlock()
		close(w.done)
	}()
	w.r = fn()
	if w.r.enc == busy {
		return result{}
	}
	c.put(k, w.r)
	return w.r
}

// prune deletes the least recently written files once the folder is too big.
func (c *cache) prune() {
	for ; ; time.Sleep(10 * time.Minute) {
		ents, _ := os.ReadDir(c.dir)
		type f struct {
			name string
			size int64
			t    time.Time
		}
		var fs []f
		var total int64
		for _, e := range ents {
			if i, err := e.Info(); err == nil {
				size := (i.Size() + 4095) &^ 4095 // what it takes on disk
				fs = append(fs, f{e.Name(), size, i.ModTime()})
				total += size
			}
		}
		sort.Slice(fs, func(i, j int) bool { return fs[i].t.Before(fs[j].t) })
		for _, x := range fs {
			if total <= c.diskMax {
				break
			}
			os.Remove(filepath.Join(c.dir, x.name))
			total -= x.size
		}
	}
}
