package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Every recorded web font must survive, and the total must shrink.
func TestFontCorpus(t *testing.T) {
	files, _ := filepath.Glob("bench/corpus/*/index.jsonl")
	if len(files) == 0 {
		t.Skip("no corpus")
	}
	seen := map[string]bool{}
	var orig, hint, latin, n int
	t0 := time.Now()
	for _, f := range files {
		fh, _ := os.Open(f)
		sc := bufio.NewScanner(fh)
		sc.Buffer(nil, 4<<20)
		for sc.Scan() {
			var e struct {
				Body, URL string
				Size      int
			}
			json.Unmarshal(sc.Bytes(), &e)
			if seen[e.Body] || e.Size < 2000 {
				continue
			}
			seen[e.Body] = true
			b, _ := os.ReadFile(filepath.Join(filepath.Dir(f), "body", e.Body))
			if s := string(b[:min(4, len(b))]); s != "wOF2" && s != "wOFF" && s != "OTTO" && s != "\x00\x01\x00\x00" {
				continue
			}
			n++
			a, c := slimFont(b, false), slimFont(b, true)
			if a == nil || c == nil {
				t.Errorf("failed: %s", e.URL)
				continue
			}
			orig, hint, latin = orig+len(b), hint+min(len(a), len(b)), latin+min(len(c), len(b))
		}
		fh.Close()
	}
	fmt.Printf("%d fonts: %d KB, without hints %d KB, latin %d KB, %v each\n", n, orig/1000, hint/1000, latin/1000, time.Since(t0)/time.Duration(2*n))
	if hint > orig*85/100 {
		t.Error("hinting was not removed")
	}
}

func TestLatinScript(t *testing.T) {
	for s, want := range map[string]bool{"en": true, "hu-HU,hu;q=0.9,en;q=0.8": true, "en,ru;q=0.5": false, "": false, "*": false, "zh-Hans": false, "de_AT": true} {
		if latinScript(s) != want {
			t.Errorf("%q", s)
		}
	}
}
