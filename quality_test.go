package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// TestBatch encodes a list of images for bench/quality.py. Skipped otherwise.
func TestBatch(t *testing.T) {
	list := os.Getenv("GOSSAMER_BATCH")
	if list == "" {
		t.Skip()
	}
	var jobs []struct {
		In, Out        string
		Width, Quality int
	}
	b, _ := os.ReadFile(list)
	if err := json.Unmarshal(b, &jobs); err != nil {
		t.Fatal(err)
	}
	type res struct {
		Size int
		Type string
		Ms   float64
	}
	out := make([]res, len(jobs))
	var wg sync.WaitGroup
	slots := make(chan struct{}, 2)
	for i, j := range jobs {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			raw, err := os.ReadFile(j.In)
			if err != nil {
				t.Error(err)
				return
			}
			t0 := time.Now()
			o, typ := optimizeImage(raw, imageJob{maxW: j.Width, exact: true, avif: true, quality: j.Quality})
			ms := float64(time.Since(t0).Microseconds()) / 1000
			if o == nil {
				o, typ = raw, "original"
			}
			os.WriteFile(j.Out, o, 0o644)
			out[i] = res{len(o), typ, ms}
		})
	}
	wg.Wait()
	r, _ := json.Marshal(out)
	os.WriteFile(list+".out", r, 0o644)
}

// TestCost reports what each kind of picture costs: GOSSAMER_COST=site,site
func TestCost(t *testing.T) {
	sites := os.Getenv("GOSSAMER_COST")
	if sites == "" {
		t.Skip()
	}
	cpu := func() time.Duration {
		var u syscall.Rusage
		syscall.Getrusage(syscall.RUSAGE_SELF, &u)
		return time.Duration(u.Utime.Nano() + u.Stime.Nano())
	}
	type sum struct {
		n, in, out int
		cpu        time.Duration
	}
	total := map[string]*sum{}
	for _, site := range strings.Split(sites, ",") {
		f, err := os.Open("bench/corpus/" + site + "/index.jsonl")
		if err != nil {
			t.Fatal(err)
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(nil, 4<<20)
		seen := map[string]bool{}
		for sc.Scan() {
			var e struct {
				Body   string
				Status int
			}
			json.Unmarshal(sc.Bytes(), &e)
			if seen[e.Body] || e.Status != 200 {
				continue
			}
			seen[e.Body] = true
			b, _ := os.ReadFile("bench/corpus/" + site + "/body/" + e.Body)
			k, anim := sniffImage(b)
			if k == formatUnknown || len(b) < 400 {
				continue
			}
			c := cpu()
			o, typ := optimizeImage(b, imageJob{maxW: 1088, avif: true, quality: defaultConfig().ImageQuality})
			d := cpu() - c
			if o == nil {
				o, typ = b, "kept"
			}
			for _, key := range []string{fmt.Sprintf("%d anim=%v -> %s", k, anim, typ), "all"} {
				if total[key] == nil {
					total[key] = &sum{}
				}
				s := total[key]
				s.n, s.in, s.out, s.cpu = s.n+1, s.in+len(b), s.out+len(o), s.cpu+d
			}
		}
	}
	for k, s := range total {
		fmt.Printf("%-32s n %4d  %8d KB -> %6d KB  %7.2fs\n", k, s.n, s.in/1000, s.out/1000, s.cpu.Seconds())
	}
}
