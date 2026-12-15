#!/usr/bin/env bash
# Regenerate the portable backend from the exact interpreter used by cgo.
set -euo pipefail
root="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$root/internal/pcre2lite"
zig="${ZIG:-zig}"
test "$("$zig" version)" = 0.14.1 || { echo "requires Zig 0.14.1" >&2; exit 1; }
export LC_ALL=C
"$zig" cc -target wasm32-wasi -mexec-model=reactor -std=c99 -O3 -fno-ident \
  -Wl,--strip-all -Wl,-z,stack-size=1048576 -I. -DPCRE2_CODE_UNIT_WIDTH=8 \
  -DHAVE_CONFIG_H -DPCRE2_STATIC pcre2_*.c ../../tools/wasm/guest.c \
  -o "${1:-pcre2.wasm}"
chmod 644 "${1:-pcre2.wasm}"
