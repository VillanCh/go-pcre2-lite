#!/usr/bin/env bash
# Usage: GOBIN=/path/to/bin go install modernc.org/ccgo/v4@v4.32.5
#        PATH="/path/to/bin:$PATH" tools/gopcre/generate.sh
set -euo pipefail
export LC_ALL=C
here="$(cd "$(dirname "$0")" && pwd)"
src="$here/../../internal/pcre2lite"
out="${1:-$src/engine_generated.go}"
if [[ "$out" != /* ]]; then out="$PWD/$out"; fi
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
cp "$src"/*.[ch] .
mkdir inc
for i in assert ctype inttypes limits stdarg stddef stdint stdio stdlib string; do
  cp "$here/types.h" "inc/$i.h"
done
sources=()
for i in pcre2_*.c wrapper.c; do
  case "$i" in
    pcre2_maketables.c|pcre2_config.c|pcre2_substring.c) continue ;;
  esac
  sources+=("$i")
done
# Fix one source layout across Go targets. All references are subsequently
# lowered to slice coordinates. External symbols are provided by storage.go.
CC="$here/predefines.sh" ccgo --goos=linux --goarch=amd64 -ffreestanding \
  -nostdlib -fno-builtin -Iinc -I. -DPCRE2_CODE_UNIT_WIDTH=8 -DHAVE_CONFIG_H \
  -DPCRE2_STATIC --package-name=pcre2lite -ignore-link-errors -o core.go "${sources[@]}"
python3 "$here/lower.py" core.go > port.go
gofmt -w port.go
go run "$here/clean.go" -- port.go
# Normalize mixed indentation inherited from three upstream block comments.
sed -E 's/^([[:blank:]]* )	/\1/' port.go > "$out"
