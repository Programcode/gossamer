(() => {
  document.currentScript?.remove() // frameworks compare the page with what they expect
  // Silent clips that start by themselves wait for a tap, as they do on a phone
  // in low-power mode. Sites already handle the refusal, because browsers do this.
  const M = HTMLMediaElement.prototype, allowed = new WeakSet, waiting = new WeakMap, known = new WeakSet, stripped = new WeakSet
  const prop = k => Object.getOwnPropertyDescriptor(M, k)
  const srcOf = prop('src'), auto = prop('autoplay'), stream = prop('srcObject'), play = M.play
  const video = e => e instanceof HTMLVideoElement
  const silent = v => v.muted || v.defaultMuted || !v.volume
  // Cameras and calls have a stream. A video outside the page is a texture for a canvas.
  const idle = v => video(v) && !allowed.has(v) && silent(v) && !v.srcObject && v.isConnected
  // The page may be passing on somebody's tap, from a play button of its own.
  // Each tap is good for one clip, so that "Accept cookies" doesn't start them all.
  let spent = -1e9
  const spend = () => { spent = performance.now() }
  const tapped = () => navigator.userActivation?.isActive && performance.now() - spent > 5000
  const held = v => idle(v) && !tapped()
  const file = v => {
    const s = v.getAttribute('src') || v.querySelector('source')?.getAttribute('src')
    try { const u = new URL(s, document.baseURI); return s && u.protocol === 'https:' && /\.(mp4|m4v|mov|webm)$/i.test(u.pathname) ? u.href : '' } catch { return '' }
  }
  const hold = v => {
    v.preload = 'none'
    // A player that moves on to another clip needs another picture.
    if (v.poster.includes('/.gossamer-poster?') && !v.poster.endsWith(encodeURIComponent(file(v)))) v.removeAttribute('poster')
    if (v.hasAttribute('autoplay') || v.dataset.gossamer === 'auto') stripped.add(v)
    v.removeAttribute('autoplay')
    if (!v.poster && file(v)) near.observe(v)
    if (known.has(v)) return
    known.add(v)
    if (v.controls) return delete v.dataset.gossamer
    v.dataset.gossamer = 'tap'
    const pip = v.disablePictureInPicture
    v.setAttribute('controlslist', 'nodownload nofullscreen noremoteplayback noplaybackrate')
    v.controls = v.disablePictureInPicture = true
    undo.set(v, () => { undo.delete(v); v.controls = false; v.disablePictureInPicture = pip; v.removeAttribute('controlslist'); delete v.dataset.gossamer })
    v.addEventListener('playing', () => undo.get(v)?.(), { once: true })
  }
  const undo = new WeakMap
  const start = v => { if (!tapped()) return hold(v), false; allowed.add(v); spend(); return true }
  // Without a picture of its own the clip would be a hole, so ask for its first
  // frame once it is about to scroll into view.
  const near = new IntersectionObserver(l => {
    for (const { target: v, isIntersecting, boundingClientRect: r } of l) if (isIntersecting) {
      near.unobserve(v)
      if (!v.poster && file(v)) v.poster = '/.gossamer-poster?w=' + Math.ceil(r.width * devicePixelRatio) + '&u=' + encodeURIComponent(file(v))
    }
  }, { rootMargin: '400px 200px' })
  // Of the browser's own controls only the play button stays, so the picture isn't dimmed.
  try {
    const css = new CSSStyleSheet, part = 'video[data-gossamer=tap]::-webkit-media-controls-'
    css.replaceSync(['timeline', 'current-time-display', 'time-remaining-display', 'mute-button', 'volume-slider', 'volume-control-container', 'fullscreen-button', 'overflow-button', 'overlay-play-button'].map(p => part + p + '{display:none!important}').join('') +
      part + 'panel{background:none!important}' + part + 'play-button{background-color:#0009!important;border-radius:50%!important;opacity:1!important;filter:none!important}')
    document.adoptedStyleSheets.push(css)
  } catch {}
  const release = v => {
    allowed.add(v)
    if (waiting.has(v)) { const s = waiting.get(v); waiting.delete(v); srcOf.set.call(v, s) }
    if (known.has(v)) v.preload = 'auto'
  }
  M.play = function () {
    if (held(this)) {
      hold(this)
      return Promise.reject(new DOMException('play() failed because the user didn\'t interact with the document first.', 'NotAllowedError'))
    }
    if (video(this) && !allowed.has(this) && (known.has(this) || tapped() || !this.isConnected)) {
      if (idle(this)) spend()
      release(this)
    }
    return play.call(this)
  }
  // A MediaSource player downloads as soon as it is attached, playing or not.
  Object.defineProperty(M, 'src', { ...srcOf, get() { return waiting.get(this) ?? srcOf.get.call(this) }, set(s) {
    waiting.delete(this)
    if (!String(s).startsWith('blob:') || !held(this) || this.getRootNode() !== document) return srcOf.set.call(this, s)
    waiting.set(this, String(s))
    hold(this)
    // Its picture may still be on the way. If none comes, let the clip load, but not play.
    setTimeout(() => { if (!this.poster && waiting.get(this) === String(s)) { waiting.delete(this); srcOf.set.call(this, s) } }, 1500)
  } })
  M.removeAttribute = function (k) {
    if (String(k).toLowerCase() === 'src') waiting.delete(this)
    return Element.prototype.removeAttribute.call(this, k)
  }
  Object.defineProperty(M, 'autoplay', { ...auto, set(on) { if (!on || !idle(this) || start(this)) auto.set.call(this, on) } })
  if (stream) Object.defineProperty(M, 'srcObject', { ...stream, set(s) {
    if (s && video(this)) {
      allowed.add(this)
      if (stripped.has(this) || this.dataset.gossamer === 'auto') { undo.get(this)?.(); auto.set.call(this, true) }
    }
    stream.set.call(this, s)
  } })
  addEventListener('playing', e => { if (video(e.target)) { allowed.add(e.target); undo.get(e.target)?.() } }, true)
  new MutationObserver(l => {
    for (const m of l) for (const n of m.addedNodes) if (n.nodeType === 1)
      for (const v of video(n) ? [n] : n.getElementsByTagName('video')) if (v.dataset.gossamer === 'auto') { if (idle(v)) hold(v) } else if (v.autoplay && idle(v)) start(v)
  }).observe(document, { childList: true, subtree: true })
  // A tap counts for the clip under the finger, even when the page has laid
  // something over it. Buttons and links on top do what they are for.
  const under = (root, x, y, seen = new Set) => seen.has(root) ? [] : (seen.add(root), root.elementsFromPoint(x, y).flatMap(n => n.shadowRoot ? [...under(n.shadowRoot, x, y, seen), n] : [n]))
  const clipAt = (e, x, y) => {
    const path = e.composedPath()
    if (!e.isTrusted || !video(path[0]) && path.some(n => n.matches?.('a[href],button,input,select,textarea,label,summary,[role=button],[role=link]'))) return
    return under(document, x, y).find(v => video(v) && known.has(v) && !allowed.has(v))
  }
  addEventListener('click', e => {
    const v = clipAt(e, e.clientX, e.clientY)
    if (!v) return
    if (e.target === v) e.preventDefault()
    release(v)
    spend()
    setTimeout(() => { if (v.paused) play.call(v).catch(() => {}) }) // unless the page's own handler did
  }, true)
  for (const k of ['pointerup', 'keydown']) addEventListener(k, e => { if (e.isTrusted) spent = -1e9 }, true)
  // The browser's own video controls keep a finger's click to themselves, so watch for the finger.
  let down
  addEventListener('touchstart', e => { const t = e.touches[0]; down = e.touches.length === 1 && [t.clientX, t.clientY, e.timeStamp] }, { capture: true, passive: true })
  addEventListener('touchend', e => {
    const t = e.changedTouches[0]
    if (!down || e.timeStamp - down[2] > 600 || Math.hypot(t.clientX - down[0], t.clientY - down[1]) > 12) return
    const v = video(e.composedPath()[0]) && clipAt(e, t.clientX, t.clientY)
    if (!v) return
    e.preventDefault()
    e.stopImmediatePropagation()
    release(v)
    spend()
    play.call(v).catch(() => {})
  }, { capture: true, passive: false })
})()
