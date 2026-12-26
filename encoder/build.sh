#!/bin/bash
# Builds encoder.exe on Linux with mingw-w64 and nasm. Run it in an empty folder that holds
# phonepad-ffmpeg.patch.
set -e
W=$PWD; P=$W/win
get() { [ -d "$2" ] || git clone -q --depth 1 ${3:+-b $3} "https://github.com/$1" "$2"; }
get FFmpeg/nv-codec-headers nvh sdk/12.2
get GPUOpen-LibrariesAndSDKs/AMF amf
get mirror/x264 x264
if [ ! -d ffsrc ]; then get FFmpeg/FFmpeg ffsrc release/8.1; git -C ffsrc apply "$W/phonepad-ffmpeg.patch"; fi
M="-ffile-prefix-map=$W=."
make -C nvh install PREFIX="$P" >/dev/null
mkdir -p "$P/include/AMF" && cp -r amf/amf/public/include/* "$P/include/AMF/"
(cd x264 && ./configure --host=x86_64-w64-mingw32 --cross-prefix=x86_64-w64-mingw32- --enable-static \
  --disable-cli --disable-opencl --extra-cflags="$M" --prefix="$P" && make -j"$(nproc)" && make install)
mkdir -p out && cd out
PKG_CONFIG_LIBDIR=$P/lib/pkgconfig ../ffsrc/configure --disable-everything --disable-autodetect --disable-doc \
  --disable-ffplay --disable-ffprobe --disable-debug --disable-network --enable-gpl --enable-libx264 \
  --enable-encoder=libx264,wrapped_avframe,h264_nvenc,h264_amf --enable-decoder=wrapped_avframe,rawvideo,bmp \
  --enable-parser=h264 --enable-muxer=flv,null --enable-protocol=pipe,file --enable-indev=lavfi,gdigrab \
  --enable-filter=scale,format,testsrc2,null,ddagrab,scale_d3d11,hwdownload,hwmap,hwupload \
  --pkg-config=pkg-config --pkg-config-flags=--static --arch=x86_64 --target-os=mingw32 \
  --cross-prefix=x86_64-w64-mingw32- --enable-w32threads --enable-d3d11va --enable-ffnvcodec --enable-nvenc \
  --enable-amf --extra-cflags="-I../win/include $M" --extra-ldflags="-static -L../win/lib" --extra-libs="-lwinmm"
make -j"$(nproc)" ffmpeg.exe
cp ffmpeg.exe ../encoder.exe
