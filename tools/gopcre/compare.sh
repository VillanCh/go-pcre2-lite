#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../.."
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
for mode in 1 0; do
  CGO_ENABLED="$mode" PCRE2LITE_TRACE="$tmp/$mode" go test -count=1 -run '^TestBackendTrace$' .
  test -s "$tmp/$mode"
done
diff -u "$tmp/1" "$tmp/0"
wc -l < "$tmp/1"
