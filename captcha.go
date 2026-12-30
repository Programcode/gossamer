package main

import (
	"net/http"
	"strings"
)

// reCAPTCHA is 340 KB, and many sites include it on every page for a form few
// people open. This stand-in offers the same functions and fetches the real
// script the moment the page calls one, then hands the call over.
const captchaScript = `(()=>{let w=window,d=document,s=d.currentScript,u=new URL(s&&s.src||"%SRC%"),p=u.searchParams,g=w.grecaptcha=w.grecaptcha||{},t=%ENT%?g.enterprise=g.enterprise||{}:g;if(t.execute)return;
let R=p.get("render"),cb=p.get("onload"),L,n=0,real=()=>L||(L=new Promise(ok=>{p.set("gossamer","1");if(cb){p.set("onload","__gsmcap");w.__gsmcap=ok}else p.set("onload","__gsmcap"),w.__gsmcap=ok;let e=d.createElement("script");e.src=u;s&&s.nonce&&(e.nonce=s.nonce);(d.head||d.documentElement).append(e)}).then(()=>w.grecaptcha.enterprise&&%ENT%?w.grecaptcha.enterprise:w.grecaptcha));
t.ready=f=>{L?real().then(f):setTimeout(f)};t.execute=(...a)=>real().then(c=>c.execute(...a));t.render=(...a)=>{let i=n++;real().then(c=>c.render(...a));return i};t.reset=(...a)=>{L&&real().then(c=>c.reset(...a))};t.getResponse=()=>"";
let go=()=>{if(R!="explicit"&&d.querySelector(".g-recaptcha"))real();if(cb)typeof w[cb]=="function"&&w[cb]()};d.readyState=="loading"?d.addEventListener("DOMContentLoaded",go):setTimeout(go)})()`

func captchaFacade(w http.ResponseWriter, r *http.Request) bool {
	h := hostOnly(r.URL.Host)
	if h != "www.google.com" && h != "www.recaptcha.net" || r.Method != "GET" {
		return false
	}
	ent := "false"
	switch r.URL.Path {
	case "/recaptcha/api.js":
	case "/recaptcha/enterprise.js":
		ent = "true"
	default:
		return false
	}
	q := r.URL.Query()
	if q.Has("gossamer") {
		q.Del("gossamer")
		r.URL.RawQuery = q.Encode()
		return false
	}
	w.Header()["Date"] = nil
	w.Header().Set("Content-Type", "text/javascript")
	w.Header().Set("Cache-Control", "max-age=86400")
	w.Header().Set("Cross-Origin-Resource-Policy", "cross-origin")
	src := strings.NewReplacer(`"`, "%22", `\`, "%5C", "<", "%3C").Replace(r.URL.String())
	w.Write([]byte(strings.NewReplacer("%ENT%", ent, "%SRC%", src).Replace(captchaScript)))
	return true
}
