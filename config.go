package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
)

// Config is everything a user can change. The dashboard edits the first group live.
type Config struct {
	ImageQuality int     `json:"image_quality"` // 1-100, perceptual
	MaxDPR       float64 `json:"max_dpr"`       // pixels sent per CSS pixel
	VideoHeight  int     `json:"video_height"`  // tallest HLS/DASH rendition offered, 0 = untouched
	BlockAds     bool    `json:"block_ads"`
	Prefetch     bool    `json:"prefetch"`
	LazyLoad     bool    `json:"lazy_load"`
	ClearErrors  bool    `json:"clear_errors"`
	SaveData     bool    `json:"save_data"` // ask sites for their own light version

	TapToPlay     bool     `json:"tap_to_play"`    // silent autoplay waits for a tap
	AutoplayHosts []string `json:"autoplay_hosts"` // sites where video is the point

	Offline bool `json:"offline"` // let sites install service workers

	OfflineHosts   []string `json:"offline_hosts"`   // sites that always may
	MaxCompression bool     `json:"max_compression"` // smallest text, even when it's slow

	Bypass      []string `json:"bypass"`       // hosts never decrypted
	Blocklist   string   `json:"blocklist"`    // URL of a domain list
	Filters     []string `json:"filters"`      // URLs of Adblock-style lists
	Rules       []string `json:"rules"`        // extra Adblock-style rules
	Listen      string   `json:"listen"`       // HTTP proxy address, "" = off
	WireGuard   string   `json:"wireguard"`    // UDP listen address, "" = off
	Endpoint    string   `json:"endpoint"`     // public host[:port] for clients, "" = detect
	Dashboard   string   `json:"dashboard"`    // local address
	DNS         string   `json:"dns"`          // upstream resolver, "" = system
	AllowServer bool     `json:"allow_server"` // let devices reach other services on this machine
	CacheMB     int      `json:"cache_mb"`
	DiskMB      int      `json:"disk_mb"`
	Workers     int      `json:"workers"` // image encoders, 0 = one per core
	UpstreamCA  string   `json:"upstream_ca,omitempty"`
}

func defaultConfig() Config {
	return Config{
		ImageQuality: 36, MaxDPR: 3, VideoHeight: 480,
		BlockAds: true, Prefetch: true, LazyLoad: true, ClearErrors: true, SaveData: true, TapToPlay: true,
		AutoplayHosts: []string{"youtube.com", "tiktok.com", "instagram.com", "twitch.tv", "vimeo.com", "netflix.com", "facebook.com"},
		// Media these hosts serve is already as small as it gets, and their apps pin certificates.
		Bypass:    []string{"googlevideo.com", "apple.com", "icloud.com", "push.apple.com", "whatsapp.net", "signal.org", "play.googleapis.com"},
		Blocklist: "https://cdn.jsdelivr.net/gh/hagezi/dns-blocklists@latest/wildcard/pro-onlydomains.txt",
		Filters:   []string{"https://easylist.to/easylist/easylist.txt", "https://easylist.to/easylist/easyprivacy.txt"},
		// Header bidding: libraries that only ever load ads.
		Rules:  []string{"/prebid*.js$script", "||jwpcdn.com/player/*/bidding.js$script"},
		Listen: "127.0.0.1:8080", WireGuard: ":51820", Dashboard: "127.0.0.1:8088",
		// Web apps that are nothing without their worker.
		OfflineHosts: []string{"web.whatsapp.com", "mail.google.com", "drive.google.com", "docs.google.com", "calendar.google.com", "x.com", "messenger.com", "discord.com",
			"web.telegram.org", "mail.proton.me", "drive.proton.me", "app.slack.com", "teams.microsoft.com", "stackblitz.com", "webcontainer.io"},
		CacheMB: 64, DiskMB: 512,
	}
}

type configStore struct {
	path string
	mu   sync.Mutex // writers
	v    atomic.Pointer[Config]
}

func (s *configStore) get() *Config { return s.v.Load() }

func (s *configStore) set(c Config) error {
	c.ImageQuality = min(max(c.ImageQuality, 1), 100)
	c.MaxDPR = min(max(c.MaxDPR, 1), 4)
	c.VideoHeight = max(c.VideoHeight, 0)
	s.v.Store(&c)
	b, _ := json.MarshalIndent(c, "", "  ")
	return writeFile(s.path, append(b, '\n'))
}

// change applies the settings named in a JSON object and leaves the others alone.
func (s *configStore) change(b []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// A fresh copy: decoding into slices the old settings share would change those too.
	old, _ := json.Marshal(s.get())
	var c Config
	if err := json.Unmarshal(old, &c); err != nil {
		return err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return err
	}
	return s.set(c)
}

func openConfig(dir string) (*configStore, error) {
	s := &configStore{path: filepath.Join(dir, "config.json")}
	c := defaultConfig()
	b, err := os.ReadFile(s.path)
	if err == nil {
		err = json.Unmarshal(b, &c)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return s, s.set(c)
}

// writeFile replaces path atomically and keeps it private to the user.
func writeFile(path string, b []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
