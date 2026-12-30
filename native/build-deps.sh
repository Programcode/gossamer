#!/usr/bin/env bash
# Builds the static codec libraries Gossamer links against into native/out.
# Needs: git cmake ninja nasm (x86 only) and a C/C++ compiler.
set -euo pipefail
cd "$(dirname "$0")"
OUT="$PWD/out" SRC="${SRC_DIR:-$PWD/src}"
mkdir -p "$SRC" "$OUT"
export CFLAGS="-O3 -fPIC" CXXFLAGS="-O3 -fPIC"
get() { # name, repository, tag or commit
  [ -e "$SRC/$1/.fetched" ] && return
  rm -rf "${SRC:?}/$1" && git init -q "$SRC/$1" && git -C "$SRC/$1" fetch -q --depth 1 "$2" "$3" && git -C "$SRC/$1" -c advice.detachedHead=false checkout -q FETCH_HEAD && touch "$SRC/$1/.fetched"
}
build() { # name, cmake args...
  local n=$1; shift
  cmake -S "$SRC/$n" -B "$SRC/$n/_b" -G Ninja -DCMAKE_BUILD_TYPE=Release -DCMAKE_INSTALL_PREFIX="$OUT" \
    -DCMAKE_INSTALL_LIBDIR=lib -DCMAKE_PREFIX_PATH="$OUT" -DBUILD_SHARED_LIBS=OFF -DCMAKE_POSITION_INDEPENDENT_CODE=ON "$@" >/dev/null
  ninja -C "$SRC/$n/_b" -j "${JOBS:-2}" install >/dev/null
  echo "built $n"
}
# Independent libraries clone and build side by side; libavif needs the others first.
pids=()
get aom https://aomedia.googlesource.com/aom "${AOM_TAG:-v3.15.3}" & pids+=($!)
get svt https://gitlab.com/AOMediaCodec/SVT-AV1.git v4.3.0 & pids+=($!)
get jpeg https://github.com/libjpeg-turbo/libjpeg-turbo.git 3.2.2 & pids+=($!)
get webp https://github.com/webmproject/libwebp.git v1.6.0 & pids+=($!)
get yuv https://chromium.googlesource.com/libyuv/libyuv 3cd1e08fbb06dba5658f0d69a56eddbaddcbf627 & pids+=($!)
get avif https://github.com/AOMediaCodec/libavif.git v1.4.2 & pids+=($!)
get harfbuzz https://github.com/harfbuzz/harfbuzz.git 15.2.0 & pids+=($!)
get woff2 https://github.com/google/woff2.git 116d85cea28f27754acda0d0469ff8c0cc92e593 & pids+=($!)
get brotli https://github.com/google/brotli.git v1.2.1 & pids+=($!)
for p in "${pids[@]}"; do wait "$p"; done
pids=()
build aom -DENABLE_TESTS=0 -DENABLE_TOOLS=0 -DENABLE_EXAMPLES=0 -DENABLE_DOCS=0 -DCONFIG_AV1_HIGHBITDEPTH=1 & pids+=($!)
build svt -DBUILD_APPS=OFF -DBUILD_TESTING=OFF -DSVT_AV1_LTO=OFF & pids+=($!)
build jpeg -DENABLE_SHARED=OFF -DWITH_TURBOJPEG=ON & pids+=($!)
build webp -DWEBP_BUILD_ANIM_UTILS=OFF -DWEBP_BUILD_CWEBP=OFF -DWEBP_BUILD_DWEBP=OFF -DWEBP_BUILD_GIF2WEBP=OFF -DWEBP_BUILD_IMG2WEBP=OFF -DWEBP_BUILD_VWEBP=OFF -DWEBP_BUILD_WEBPINFO=OFF -DWEBP_BUILD_WEBPMUX=OFF -DWEBP_BUILD_EXTRAS=OFF & pids+=($!)
build yuv -DTEST=OFF & pids+=($!)
build brotli -DBROTLI_DISABLE_TESTS=ON & pids+=($!)
for p in "${pids[@]}"; do wait "$p"; done
build avif -DAVIF_CODEC_AOM=SYSTEM -DAVIF_CODEC_SVT=SYSTEM -DAVIF_LIBYUV=SYSTEM -DAVIF_BUILD_APPS="${APPS:-OFF}" -DAVIF_BUILD_TESTS=OFF -DAVIF_LIBSHARPYUV=SYSTEM -DAVIF_ZLIBPNG=SYSTEM -DAVIF_JPEG=SYSTEM
# HarfBuzz lists its subsetter's sources in one file. Compiled as one, it needs more
# than 2 GB of memory; one by one, a third of that.
rm -rf "${SRC:?}/o" && mkdir -p "$SRC/o" && cd "$SRC/o"
{ sed -n 's/^#include "\(.*\.cc\)"$/harfbuzz\/src \1/p' "$SRC/harfbuzz/src/harfbuzz-subset.cc"
  printf 'woff2/src %s.cc\n' font glyph normalize table_tags transform variable_length woff2_common woff2_dec woff2_enc woff2_out
} | xargs -P "${JOBS:-2}" -L 1 sh -c 'exec c++ -O2 -fPIC -std=c++17 -w -DHB_NO_MMAP -include cstdint -I"$0/include" -I"$1/woff2/include" -c "$1/$2/$3" -o "$(echo "$2/$3" | tr / _).o"' "$OUT" "$SRC"
rm -f "$OUT/lib/libgsmfont.a"
ar rcs "$OUT/lib/libgsmfont.a" *.o
mkdir -p "$OUT/include/harfbuzz" && cp "$SRC"/harfbuzz/src/hb*.h "$OUT/include/harfbuzz/" && cp -r "$SRC/woff2/include/woff2" "$OUT/include/"
rm -f "$OUT"/lib/*.so*
# Their licences ask to travel with the binary.
mkdir -p "$OUT/licenses"
for d in aom svt jpeg webp yuv avif harfbuzz woff2 brotli; do
  for f in "$SRC/$d"/{LICENSE,COPYING,PATENTS}*; do [ -f "$f" ] && cp "$f" "$OUT/licenses/$d-$(basename "$f")"; done
done
true
