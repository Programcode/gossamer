#pragma once
#include <stddef.h>
#include <stdint.h>

enum { GSM_UNKNOWN, GSM_JPEG, GSM_PNG, GSM_GIF, GSM_WEBP, GSM_AVIF };
enum { GSM_OK, GSM_ERR_DECODE = -1, GSM_ERR_ENCODE = -2, GSM_ERR_UNSUPPORTED = -3 };

typedef struct {
  uint8_t *px;  // RGBA, straight alpha
  int w, h;     // decoded size (JPEG may be pre-scaled)
  int ow, oh;   // size in the file
  int alpha;    // 1 if any pixel is not opaque
} gsm_image;

typedef struct { uint8_t *data; size_t len; } gsm_buf;

typedef struct {
  int quality, alpha_quality, speed;
  int yuv444;
  int primaries, transfer;        // CICP, 0 = sRGB
  const uint8_t *icc; size_t icc_len;
} gsm_avif_opts;

int gsm_decode(int fmt, const uint8_t *in, size_t n, int want_w, int64_t max_pixels, gsm_image *out);
int gsm_resize(gsm_image *im, int w, int h);
void gsm_orient(gsm_image *im, int orientation);
int gsm_avif(const gsm_image *im, const gsm_avif_opts *o, gsm_buf *out);
int gsm_webp(const gsm_image *im, int quality, int lossless, int method, gsm_buf *out);
int gsm_colors(const gsm_image *im, int limit);
void gsm_free(void *p);

// Animation: decode frame by frame, encode incrementally.
typedef struct gsm_anim gsm_anim;
gsm_anim *gsm_anim_new(int fps_timescale, int quality, int speed);
int gsm_anim_add(gsm_anim *a, const uint8_t *rgba, int w, int h, int out_w, int out_h, int duration_ms, int alpha);
int gsm_anim_finish(gsm_anim *a, gsm_buf *out);
void gsm_anim_free(gsm_anim *a);

typedef struct gsm_webpanim gsm_webpanim;
gsm_webpanim *gsm_webpanim_open(const uint8_t *in, size_t n, int *w, int *h, int *frames);
int gsm_webpanim_next(gsm_webpanim *d, uint8_t **rgba, int *timestamp_ms);
void gsm_webpanim_close(gsm_webpanim *d);

int gsm_font(const uint8_t *in, size_t n, int latin_only, gsm_buf *out);

// Brotli
typedef struct gsm_br gsm_br;
gsm_br *gsm_br_new(int quality, int lgwin, int text, size_t size_hint);
// op: 0 process, 1 flush, 2 finish. Returns 0 on success; out is valid until the next call.
int gsm_br_write(gsm_br *b, const uint8_t *in, size_t n, int op, const uint8_t **out, size_t *out_len);
void gsm_br_free(gsm_br *b);
