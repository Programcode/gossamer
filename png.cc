// PNG and GIF decoding through Wuffs, which is memory-safe by construction.
// That matters here: every byte comes from an arbitrary website.
#define WUFFS_IMPLEMENTATION
#define WUFFS_CONFIG__STATIC_FUNCTIONS
#define WUFFS_CONFIG__MODULES
#define WUFFS_CONFIG__MODULE__ADLER32
#define WUFFS_CONFIG__MODULE__AUX__BASE
#define WUFFS_CONFIG__MODULE__AUX__IMAGE
#define WUFFS_CONFIG__MODULE__BASE
#define WUFFS_CONFIG__MODULE__CRC32
#define WUFFS_CONFIG__MODULE__DEFLATE
#define WUFFS_CONFIG__MODULE__GIF
#define WUFFS_CONFIG__MODULE__PNG
#define WUFFS_CONFIG__MODULE__ZLIB
#define WUFFS_CONFIG__ENABLE_DROP_IN_REPLACEMENT__STB_FALSE
#include "native/wuffs-v0.4.c"
#include <string.h>
extern "C" {
#include "codec.h"
}

namespace {
class Callbacks : public wuffs_aux::DecodeImageCallbacks {
 public:
  explicit Callbacks(int64_t max) : max_(max) {}
  wuffs_base__pixel_format SelectPixfmt(const wuffs_base__image_config &) override {
    return wuffs_base__make_pixel_format(WUFFS_BASE__PIXEL_FORMAT__RGBA_NONPREMUL);
  }
  AllocPixbufResult AllocPixbuf(const wuffs_base__image_config &c, bool uninit_ok) override {
    if ((int64_t)c.pixcfg.width() * c.pixcfg.height() > max_) return AllocPixbufResult("too large");
    return DecodeImageCallbacks::AllocPixbuf(c, uninit_ok);
  }

 private:
  int64_t max_;
};
}  // namespace

extern "C" int gsm_wuffs_decode(const uint8_t *in, size_t n, int64_t max_pixels, gsm_image *out) {
  Callbacks cb(max_pixels);
  wuffs_aux::sync_io::MemoryInput input(in, n);
  wuffs_aux::DecodeImageResult r = wuffs_aux::DecodeImage(cb, input);
  if (!r.error_message.empty() || !r.pixbuf.pixcfg.is_valid()) return GSM_ERR_DECODE;
  wuffs_base__table_u8 t = r.pixbuf.plane(0);
  int w = r.pixbuf.pixcfg.width(), h = r.pixbuf.pixcfg.height();
  out->px = (uint8_t *)malloc((size_t)w * h * 4);
  if (!out->px) return GSM_ERR_DECODE;
  for (int y = 0; y < h; y++) memcpy(out->px + (size_t)y * w * 4, t.ptr + y * t.stride, (size_t)w * 4);
  out->w = out->ow = w;
  out->h = out->oh = h;
  return GSM_OK;
}
