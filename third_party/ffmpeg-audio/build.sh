#!/bin/bash
# Builds avcodec-62.dll and avutil-60.dll with nothing but FFmpeg's own AAC encoder and decoder (LGPL 2.1 or later).
# Used by whip\engine (Opus -> AAC) and output\engine (AAC -> sound). The results are kept in this folder, so
# this only has to run again for another FFmpeg version. FFmpeg itself is not changed.
# Needs Git Bash and WinLibs GCC (gcc, nasm, mingw32-make, dlltool) in PATH.  bash build.sh <empty work folder>
set -e
here=$(cd "$(dirname "$0")"; pwd)
work=${1:?work folder missing}
mkdir -p "$work"; cd "$work"
[ -z "$(ls -A)" ] || { echo "the work folder is not empty"; exit 1; }
mkdir src b tmp
unzip -q "$here/FFmpeg-n8.0.zip" -d src
cd b
export TMPDIR=../tmp # configure cannot use a Windows path here
src=../src/FFmpeg-n8.0
$src/configure --prefix=../out --target-os=mingw64 --arch=x86_64 --cc=gcc \
  --disable-everything --disable-autodetect --disable-programs --disable-doc --disable-debug --disable-network \
  --disable-avdevice --disable-avformat --disable-avfilter --disable-swscale --disable-swresample \
  --disable-static --enable-shared --enable-w32threads --enable-encoder=aac --enable-decoder=aac \
  --extra-ldflags='-static-libgcc -static'
# mingw32-make does not know /c/... paths; a relative one also keeps the folder of this PC out of the DLLs.
abs=$(cd $src; pwd)
sed -i "s|$abs|$src|g" ffbuild/config.mak
echo "include $src/Makefile" > Makefile
mingw32-make -j8 SHELL=sh
# "make install" is not used: its header list is longer than a Windows command line.
rm -rf "$here/include" "$here/bin" "$here/lib"
mkdir -p "$here/include" "$here/bin" "$here/lib"
for l in avcodec avutil; do
  mkdir "$here/include/lib$l"
  for h in $(sed -n '/^HEADERS/,/^$/p' $src/lib$l/Makefile | tr -d '\\' | sed 's/^HEADERS *=//'); do
    cp $src/lib$l/$h "$here/include/lib$l/"
  done
  strip -o "$here/bin/$(basename lib$l/$l-*.dll)" lib$l/$l-*.dll
  cp lib$l/$l.lib "$here/lib/"
done
cp libavutil/avconfig.h libavutil/ffversion.h "$here/include/libavutil/"
ls -l "$here/bin" "$here/lib"
