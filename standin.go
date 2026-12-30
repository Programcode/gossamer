package main

import (
	"bytes"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// Tag managers and analytics are the largest scripts on many pages and do
// nothing for the reader. Blocking them outright breaks sites that wait for
// their callbacks, so they are replaced by a few bytes that answer them, the
// way uBlock Origin has done for years.
const tagStandIn = `(()=>{let w=window,n=%NAME%,d=w[n]=Array.isArray(w[n])?w[n]:[],p=[].push,c=e=>{try{let o=e&&e.length>1?e[2]:e,f=o&&(o.eventCallback||o.event_callback);typeof f=="function"&&setTimeout(f,1)}catch{}};d.forEach(c);d.push=function(...a){a.forEach(c);return p.apply(d,a)};w.gtag=w.gtag||function(){d.push(arguments)};w.google_tag_manager=w.google_tag_manager||{dataLayer:{name:n}}})()`

var layerName = regexp.MustCompile(`^[A-Za-z_$][\w$]*$`)

func tagManagerURL(u *url.URL) bool {
	if !strings.HasSuffix(u.Hostname(), "googletagmanager.com") {
		return false
	}
	return u.Path == "/gtm.js" || u.Path == "/gtag/js" || u.Path == "/gtag/destination"
}

// isTagManager recognizes the same script when a site serves it itself.
func isTagManager(b []byte) bool {
	b = b[:min(len(b), 4<<10)]
	return bytes.Contains(b, []byte(`"resource": {`)) && bytes.Contains(b, []byte(`"version":`)) && bytes.Contains(b, []byte(`"macros":[`))
}

func tagScript(u *url.URL) []byte {
	name := u.Query().Get("l")
	if !layerName.MatchString(name) {
		name = "dataLayer"
	}
	return []byte(strings.Replace(tagStandIn, "%NAME%", `"`+name+`"`, 1))
}

func standIn(w http.ResponseWriter, r *http.Request) bool {
	if !tagManagerURL(r.URL) || r.Method != "GET" {
		return false
	}
	h := w.Header()
	h["Date"] = nil
	h.Set("Content-Type", "text/javascript")
	h.Set("Cache-Control", "max-age=604800")
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Cross-Origin-Resource-Policy", "cross-origin")
	w.Write(tagScript(r.URL))
	return true
}

// Languages written in other alphabets. Anything unknown counts as one of them.
var otherScripts = map[string]bool{}

func init() {
	for _, l := range strings.Fields("ab am ar as av ba be bg bn bo ce chr ckb cv dv dz el fa gu he hi hy ii iu ja ka kk km kn ko ky lo mai mk ml mn mr my ne or os pa ps ru sa sd si sr syr ta te tg th ti tt ug uk ur uz yi yue zh") {
		otherScripts[l] = true
	}
}

func latinScript(langs string) bool {
	if strings.TrimSpace(langs) == "" {
		return false
	}
	for _, l := range strings.Split(langs, ",") {
		l, _, _ = strings.Cut(strings.ToLower(strings.TrimSpace(l)), ";")
		l, _, _ = strings.Cut(l, "-")
		l, _, _ = strings.Cut(l, "_")
		if l == "" || l == "*" || l == "und" || otherScripts[l] {
			return false
		}
	}
	return true
}
