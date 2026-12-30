#include "codec.h"
#include <math.h>
#include <stdlib.h>
#include <string.h>
#include <avif/avif.h>
#include <brotli/encode.h>
#include <turbojpeg.h>
#include <webp/decode.h>
#include <webp/demux.h>
#include <webp/encode.h>
#include <libyuv.h>

int gsm_wuffs_decode(const uint8_t *in, size_t n, int64_t max_pixels, gsm_image *out);

void gsm_free(void *p) { free(p); }

#ifdef __GLIBC__
#include <malloc.h>
// Images come and go as multi-megabyte buffers on many threads. Without this
// glibc keeps a heap per thread and never gives most of it back.
__attribute__((constructor)) static void tune_malloc(void) {
  mallopt(M_ARENA_MAX, 2);
  mallopt(M_MMAP_THRESHOLD, 256 << 10);
  mallopt(M_TRIM_THRESHOLD, 1 << 20);
}
#endif

static int scan_alpha(const uint8_t *px, size_t n) {
  // Blocks keep this vectorizable while still exiting early.
  for (size_t i = 0; i < n;) {
    size_t end = i + 4096 < n ? i + 4096 : n;
    uint8_t a = 255;
    for (; i < end; i++) a &= px[i * 4 + 3];
    if (a != 255) return 1;
  }
  return 0;
}

static int decode_jpeg(const uint8_t *in, size_t n, int want_w, int64_t max_pixels, gsm_image *out) {
  tjhandle h = tj3Init(TJINIT_DECOMPRESS);
  if (!h) return GSM_ERR_DECODE;
  int rc = GSM_ERR_DECODE;
  // Real pictures have about ten passes; thousands of tiny ones are an attack.
  if (tj3Set(h, TJPARAM_SCANLIMIT, 100) || tj3DecompressHeader(h, in, n)) goto done;
  int w = tj3Get(h, TJPARAM_JPEGWIDTH), hh = tj3Get(h, TJPARAM_JPEGHEIGHT);
  int cs = tj3Get(h, TJPARAM_COLORSPACE);
  if (cs == TJCS_CMYK || cs == TJCS_YCCK || tj3Get(h, TJPARAM_PRECISION) != 8) { rc = GSM_ERR_UNSUPPORTED; goto done; }
  if ((int64_t)w * hh > max_pixels) { rc = GSM_ERR_UNSUPPORTED; goto done; }
  // Let the IDCT do the bulk of a large downscale; the resampler finishes it.
  tjscalingfactor sf = {1, 1};
  if (want_w > 0)
    for (int d = 8; d > 1; d /= 2)
      if ((w + d - 1) / d >= want_w * 5 / 4) { sf.denom = d; break; }
  if (tj3SetScalingFactor(h, sf)) goto done;
  out->ow = w; out->oh = hh;
  out->w = TJSCALED(w, sf); out->h = TJSCALED(hh, sf);
  out->px = malloc((size_t)out->w * out->h * 4);
  if (!out->px) goto done;
  if (tj3Decompress8(h, in, n, out->px, 0, TJPF_RGBA) && tj3GetErrorCode(h) == TJERR_FATAL) { free(out->px); out->px = NULL; goto done; }
  out->alpha = 0;
  rc = GSM_OK;
done:
  tj3Destroy(h);
  return rc;
}

static int decode_webp(const uint8_t *in, size_t n, int64_t max_pixels, gsm_image *out) {
  WebPBitstreamFeatures f;
  if (WebPGetFeatures(in, n, &f) != VP8_STATUS_OK) return GSM_ERR_DECODE;
  if (f.has_animation || (int64_t)f.width * f.height > max_pixels) return GSM_ERR_UNSUPPORTED;
  size_t size = (size_t)f.width * f.height * 4;
  if (!(out->px = malloc(size))) return GSM_ERR_DECODE;
  if (!WebPDecodeRGBAInto(in, n, out->px, size, f.width * 4)) { free(out->px); out->px = NULL; return GSM_ERR_DECODE; }
  out->w = out->ow = f.width; out->h = out->oh = f.height;
  out->alpha = f.has_alpha && scan_alpha(out->px, (size_t)f.width * f.height);
  return GSM_OK;
}

static int decode_avif(const uint8_t *in, size_t n, int64_t max_pixels, gsm_image *out) {
  int rc = GSM_ERR_DECODE;
  avifDecoder *d = avifDecoderCreate();
  d->maxThreads = 2;
  d->strictFlags = AVIF_STRICT_DISABLED;
  if (avifDecoderSetIOMemory(d, in, n) || avifDecoderParse(d)) goto done;
  // HDR, animation and rotated files are left exactly as they are.
  if (d->imageCount > 1 || d->image->depth > 10 || d->image->transferCharacteristics == AVIF_TRANSFER_CHARACTERISTICS_PQ ||
      d->image->transferCharacteristics == AVIF_TRANSFER_CHARACTERISTICS_HLG || d->image->transformFlags ||
      (int64_t)d->image->width * d->image->height > max_pixels) { rc = GSM_ERR_UNSUPPORTED; goto done; }
  if (avifDecoderNextImage(d)) goto done;
  avifRGBImage rgb;
  avifRGBImageSetDefaults(&rgb, d->image);
  rgb.depth = 8; rgb.format = AVIF_RGB_FORMAT_RGBA;
  rgb.rowBytes = rgb.width * 4;
  if (!(rgb.pixels = malloc((size_t)rgb.rowBytes * rgb.height))) goto done;
  if (avifImageYUVToRGB(d->image, &rgb)) { free(rgb.pixels); goto done; }
  out->px = rgb.pixels;
  out->w = out->ow = rgb.width; out->h = out->oh = rgb.height;
  out->alpha = d->alphaPresent && scan_alpha(out->px, (size_t)rgb.width * rgb.height);
  rc = GSM_OK;
done:
  avifDecoderDestroy(d);
  return rc;
}

int gsm_decode(int fmt, const uint8_t *in, size_t n, int want_w, int64_t max_pixels, gsm_image *out) {
  memset(out, 0, sizeof *out);
  switch (fmt) {
    case GSM_JPEG: return decode_jpeg(in, n, want_w, max_pixels, out);
    case GSM_WEBP: return decode_webp(in, n, max_pixels, out);
    case GSM_AVIF: return decode_avif(in, n, max_pixels, out);
    case GSM_PNG: case GSM_GIF: {
      int rc = gsm_wuffs_decode(in, n, max_pixels, out);
      if (rc == GSM_OK) out->alpha = scan_alpha(out->px, (size_t)out->w * out->h);
      return rc;
    }
  }
  return GSM_ERR_UNSUPPORTED;
}

// One output sample is a weighted sum of a run of input samples.
typedef struct { int first, n; const float *w; } span;

static span *make_spans(int in, int out, float **weights) {
  double scale = (double)in / out, support = 3.0 * (scale > 1 ? scale : 1), f = scale > 1 ? scale : 1;
  int max = (int)ceil(support) * 2 + 2;
  span *s = malloc(out * sizeof *s);
  float *w = *weights = malloc((size_t)out * max * sizeof *w);
  if (!s || !w) { free(s); return NULL; }
  for (int i = 0; i < out; i++, w += max) {
    double c = (i + 0.5) * scale - 0.5, sum = 0;
    int lo = (int)ceil(c - support), hi = (int)floor(c + support);
    if (lo < 0) lo = 0;
    if (hi > in - 1) hi = in - 1;
    if (hi - lo + 1 > max) hi = lo + max - 1;
    for (int j = lo; j <= hi; j++) {
      double x = (j - c) / f, px = x * M_PI;
      double v = fabs(x) < 1e-8 ? 1 : fabs(x) >= 3 ? 0 : 3 * sin(px) * sin(px / 3) / (px * px);
      w[j - lo] = v; sum += v;
    }
    for (int j = lo; j <= hi; j++) w[j - lo] /= sum;
    s[i] = (span){lo, hi - lo + 1, w};
  }
  return s;
}

// Lanczos-3. Rows are resized as they are needed and kept in a ring.
static int lanczos(const uint8_t *src, int sw, int sh, uint8_t *dst, int w, int h) {
  float *wx = NULL, *wy = NULL, *ring = NULL, *acc = NULL;
  span *sx = make_spans(sw, w, &wx), *sy = make_spans(sh, h, &wy);
  int rows = 0, done = 0, rc = -1;
  if (!sx || !sy) goto out;
  for (int y = 0; y < h; y++) if (sy[y].n > rows) rows = sy[y].n;
  ring = malloc((size_t)rows * w * 4 * sizeof *ring);
  acc = malloc((size_t)w * 4 * sizeof *acc);
  if (!ring || !acc) goto out;
  for (int y = 0; y < h; y++) {
    int last = sy[y].first + sy[y].n;
    if (done < sy[y].first) done = sy[y].first;
    for (; done < last; done++) {
      const uint8_t *in = src + (size_t)done * sw * 4;
      float *o = ring + (size_t)(done % rows) * w * 4;
      for (int x = 0; x < w; x++, o += 4) {
        const uint8_t *p = in + (size_t)sx[x].first * 4;
        const float *k = sx[x].w;
        float v[4] = {0, 0, 0, 0};
        for (int j = 0; j < sx[x].n; j++, p += 4)
          for (int c = 0; c < 4; c++) v[c] += p[c] * k[j];
        memcpy(o, v, sizeof v);
      }
    }
    memset(acc, 0, (size_t)w * 4 * sizeof *acc);
    for (int j = 0; j < sy[y].n; j++) {
      const float *r = ring + (size_t)((sy[y].first + j) % rows) * w * 4, k = sy[y].w[j];
      for (int x = 0; x < w * 4; x++) acc[x] += r[x] * k;
    }
    uint8_t *o = dst + (size_t)y * w * 4;
    for (int x = 0; x < w * 4; x++) {
      float v = acc[x] + 0.5f;
      o[x] = v < 0 ? 0 : v > 255 ? 255 : (uint8_t)v;
    }
  }
  rc = 0;
out:
  free(wx); free(wy); free(sx); free(sy); free(ring); free(acc);
  return rc;
}

static int resize_into(const uint8_t *src, int sw, int sh, uint8_t *dst, int w, int h, int alpha) {
  // The browser would scale in the same gamma-encoded space. libyuv doesn't
  // care about channel order, so RGBA goes through its ARGB entry points.
  uint8_t *tmp = NULL;
  int rc = -1;
  if (alpha) { // transparent pixels must not bleed their hidden colour into the edges
    if (!(tmp = malloc((size_t)sw * sh * 4)) || ARGBAttenuate(src, sw * 4, tmp, sw * 4, sw, sh)) goto out;
    src = tmp;
  }
  int by = sw / w < sh / h ? sw / w : sh / h;
  if (by >= 4) { // average most of it away first, then finish with the good filter
    int mw = sw * 2 / by, mh = sh * 2 / by;
    uint8_t *mid = malloc((size_t)mw * mh * 4);
    if (!mid || ARGBScale(src, sw * 4, sw, sh, mid, mw * 4, mw, mh, kFilterBox)) { free(mid); goto out; }
    free(tmp);
    src = tmp = mid; sw = mw; sh = mh;
  }
  rc = lanczos(src, sw, sh, dst, w, h);
  if (!rc && alpha) {
    // Ringing can push a colour above its alpha.
    for (size_t i = 0, n = (size_t)w * h; i < n; i++)
      for (int c = 0; c < 3; c++) if (dst[i * 4 + c] > dst[i * 4 + 3]) dst[i * 4 + c] = dst[i * 4 + 3];
    ARGBUnattenuate(dst, w * 4, dst, w * 4, w, h);
  }
out:
  free(tmp);
  return rc;
}

int gsm_resize(gsm_image *im, int w, int h) {
  if (w == im->w && h == im->h) return GSM_OK;
  uint8_t *dst = malloc((size_t)w * h * 4);
  if (!dst || resize_into(im->px, im->w, im->h, dst, w, h, im->alpha)) { free(dst); return GSM_ERR_DECODE; }
  free(im->px);
  im->px = dst; im->w = w; im->h = h;
  return GSM_OK;
}

void gsm_orient(gsm_image *im, int o) {
  if (o < 2 || o > 8) return;
  int w = im->w, h = im->h, nw = o >= 5 ? h : w, nh = o >= 5 ? w : h;
  const uint32_t *s = (const uint32_t *)im->px;
  uint32_t *d = malloc((size_t)w * h * 4);
  if (!d) return;
  for (int y = 0; y < nh; y++)
    for (int x = 0; x < nw; x++) {
      int sx, sy;
      switch (o) {
        case 2: sx = w - 1 - x; sy = y; break;
        case 3: sx = w - 1 - x; sy = h - 1 - y; break;
        case 4: sx = x; sy = h - 1 - y; break;
        case 5: sx = y; sy = x; break;
        case 6: sx = y; sy = h - 1 - x; break;
        case 7: sx = w - 1 - y; sy = h - 1 - x; break;
        default: sx = w - 1 - y; sy = x; break;
      }
      d[(size_t)y * nw + x] = s[(size_t)sy * w + sx];
    }
  free(im->px);
  im->px = (uint8_t *)d; im->w = nw; im->h = nh;
  if (o >= 5) { int t = im->ow; im->ow = im->oh; im->oh = t; }
}

int gsm_colors(const gsm_image *im, int limit) {
  uint32_t set[4096];
  uint8_t used[4096] = {0};
  if (limit > 2048) limit = 2048;
  int n = 0;
  const uint32_t *p = (const uint32_t *)im->px;
  uint32_t last = ~p[0];
  for (size_t i = 0, c = (size_t)im->w * im->h; i < c; i++) {
    if (p[i] == last) continue;
    last = p[i];
    uint32_t k = (last * 2654435761u) >> 20;
    while (used[k] && set[k] != last) k = (k + 1) & 4095;
    if (!used[k]) { used[k] = 1; set[k] = last; if (++n > limit) return n; }
  }
  return n;
}

static avifResult fill(avifImage *img, const uint8_t *px, int alpha) {
  avifRGBImage rgb;
  avifRGBImageSetDefaults(&rgb, img);
  rgb.format = AVIF_RGB_FORMAT_RGBA; rgb.depth = 8;
  rgb.ignoreAlpha = !alpha;
  rgb.chromaDownsampling = AVIF_CHROMA_DOWNSAMPLING_AVERAGE;
  rgb.pixels = (uint8_t *)px; rgb.rowBytes = img->width * 4;
  return avifImageRGBToYUV(img, &rgb);
}

int gsm_avif(const gsm_image *im, const gsm_avif_opts *o, gsm_buf *out) {
  int rc = GSM_ERR_ENCODE;
  avifImage *img = avifImageCreate(im->w, im->h, 8, o->yuv444 ? AVIF_PIXEL_FORMAT_YUV444 : AVIF_PIXEL_FORMAT_YUV420);
  if (!img) return rc;
  avifRWData data = AVIF_DATA_EMPTY;
  avifEncoder *e = NULL;
  img->colorPrimaries = o->primaries ? o->primaries : AVIF_COLOR_PRIMARIES_BT709;
  img->transferCharacteristics = o->transfer ? o->transfer : AVIF_TRANSFER_CHARACTERISTICS_SRGB;
  img->matrixCoefficients = AVIF_MATRIX_COEFFICIENTS_BT601;
  img->yuvRange = AVIF_RANGE_FULL;
  if (o->icc_len && avifImageSetProfileICC(img, o->icc, o->icc_len)) goto done;
  if (fill(img, im->px, im->alpha)) goto done;
  if (!(e = avifEncoderCreate())) goto done;
  // SVT is 2-3x faster for the same quality, but only does plain 4:2:0 photos.
  int svt = !im->alpha && !o->yuv444 && im->w >= 64 && im->h >= 64;
  e->codecChoice = svt ? AVIF_CODEC_CHOICE_SVT : AVIF_CODEC_CHOICE_AOM; 
  e->quality = svt ? o->quality : o->quality * 95 / 100 + 5;  // same look on both scales
  e->qualityAlpha = o->alpha_quality;
  e->speed = svt ? o->speed : o->speed + 2;
  e->maxThreads = 1;
  if (avifEncoderSetCodecSpecificOption(e, svt ? "tune" : "color:tune", svt ? "3" : "iq")) goto done;
  if (avifEncoderWrite(e, img, &data)) goto done;
  if (!(out->data = malloc(data.size))) goto done;
  memcpy(out->data, data.data, data.size);
  out->len = data.size;
  rc = GSM_OK;
done:
  avifRWDataFree(&data);
  if (e) avifEncoderDestroy(e);
  avifImageDestroy(img);
  return rc;
}

int gsm_webp(const gsm_image *im, int quality, int lossless, int method, gsm_buf *out) {
  WebPConfig c;
  WebPPicture p;
  if (!WebPConfigInit(&c) || !WebPPictureInit(&p)) return GSM_ERR_ENCODE;
  if (lossless) { WebPConfigLosslessPreset(&c, method); }
  else { c.quality = quality; c.method = method; c.alpha_quality = quality; c.use_sharp_yuv = 0; }
  WebPMemoryWriter w;
  WebPMemoryWriterInit(&w);
  p.use_argb = lossless; p.width = im->w; p.height = im->h;
  p.writer = WebPMemoryWrite; p.custom_ptr = &w;
  int ok = (im->alpha ? WebPPictureImportRGBA(&p, im->px, im->w * 4) : WebPPictureImportRGBX(&p, im->px, im->w * 4)) && WebPEncode(&c, &p);
  WebPPictureFree(&p);
  if (!ok) { WebPMemoryWriterClear(&w); return GSM_ERR_ENCODE; }
  if ((out->data = malloc(w.size))) memcpy(out->data, w.mem, w.size);
  out->len = w.size;
  WebPMemoryWriterClear(&w);
  return out->data ? GSM_OK : GSM_ERR_ENCODE;
}

struct gsm_anim { avifEncoder *e; };

gsm_anim *gsm_anim_new(int timescale, int quality, int speed) {
  gsm_anim *a = calloc(1, sizeof *a);
  if (!a || !(a->e = avifEncoderCreate())) { free(a); return NULL; }
  a->e->codecChoice = AVIF_CODEC_CHOICE_AOM;
  a->e->timescale = timescale;
  a->e->quality = quality; a->e->qualityAlpha = quality;
  a->e->speed = speed; a->e->maxThreads = 2;
  a->e->keyframeInterval = 0;
  return a;
}

int gsm_anim_add(gsm_anim *a, const uint8_t *rgba, int w, int h, int ow, int oh, int dur, int alpha) {
  uint8_t *tmp = NULL;
  if (ow != w || oh != h) {  // frames pass quickly, plain averaging will do
    if (!(tmp = malloc((size_t)ow * oh * 4)) || ARGBScale(rgba, w * 4, w, h, tmp, ow * 4, ow, oh, kFilterBox)) { free(tmp); return GSM_ERR_ENCODE; }
    rgba = tmp;
  }
  avifImage *img = avifImageCreate(ow, oh, 8, AVIF_PIXEL_FORMAT_YUV420);
  img->colorPrimaries = AVIF_COLOR_PRIMARIES_BT709;
  img->transferCharacteristics = AVIF_TRANSFER_CHARACTERISTICS_SRGB;
  img->matrixCoefficients = AVIF_MATRIX_COEFFICIENTS_BT601;
  avifResult r = fill(img, rgba, alpha);
  if (!r) r = avifEncoderAddImage(a->e, img, dur > 0 ? dur : 1, AVIF_ADD_IMAGE_FLAG_NONE);
  avifImageDestroy(img);
  free(tmp);
  return r ? GSM_ERR_ENCODE : GSM_OK;
}

int gsm_anim_finish(gsm_anim *a, gsm_buf *out) {
  avifRWData d = AVIF_DATA_EMPTY;
  int rc = GSM_ERR_ENCODE;
  if (!avifEncoderFinish(a->e, &d) && (out->data = malloc(d.size))) {
    memcpy(out->data, d.data, d.size);
    out->len = d.size;
    rc = GSM_OK;
  }
  avifRWDataFree(&d);
  return rc;
}

void gsm_anim_free(gsm_anim *a) { avifEncoderDestroy(a->e); free(a); }

struct gsm_webpanim { WebPAnimDecoder *d; };

gsm_webpanim *gsm_webpanim_open(const uint8_t *in, size_t n, int *w, int *h, int *frames) {
  WebPAnimDecoderOptions o;
  WebPAnimDecoderOptionsInit(&o);
  o.color_mode = MODE_RGBA;
  WebPData data = {in, n};
  gsm_webpanim *a = calloc(1, sizeof *a);
  WebPAnimInfo info;
  if (!a || !(a->d = WebPAnimDecoderNew(&data, &o)) || !WebPAnimDecoderGetInfo(a->d, &info)) {
    if (a && a->d) WebPAnimDecoderDelete(a->d);
    free(a);
    return NULL;
  }
  *w = info.canvas_width; *h = info.canvas_height; *frames = info.frame_count;
  return a;
}

int gsm_webpanim_next(gsm_webpanim *a, uint8_t **rgba, int *ts) { return WebPAnimDecoderGetNext(a->d, rgba, ts); }
void gsm_webpanim_close(gsm_webpanim *a) { WebPAnimDecoderDelete(a->d); free(a); }

struct gsm_br { BrotliEncoderState *s; uint8_t *buf; size_t cap; };

gsm_br *gsm_br_new(int quality, int lgwin, int text, size_t hint) {
  gsm_br *b = calloc(1, sizeof *b);
  if (!b || !(b->s = BrotliEncoderCreateInstance(NULL, NULL, NULL))) { free(b); return NULL; }
  BrotliEncoderSetParameter(b->s, BROTLI_PARAM_QUALITY, quality);
  BrotliEncoderSetParameter(b->s, BROTLI_PARAM_LGWIN, lgwin);
  if (text) BrotliEncoderSetParameter(b->s, BROTLI_PARAM_MODE, BROTLI_MODE_TEXT);
  if (hint) BrotliEncoderSetParameter(b->s, BROTLI_PARAM_SIZE_HINT, hint > (1u << 30) ? 1u << 30 : (uint32_t)hint);
  return b;
}

int gsm_br_write(gsm_br *b, const uint8_t *in, size_t n, int op, const uint8_t **out, size_t *out_len) {
  static const BrotliEncoderOperation ops[] = {BROTLI_OPERATION_PROCESS, BROTLI_OPERATION_FLUSH, BROTLI_OPERATION_FINISH};
  size_t used = 0;
  for (;;) {
    size_t zero = 0;
    if (!BrotliEncoderCompressStream(b->s, ops[op], &n, &in, &zero, NULL, NULL)) return -1;
    while (BrotliEncoderHasMoreOutput(b->s)) {
      size_t sz = 0;
      const uint8_t *p = BrotliEncoderTakeOutput(b->s, &sz);
      if (used + sz > b->cap) {
        size_t cap = (used + sz) * 2;
        uint8_t *nb = realloc(b->buf, cap);
        if (!nb) return -1;
        b->buf = nb; b->cap = cap;
      }
      memcpy(b->buf + used, p, sz);
      used += sz;
    }
    if (n == 0 && (op != 2 || BrotliEncoderIsFinished(b->s))) break;
  }
  *out = b->buf; *out_len = used;
  return 0;
}

void gsm_br_free(gsm_br *b) { BrotliEncoderDestroyInstance(b->s); free(b->buf); free(b); }
