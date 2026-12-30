package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type tally struct {
	Count  int64 `json:"count"`
	Before int64 `json:"before"`
	After  int64 `json:"after"`
}

type stats struct {
	blocked, prefetched atomic.Int64
	mu                  sync.Mutex
	cats                map[string]*tally
	path                string
	wgSeen, tlsOK       atomic.Bool
}

type statsFile struct {
	Blocked    int64             `json:"blocked"`
	Prefetched int64             `json:"prefetched"`
	Categories map[string]*tally `json:"categories"`
}

func openStats(dir string) *stats {
	s := &stats{cats: map[string]*tally{}, path: filepath.Join(dir, "stats.json")}
	var f statsFile
	if b, err := os.ReadFile(s.path); err == nil && json.Unmarshal(b, &f) == nil && f.Categories != nil {
		s.cats = f.Categories
		s.blocked.Store(f.Blocked)
		s.prefetched.Store(f.Prefetched)
	}
	return s
}

func (s *stats) snapshot() statsFile {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := statsFile{Blocked: s.blocked.Load(), Prefetched: s.prefetched.Load(), Categories: map[string]*tally{}}
	for k, v := range s.cats {
		t := *v
		f.Categories[k] = &t
	}
	return f
}

func (s *stats) save() {
	b, _ := json.Marshal(s.snapshot())
	writeFile(s.path, b)
}

func (s *stats) loop() {
	for range time.Tick(30 * time.Second) {
		s.save()
	}
}

func (s *stats) reset() {
	s.mu.Lock()
	s.cats = map[string]*tally{}
	s.mu.Unlock()
	s.blocked.Store(0)
	s.prefetched.Store(0)
	s.save()
}

func (s *stats) add(cat string, before, after int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.cats[cat]
	if t == nil {
		t = &tally{}
		s.cats[cat] = t
	}
	t.Count++
	t.Before += before
	t.After += after
}

func categoryOf(ct string, k textKind) string {
	switch {
	case strings.HasPrefix(ct, "image/"):
		return "images"
	case strings.HasPrefix(ct, "video/"), strings.HasPrefix(ct, "audio/"), strings.HasSuffix(ct, "mpegurl"), ct == "application/dash+xml":
		return "media"
	}
	switch k {
	case kindHTML:
		return "pages"
	case kindJS:
		return "scripts"
	case kindCSS:
		return "styles"
	case kindFont:
		return "fonts"
	case kindJSON, kindOther:
		return "data"
	}
	return "other"
}
