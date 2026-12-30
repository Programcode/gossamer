package main

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Segments converted one by one must still play as one continuous stream.
func TestHLSSegments(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("no ffmpeg")
	}
	for _, kind := range []string{"mpegts", "fmp4"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			out, err := exec.Command(ff, "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=1920x1080:r=30:d=9", "-f", "lavfi", "-i", "sine=d=9", "-c:v", "libx264", "-preset", "ultrafast", "-b:v", "6M",
				"-g", "90", "-c:a", "aac", "-f", "hls", "-hls_time", "3", "-hls_playlist_type", "vod", "-hls_segment_type", kind, filepath.Join(dir, "v.m3u8")).CombinedOutput()
			if err != nil {
				t.Fatalf("%v %s", err, out)
			}
			client, _, _ := phone(t, http.FileServer(http.Dir(dir)))
			get := func(name string) []byte {
				res, err := client.Get("https://v.test/" + name)
				if err != nil || res.StatusCode != 200 {
					t.Fatal(name, err, res)
				}
				b, _ := io.ReadAll(res.Body)
				return b
			}
			var got []byte
			before, n := 0, 0
			pl := string(get("v.m3u8"))
			if m := mapURI.FindStringSubmatch(pl); m != nil {
				got = append(got, get(m[1])...)
			}
			for _, l := range strings.Fields(pl) {
				if strings.HasPrefix(l, "v") {
					b := get(l)
					st, _ := os.Stat(filepath.Join(dir, l))
					before, n = before+int(st.Size()), n+1
					got = append(got, b...)
				}
			}
			if n != 3 || len(got) > before/3 {
				t.Errorf("%d segments, %d -> %d bytes", n, before, len(got))
			}
			f := filepath.Join(dir, "joined")
			os.WriteFile(f, got, 0o644)
			probe, _ := exec.Command("ffprobe", "-v", "error", "-select_streams", "v", "-show_entries", "stream=width,height:frame=pts_time", "-of", "csv=p=0", f).CombinedOutput()
			var last float64
			frames := 0
			for _, l := range strings.Fields(string(probe)) {
				l = strings.Trim(l, ",")
				if l == "746,420" || l == "748,420" {
					continue
				}
				ts, err := strconv.ParseFloat(l, 64)
				if err != nil {
					t.Fatalf("unexpected %q", l)
				}
				if d := ts - last; frames > 0 && (d < 0.030 || d > 0.037) {
					t.Errorf("gap of %.3fs before frame %d", d, frames)
				}
				last = ts
				frames++
			}
			if frames != 270 || !bytes.Contains(probe, []byte(",420")) {
				t.Errorf("%d frames\n%.200s", frames, probe)
			}
		})
	}
}
