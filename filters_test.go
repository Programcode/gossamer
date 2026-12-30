package main

import (
	"net/url"
	"testing"
)

func TestFilters(t *testing.T) {
	f := &filterSet{}
	f.add("! comment\n||ads.test^$third-party\n/prebid*.js$script\n||site.test/metrics/*/collect\n@@||ads.test/ok.js$script,domain=good.test\n-banner-300x250.\n|https://start.test/x|\n||img.test^$image,domain=~keep.test\n||rx.test^$removeparam=a\nsite.test##.ad\n/regex[0-9]/\n||frame.test^$subdocument\n")
	for _, c := range []struct {
		u, page string
		typ     uint16
		want    bool
	}{
		{"https://x.ads.test/a", "site.test", typeScript, true},
		{"https://x.ads.test/a", "www.ads.test", typeScript, false},
		{"https://notads.test/a", "site.test", typeScript, false},
		{"https://ads.test.evil.test/a", "site.test", typeScript, false},
		{"https://cdn.test/js/Prebid11.33.0.js?v=1", "site.test", typeScript, true},
		{"https://cdn.test/js/prebid11.33.0.js", "site.test", typeImage, false},
		{"https://www.site.test/metrics/v1/collect?x", "site.test", typeXHR, true},
		{"https://ads.test/ok.js", "good.test", typeScript, false},
		{"https://ads.test/ok.js", "bad.test", typeScript, true},
		{"https://a.test/top-banner-300x250.png", "a.test", typeImage, true},
		{"https://start.test/x", "a.test", typeImage, true},
		{"https://start.test/xy", "a.test", typeImage, false},
		{"https://img.test/a.png", "keep.test", typeImage, false},
		{"https://img.test/a.png", "b.test", typeImage, true},
		{"https://rx.test/", "b.test", typeScript, false},
		{"https://frame.test/", "b.test", typeFrame, true},
		{"https://frame.test/", "b.test", typeScript, false},
		{"https://x.ads.test/", "", typeDocument, false},
	} {
		u, _ := url.Parse(c.u)
		if got := f.blocks(u, c.page, c.typ); got != c.want {
			t.Errorf("%s on %s: %v", c.u, c.page, got)
		}
	}
}
