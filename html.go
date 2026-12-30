package main

import (
	"bytes"
	"io"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// htmlRewriter streams a page through, changing as little as it can, so that
// CSP nonces, hydration and Subresource Integrity keep working. All it can add
// is taptoplay.js, which removes its own tag.
type htmlRewriter struct {
	base     *url.URL
	inline   bool // inline code may be minified (no CSP hashes)
	lazy     bool
	onLink   func(u, dest string) // something the page will load
	onSRI    func(u string)       // must keep its exact bytes
	onSized  func(u string)       // a picture whose own size decides the layout
	onLang   func(lang string)
	onData   func(uri string) string // shrinks an embedded picture
	onHead   func()                  // the head is complete
	inject   []byte                  // goes first in the head
	tap      bool                    // silent autoplay waits for a tap
	styles   bool                    // style attributes are allowed (by CSP)
	utf8     bool                    // the page's encoding is known to be UTF-8
	shadow   int                     // depth in template elements, which taptoplay.js can't see into
	sources  []string                // srcsets of the picture element being read
	images   int
	rawText  atom.Atom
	rawType  string
	keepWS   int
	headDone bool
}

func attr(t *html.Token, k string) (string, bool) {
	for _, a := range t.Attr {
		if a.Key == k && a.Namespace == "" {
			return a.Val, true
		}
	}
	return "", false
}

func setAttr(t *html.Token, k, v string) {
	for i := range t.Attr {
		if t.Attr[i].Key == k {
			t.Attr[i].Val = v
			return
		}
	}
	t.Attr = append(t.Attr, html.Attribute{Key: k, Val: v})
}

func (h *htmlRewriter) resolve(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 8192 || strings.HasPrefix(s, "data:") || strings.HasPrefix(s, "blob:") {
		return ""
	}
	u, err := h.base.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	u.Fragment = ""
	return u.String()
}

func (h *htmlRewriter) run(r io.Reader, w io.Writer) error {
	z := html.NewTokenizer(r)
	z.SetMaxBuf(16 << 20)
	for {
		tt := z.Next()
		raw := z.Raw()
		if tt == html.ErrorToken {
			if err := z.Err(); err != io.EOF {
				w.Write(raw)
				return err
			}
			_, err := w.Write(raw)
			return err
		}
		h.headDone = false
		if _, err := w.Write(h.token(z, tt, raw)); err != nil {
			return err
		}
		if h.headDone && h.onHead != nil {
			h.onHead()
		}
	}
}

func (h *htmlRewriter) token(z *html.Tokenizer, tt html.TokenType, raw []byte) []byte {
	switch tt {
	case html.CommentToken:
		if disposableComment(raw) {
			return nil
		}
	case html.TextToken:
		if h.rawText != 0 {
			return h.inlineText(raw)
		}
		// Only whitespace that is pure source indentation. Text is never touched.
		if h.keepWS == 0 && len(raw) > 1 && bytes.IndexByte(raw, '\n') >= 0 && len(bytes.TrimSpace(raw)) == 0 {
			return []byte{'\n'}
		}
	case html.EndTagToken:
		h.rawText = 0
		if n, _ := z.TagName(); len(n) > 2 {
			a := atom.Lookup(n)
			h.headDone = a == atom.Head
			if a == atom.Template && h.shadow > 0 {
				h.shadow--
			}
			if (a == atom.Pre || a == atom.Textarea || a == atom.Code) && h.keepWS > 0 {
				h.keepWS--
			}
		}
	case html.StartTagToken, html.SelfClosingTagToken:
		name, more := z.TagName()
		a := atom.Lookup(name)
		if h.inject != nil && a != atom.Html {
			in := h.inject
			h.inject = nil
			if a == atom.Head { // no attributes we care about
				return append(bytes.Clone(raw), in...)
			}
			return append(in, h.start(z, tt, a, more, raw)...)
		}
		return h.start(z, tt, a, more, raw)
	}
	return raw
}

func (h *htmlRewriter) start(z *html.Tokenizer, tt html.TokenType, a atom.Atom, more bool, raw []byte) []byte {
	switch a {
	case atom.Pre, atom.Textarea, atom.Code:
		h.keepWS++
	case atom.Template:
		h.shadow++
	case atom.Script, atom.Style, atom.Link, atom.Img, atom.Iframe, atom.Video, atom.Base, atom.Audio, atom.Html, atom.Meta, atom.Picture, atom.Source:
		orig := bytes.Clone(raw) // reading attributes lowercases the buffer
		t := html.Token{Type: tt, DataAtom: a, Data: a.String()}
		for more {
			var k, v []byte
			k, v, more = z.TagAttr()
			t.Attr = append(t.Attr, html.Attribute{Key: string(k), Val: string(v)})
		}
		switch h.tag(&t) {
		case tagChanged:
			out := []byte(t.String())
			if !h.utf8 && beyondASCII(out) > beyondASCII(orig) {
				return orig // an entity became UTF-8 in a page that may use something else
			}
			return out
		case tagDropped:
			return nil
		}
		return orig
	}
	return raw
}

func beyondASCII(b []byte) (n int) {
	for _, c := range b {
		if c >= 0x80 {
			n++
		}
	}
	return
}

type tagResult int

const (
	tagSame tagResult = iota
	tagChanged
	tagDropped
)

func (h *htmlRewriter) tag(t *html.Token) tagResult {
	src, _ := attr(t, "src")
	switch t.DataAtom {
	case atom.Html:
		if l, ok := attr(t, "lang"); ok && h.onLang != nil {
			h.onLang(l)
		}
	case atom.Base:
		if v, ok := attr(t, "href"); ok && len(v) < 2048 {
			if u, err := h.base.Parse(v); err == nil {
				h.base = u
			}
		}
	case atom.Script:
		h.rawText = atom.Script
		h.rawType, _ = attr(t, "type")
		h.sri(t, src)
		if u := h.resolve(src); u != "" {
			h.onLink(u, "script")
		}
	case atom.Style:
		h.rawText = atom.Style
	case atom.Link:
		rel, _ := attr(t, "rel")
		href, _ := attr(t, "href")
		as, _ := attr(t, "as")
		rel = strings.ToLower(rel)
		h.sri(t, href)
		u := h.resolve(href)
		switch {
		case rel == "prefetch", rel == "prerender", rel == "preload" && as == "video", rel == "preload" && as == "audio":
			return tagDropped // data for pages that may never be opened
		case u == "":
		case rel == "stylesheet":
			h.onLink(u, "style")
		case rel == "modulepreload", rel == "preload" && as == "script":
			h.onLink(u, "script")
		case rel == "preload" && as == "style":
			h.onLink(u, "style")
		case rel == "preload" && as == "font":
			h.onLink(u, "font")
		case rel == "preload" && as == "image":
			if _, ok := attr(t, "imagesrcset"); !ok {
				h.onLink(u, "image")
			}
		}
	case atom.Meta:
		if c, ok := attr(t, "charset"); ok {
			h.utf8 = strings.EqualFold(strings.TrimSpace(c), "utf-8")
		}
		if e, _ := attr(t, "http-equiv"); strings.EqualFold(e, "content-security-policy") {
			c, _ := attr(t, "content")
			h.inline = h.inline && !strings.Contains(c, "'sha")
			h.styles = h.styles && inlineStyles([]string{c})
		}
	case atom.Picture:
		h.sources = h.sources[:0]
	case atom.Source:
		if v, ok := attr(t, "srcset"); ok && len(h.sources) < 32 {
			h.sources = append(h.sources, v)
		}
	case atom.Img:
		return h.img(t, src)
	case atom.Iframe:
		if _, ok := attr(t, "loading"); !ok && h.lazy && src != "" && embed(t) {
			setAttr(t, "loading", "lazy")
			return tagChanged
		}
	case atom.Video, atom.Audio:
		_, auto := attr(t, "autoplay")
		if _, muted := attr(t, "muted"); auto && muted && h.tap && h.shadow == 0 && t.DataAtom == atom.Video {
			// taptoplay.js takes it from here
			t.Attr = slices.DeleteFunc(t.Attr, func(a html.Attribute) bool { return a.Key == "autoplay" })
			setAttr(t, "preload", "none")
			setAttr(t, "data-gossamer", "auto")
			return tagChanged
		}
		// Players wait for the metadata, so that much has to load.
		if p, ok := attr(t, "preload"); ok && !auto && p != "none" && p != "metadata" {
			setAttr(t, "preload", "metadata")
			return tagChanged
		}
	}
	return tagSame
}

func (h *htmlRewriter) sri(t *html.Token, u string) {
	if v, ok := attr(t, "integrity"); ok && v != "" {
		if u = h.resolve(u); u != "" {
			h.onSRI(u)
		}
	}
}

// embed tells a video or map in the page from a hidden frame that sites use to
// talk to each other. A hidden one would wait forever if it were lazy.
func embed(t *html.Token) bool {
	style, _ := attr(t, "style")
	if _, hidden := attr(t, "hidden"); hidden || strings.Contains(strings.ReplaceAll(style, " ", ""), "display:none") {
		return false
	}
	if _, ok := attr(t, "allowfullscreen"); ok {
		return true
	}
	height, _ := attr(t, "height")
	n, _ := strconv.Atoi(strings.TrimSuffix(height, "px"))
	return n >= 100
}

// candidates lists the addresses in a srcset.
func candidates(srcset string) (l []string) {
	for s := strings.TrimLeft(srcset, " \t\r\n\f,"); s != ""; s = strings.TrimLeft(s, " \t\r\n\f,") {
		i := strings.IndexAny(s, " \t\r\n\f")
		if i < 0 {
			i = len(s)
		}
		u := s[:i]
		s = s[i:]
		if strings.HasSuffix(u, ",") { // no descriptor
			u = strings.TrimRight(u, ",")
		} else if i = strings.IndexByte(s, ','); i >= 0 {
			s = s[i:]
		} else {
			s = ""
		}
		l = append(l, u)
	}
	return
}

func isLength(s string) bool { n, err := strconv.Atoi(s); return err == nil && n > 0 }

// img makes Chrome tell us how wide the picture really is. A lazy image is
// fetched after layout, and with sizes=auto the request carries that width.
func (h *htmlRewriter) img(t *html.Token, src string) tagResult {
	h.images++
	loading, hasLoading := attr(t, "loading")
	srcset, hasSet := attr(t, "srcset")
	sizes, hasSizes := attr(t, "sizes")
	width, _ := attr(t, "width")
	height, _ := attr(t, "height")
	if u := h.resolve(src); u != "" && !hasSet {
		h.onLink(u, "image")
	}
	// From a srcset the browser works out the displayed size using the file's own
	// pixels, unless the tag gives a width.
	if width == "" && h.onSized != nil {
		for _, set := range append(h.sources, srcset) {
			for _, c := range candidates(set) {
				if u := h.resolve(c); u != "" {
					h.onSized(u)
				}
			}
		}
	}
	h.sources = h.sources[:0]
	res := tagSame
	if h.onData != nil && len(src) > 1600 && strings.HasPrefix(src, "data:image/") {
		if d := h.onData(src); len(d) < len(src) {
			setAttr(t, "src", d)
			res = tagChanged
		}
	}
	if prio, _ := attr(t, "fetchpriority"); h.lazy && !hasLoading && h.images > 4 && prio != "high" && (src != "" || hasSet) {
		setAttr(t, "loading", "lazy")
		loading, res = "lazy", tagChanged
	}
	// sizes=auto applies size containment, so only where the size is known.
	if !h.lazy || !h.styles || !strings.EqualFold(loading, "lazy") || !isLength(width) || !isLength(height) {
		return res
	}
	contain := func() {
		style, _ := attr(t, "style")
		if style = strings.TrimRight(style, "; "); style != "" {
			style += ";"
		}
		setAttr(t, "style", style+"contain-intrinsic-size:"+width+"px "+height+"px")
		res = tagChanged
	}
	switch {
	case hasSizes && !strings.HasPrefix(strings.ToLower(strings.TrimSpace(sizes)), "auto"):
		setAttr(t, "sizes", "auto, "+sizes)
		contain()
	case !hasSizes && (!hasSet || strings.Contains(srcset, "w,") || strings.HasSuffix(strings.TrimSpace(srcset), "w")):
		setAttr(t, "sizes", "auto")
		contain()
	}
	return res
}

func (h *htmlRewriter) inlineText(raw []byte) []byte {
	if !h.inline || len(raw) < 512 {
		return raw
	}
	k := kindCSS
	if h.rawText == atom.Script {
		switch ty := strings.ToLower(h.rawType); {
		case ty == "", ty == "module", ty == "text/javascript", ty == "application/javascript":
			k = kindJS
		case strings.HasSuffix(ty, "json"):
			k = kindJSON
		default:
			return raw // templates and formats we don't know
		}
	}
	out := minifyText(k, raw)
	if low := bytes.ToLower(out); bytes.Contains(low, []byte("</script")) || bytes.Contains(low, []byte("<!--")) {
		return raw
	}
	return out
}

// disposableComment keeps anything that could be a marker for a framework
// (React, Vue, Svelte, Angular, Lit, Knockout), ESI or conditional comments.
func disposableComment(raw []byte) bool {
	if len(raw) < 24 || !bytes.HasPrefix(raw, []byte("<!--")) {
		return false
	}
	c := string(bytes.TrimSpace(bytes.TrimSuffix(raw[4:], []byte("-->"))))
	if c == "" || strings.ContainsAny(c[:1], "[/$?#!<{&") || strings.Count(c, " ") < 2 {
		return false
	}
	for _, p := range []string{"ko ", "lit", "astro", "bindings", "Blazor", "esi", "ng", "wp:", "qv"} {
		if strings.HasPrefix(c, p) {
			return false
		}
	}
	return true
}
