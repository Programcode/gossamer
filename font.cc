// Web fonts carry bytes a phone never uses: hinting for low-resolution Windows
// screens and alphabets the page isn't written in. HarfBuzz removes both.
#include <harfbuzz/hb-subset.h>
#include <woff2/decode.h>
#include <woff2/encode.h>
#include <string>
extern "C" {
#include "codec.h"
}
#include <cstdlib>
#include <cstring>

static void keep_range(hb_set_t *s, unsigned a, unsigned b) { hb_set_add_range(s, a, b); }

extern "C" int gsm_font(const uint8_t *in, size_t n, int latin_only, gsm_buf *out) {
  std::string sfnt;
  if (n > 4 && !memcmp(in, "wOF2", 4)) {
    size_t size = woff2::ComputeWOFF2FinalSize(in, n);
    if (size == 0 || size > (32u << 20)) return GSM_ERR_UNSUPPORTED;
    sfnt.resize(size);
    woff2::WOFF2StringOut o(&sfnt);
    o.SetMaxSize(32u << 20);
    if (!woff2::ConvertWOFF2ToTTF(in, n, &o)) return GSM_ERR_DECODE;
    sfnt.resize(o.Size());
  } else {
    sfnt.assign((const char *)in, n);
  }
  if (sfnt.size() < 12 || !memcmp(sfnt.data(), "ttcf", 4)) return GSM_ERR_UNSUPPORTED;
  hb_blob_t *blob = hb_blob_create(sfnt.data(), sfnt.size(), HB_MEMORY_MODE_READONLY, nullptr, nullptr);
  hb_face_t *face = hb_face_create(blob, 0);
  hb_subset_input_t *input = hb_subset_input_create_or_fail();
  hb_face_t *sub = nullptr;
  int rc = GSM_ERR_ENCODE;
  if (input && hb_face_get_glyph_count(face) > 0) {
    hb_subset_input_keep_everything(input);
    unsigned flags = HB_SUBSET_FLAGS_NO_HINTING | HB_SUBSET_FLAGS_NOTDEF_OUTLINE | HB_SUBSET_FLAGS_PASSTHROUGH_UNRECOGNIZED;
    hb_set_t *uni = hb_set_create();
    if (latin_only) {
      hb_set_t *want = hb_set_create();
      hb_face_collect_unicodes(face, uni);
      keep_range(want, 0, 0x36f);        // Latin, IPA, combining marks
      keep_range(want, 0x1d00, 0x1eff);  // phonetics, Vietnamese
      keep_range(want, 0x2000, 0x2e7f);  // punctuation, currency, arrows, symbols
      keep_range(want, 0xa700, 0xa7ff);
      keep_range(want, 0xe000, 0xf8ff);  // icon fonts
      keep_range(want, 0xfb00, 0xfb06);
      keep_range(want, 0xfe00, 0xfe2f);
      keep_range(want, 0xfff0, 0x10ffff);
      hb_set_t *all = hb_set_copy(uni);
      hb_set_intersect(uni, want);
      // Only worth it, and only safe, when real Latin remains.
      if (hb_set_has(uni, 'a') && hb_set_get_population(uni) < hb_set_get_population(all)) {
        hb_set_t *u = hb_subset_input_unicode_set(input);
        hb_set_clear(u);
        hb_set_union(u, uni);
        hb_set_t *g = hb_subset_input_glyph_set(input);
        hb_set_clear(g);
      }
      hb_set_destroy(all);
      hb_set_destroy(want);
    }
    hb_set_destroy(uni);
    hb_set_t *drop = hb_subset_input_set(input, HB_SUBSET_SETS_DROP_TABLE_TAG);
    for (const char *t : {"DSIG", "FFTM", "LTSH", "VDMX", "hdmx", "gasp", "TTFA", "webf", "meta", "PCLT", "JSTF", "prop", "Zapf"})
      hb_set_add(drop, hb_tag_from_string(t, 4));
    hb_subset_input_set_flags(input, flags);
    sub = hb_subset_or_fail(face, input);
  }
  if (sub) {
    hb_blob_t *b = hb_face_reference_blob(sub);
    unsigned len = 0;
    const char *d = hb_blob_get_data(b, &len);
    if (len) {
      size_t cap = woff2::MaxWOFF2CompressedSize((const uint8_t *)d, len);
      out->data = (uint8_t *)malloc(cap);
      out->len = cap;
      woff2::WOFF2Params p;
      p.brotli_quality = 11;
      if (out->data && woff2::ConvertTTFToWOFF2((const uint8_t *)d, len, out->data, &out->len, p)) rc = GSM_OK;
      else { free(out->data); out->data = nullptr; }
    }
    hb_blob_destroy(b);
    hb_face_destroy(sub);
  }
  hb_subset_input_destroy(input);
  hb_face_destroy(face);
  hb_blob_destroy(blob);
  return rc;
}
