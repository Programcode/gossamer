package main

import (
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/net/publicsuffix"
)

// filterSet matches requests against Adblock-style network rules. A domain list
// can only block whole hosts; these also catch trackers a site serves itself.
type filterSet struct {
	block, allow ruleIndex
	n            int
}

type ruleIndex map[uint32][]rule

// rule keeps slices of the list text, so the list is the only big allocation.
type rule struct {
	pattern string
	domains string // domain= option, unparsed
	types   uint16
	flags   uint8
}

const (
	ruleHost  = 1 << iota // ||
	ruleStart             // |
	ruleEnd               // ...|
	ruleThird
	ruleFirst
)

const (
	typeScript = 1 << iota
	typeImage
	typeStyle
	typeXHR
	typeFrame
	typeMedia
	typeFont
	typePing
	typeOther
	typeDocument
	typeWebsocket
	typeObject
	typeDefault = 1<<9 - 1
)

var ruleTypes = map[string]uint16{
	"script": typeScript, "image": typeImage, "stylesheet": typeStyle, "css": typeStyle, "xmlhttprequest": typeXHR, "xhr": typeXHR,
	"subdocument": typeFrame, "frame": typeFrame, "media": typeMedia, "font": typeFont, "ping": typePing, "other": typeOther,
	"document": typeDocument, "doc": typeDocument, "websocket": typeWebsocket, "object": typeObject, "popup": 0,
}

var destTypes = map[string]uint16{
	"script": typeScript, "worker": typeScript, "sharedworker": typeScript, "serviceworker": typeScript, "image": typeImage, "style": typeStyle, "empty": typeXHR,
	"iframe": typeFrame, "frame": typeFrame, "video": typeMedia, "audio": typeMedia, "track": typeMedia, "font": typeFont,
	"document": typeDocument, "websocket": typeWebsocket, "object": typeObject, "embed": typeObject,
}

func wordByte(c byte) bool { return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '%' }

func hashWord(s string) uint32 {
	h := uint32(2166136261)
	for i := range len(s) {
		h = (h ^ uint32(s[i])) * 16777619
	}
	return h
}

// token picks the longest whole word of a pattern: any URL that matches must contain it.
func (r *rule) token() uint32 {
	best := ""
	p := r.pattern
	for i := 0; i < len(p); {
		if !wordByte(p[i]) {
			i++
			continue
		}
		j := i
		for j < len(p) && wordByte(p[j]) {
			j++
		}
		// At an open end or next to a wildcard the word may continue in the URL.
		left := i > 0 && p[i-1] != '*' || i == 0 && r.flags&(ruleHost|ruleStart) != 0
		right := j < len(p) && p[j] != '*' || j == len(p) && r.flags&ruleEnd != 0
		if left && right && j-i > len(best) && j-i > 1 && p[i:j] != "com" && p[i:j] != "https" && p[i:j] != "www" {
			best = p[i:j]
		}
		i = j
	}
	if best == "" {
		return 0
	}
	return hashWord(best)
}

func (f *filterSet) add(list string) {
	if f.block == nil {
		f.block, f.allow = ruleIndex{}, ruleIndex{}
	}
	for l := range strings.Lines(strings.ToLower(list)) {
		l = strings.TrimSpace(l)
		if l == "" || l[0] == '!' || l[0] == '[' || strings.Contains(l, "##") || strings.Contains(l, "#@#") || strings.Contains(l, "#?#") || strings.Contains(l, "#$#") {
			continue
		}
		idx := f.block
		l, allowed := strings.CutPrefix(l, "@@")
		if allowed {
			idx = f.allow
		}
		if r, ok := parseRule(l); ok {
			t := r.token()
			idx[t] = append(idx[t], r)
			f.n++
		}
	}
}

func parseRule(l string) (r rule, ok bool) {
	r.pattern = l
	if i := strings.LastIndexByte(l, '$'); i >= 0 && !strings.HasSuffix(l, "/") {
		r.pattern = l[:i]
		var not uint16
		for o := range strings.SplitSeq(l[i+1:], ",") {
			neg := strings.HasPrefix(o, "~")
			o = strings.TrimPrefix(o, "~")
			if d, isDomain := strings.CutPrefix(o, "domain="); isDomain {
				r.domains = d
			} else if t, isType := ruleTypes[o]; isType {
				if neg {
					not |= t
				} else if r.types |= t; t == 0 {
					return r, false
				}
			} else if o == "third-party" || o == "3p" || o == "first-party" || o == "1p" {
				if neg == (o[0] == 't' || o[0] == '3') {
					r.flags |= ruleFirst
				} else {
					r.flags |= ruleThird
				}
			} else if o != "important" && o != "match-case" {
				return r, false // changes something other than whether to block
			}
		}
		if r.types == 0 {
			r.types = typeDefault &^ not
		}
	} else {
		r.types = typeDefault
	}
	p := r.pattern
	if len(p) > 1 && p[0] == '/' && p[len(p)-1] == '/' {
		return r, false // regular expressions
	}
	if q, cut := strings.CutPrefix(p, "||"); cut {
		p, r.flags = q, r.flags|ruleHost
	} else if q, cut := strings.CutPrefix(p, "|"); cut {
		p, r.flags = q, r.flags|ruleStart
	}
	if q, cut := strings.CutSuffix(p, "|"); cut {
		p, r.flags = q, r.flags|ruleEnd
	}
	r.pattern = p
	return r, len(p) > 2 || r.domains != ""
}

func separator(c byte) bool { return !wordByte(c) && c != '_' && c != '-' && c != '.' }

// matchHere reports whether pattern p matches s from its first byte.
func matchHere(p, s string, end bool) bool {
	for i := 0; i < len(p); i++ {
		switch p[i] {
		case '*':
			for p = p[i+1:]; ; s = s[1:] {
				if matchHere(p, s, end) {
					return true
				}
				if s == "" {
					return false
				}
			}
		case '^':
			if s == "" {
				return i == len(p)-1 // also matches the end of the address
			}
			if !separator(s[0]) {
				return false
			}
		default:
			if s == "" || s[0] != p[i] {
				return false
			}
		}
		s = s[1:]
	}
	return !end || s == ""
}

func (r *rule) match(u string, hostAt, hostEnd int) bool {
	end := r.flags&ruleEnd != 0
	switch {
	case r.flags&ruleStart != 0:
		return matchHere(r.pattern, u, end)
	case r.flags&ruleHost != 0:
		for i := hostAt; i < hostEnd; i++ {
			if (i == hostAt || u[i-1] == '.') && matchHere(r.pattern, u[i:], end) {
				return true
			}
		}
		return false
	}
	for i := range len(u) {
		if (r.pattern[0] == u[i] || r.pattern[0] == '*' || r.pattern[0] == '^') && matchHere(r.pattern, u[i:], end) {
			return true
		}
	}
	return false
}

func (r *rule) appliesOn(page string) bool {
	if r.domains == "" {
		return true
	}
	included, only := false, false
	for d := range strings.SplitSeq(r.domains, "|") {
		d, not := strings.CutPrefix(d, "~")
		only = only || !not
		if page == d || strings.HasSuffix(page, "."+d) {
			if not {
				return false
			}
			included = true
		}
	}
	return included || !only
}

func (x ruleIndex) match(tokens []uint32, u string, hostAt, hostEnd int, typ uint16, third bool, page string) bool {
	for _, t := range tokens {
		for i := range x[t] {
			r := &x[t][i]
			if r.types&typ != 0 && (r.flags&ruleThird == 0 || third) && (r.flags&ruleFirst == 0 || !third) && r.appliesOn(page) && r.match(u, hostAt, hostEnd) {
				return true
			}
		}
	}
	return false
}

func site(h string) string {
	if s, err := publicsuffix.EffectiveTLDPlusOne(h); err == nil {
		return s
	}
	return h
}

// blocks decides on one request, made by the page on host page.
func (f *filterSet) blocks(u *url.URL, page string, typ uint16) bool {
	if f.n == 0 || page == "" || typ == typeDocument {
		return false
	}
	s := u.String()
	s = strings.ToLower(s[:min(len(s), 2048)]) // wildcards make long addresses very slow
	hostAt := strings.Index(s, "://") + 3
	hostEnd := min(hostAt+len(u.Host), len(s))
	tokens := make([]uint32, 1, 48) // 0 holds the rules without a usable word
	for i := 0; i < len(s); {
		if !wordByte(s[i]) {
			i++
			continue
		}
		j := i
		for j < len(s) && wordByte(s[j]) {
			j++
		}
		tokens = append(tokens, hashWord(s[i:j]))
		i = j
	}
	third := site(u.Hostname()) != site(page)
	return f.block.match(tokens, s, hostAt, hostEnd, typ, third, page) && !f.allow.match(tokens, s, hostAt, hostEnd, typ, third, page)
}

// pageOf names the page behind a request, as far as the browser tells.
func pageOf(r *http.Request) string {
	for _, h := range []string{"Origin", "Referer"} {
		if u, err := url.Parse(r.Header.Get(h)); err == nil && u.Host != "" {
			return u.Hostname()
		}
	}
	return ""
}
