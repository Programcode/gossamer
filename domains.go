package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

// domainSet matches a host against itself and its parents. It holds sorted
// 64-bit hashes, so 240,000 domains take 2 MB and a lookup well under a microsecond.
type domainSet []uint64

func hashDomain(s string) uint64 {
	h := uint64(14695981039346656037)
	for i := range len(s) {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		h = (h ^ uint64(c)) * 1099511628211
	}
	return h
}

func newDomainSet(names []string) domainSet {
	s := make(domainSet, 0, len(names))
	for _, n := range names {
		if n = strings.Trim(strings.TrimSpace(n), ".*"); n != "" {
			s = append(s, hashDomain(n))
		}
	}
	slices.Sort(s)
	return s
}

func (s domainSet) has(host string) bool {
	host = strings.TrimSuffix(host, ".")
	for host != "" && len(s) > 0 {
		if _, ok := slices.BinarySearch(s, hashDomain(host)); ok {
			return true
		}
		_, host, _ = strings.Cut(host, ".")
	}
	return false
}

func parseBlocklist(b []byte) domainSet {
	var names []string
	for l := range strings.Lines(string(b)) {
		if l[0] != '#' {
			names = append(names, l)
		}
	}
	return newDomainSet(names)
}

type blocklist struct {
	set     atomic.Pointer[domainSet]
	filters atomic.Pointer[filterSet]
	path    string // domains
	dir     string
	rules   []string
}

func openBlocklist(dir string, rules []string) *blocklist {
	b := &blocklist{path: filepath.Join(dir, "blocklist.txt"), dir: dir, rules: rules}
	b.set.Store(&domainSet{})
	b.loadFilters()
	if raw, err := os.ReadFile(b.path); err == nil {
		s := parseBlocklist(raw)
		b.set.Store(&s)
	}
	return b
}

func (b *blocklist) has(host string) bool { return b.set.Load().has(host) }

func (b *blocklist) blocks(u *url.URL, page string, typ uint16) bool {
	if b.has(u.Hostname()) {
		return true
	}
	f := b.filters.Load()
	return f != nil && f.blocks(u, page, typ)
}

func (b *blocklist) filterPath(i int) string {
	return filepath.Join(b.dir, fmt.Sprintf("filters-%d.txt", i))
}

func (b *blocklist) loadFilters() {
	f := &filterSet{}
	f.add(strings.Join(b.rules, "\n"))
	for i := 0; ; i++ {
		raw, err := os.ReadFile(b.filterPath(i))
		if err != nil {
			break
		}
		f.add(string(raw))
	}
	b.filters.Store(f)
}

// refresh starts from the copies on disk, so a restart never waits for a download.
func (b *blocklist) refresh(ctx context.Context, c *http.Client, domains string, filters []string) {
	for {
		wait := 24 * time.Hour
		if st, err := os.Stat(b.path); err != nil || time.Since(st.ModTime()) > wait {
			if err := b.update(ctx, c, domains, filters); err != nil {
				log.Printf("blocklist: %v", err)
				wait = time.Minute
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (b *blocklist) update(ctx context.Context, c *http.Client, domains string, filters []string) error {
	for i, u := range filters {
		raw, err := download(ctx, c, u)
		if err != nil {
			return err
		}
		if err := writeFile(b.filterPath(i), raw); err != nil {
			return err
		}
	}
	os.Remove(b.filterPath(len(filters)))
	b.loadFilters()
	raw, err := download(ctx, c, domains)
	if err != nil {
		return err
	}
	s := parseBlocklist(raw)
	b.set.Store(&s)
	return writeFile(b.path, raw)
}

func download(ctx context.Context, c *http.Client, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	res, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	if err == nil && (res.StatusCode != 200 || len(raw) < 1000) {
		err = fmt.Errorf("%s: status %d, %d bytes", url, res.StatusCode, len(raw))
	}
	return raw, err
}
