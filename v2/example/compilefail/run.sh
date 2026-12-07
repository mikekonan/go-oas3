#!/usr/bin/env bash
# Every case in cases/ must fail to compile, and the compiler error must
# match the case's "// want:" line. A case that compiles, or fails for
# another reason, is a hole in the compile-time check.
set -euo pipefail
cd "$(dirname "$0")"

# A leading underscore keeps the go tool's ./... away from the directory.
tmp=_tmp
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp"

failed=0
for c in cases/*.go.txt; do
  want=$(sed -n 's|^// want: ||p' "$c")
  [[ -n $want ]] || { echo "FAIL $c: no // want: line"; failed=1; continue; }
  cp -f "$c" "$tmp/case.go"
  if out=$(go build -o /dev/null "./$tmp/case.go" 2>&1); then
    echo "FAIL $c: compiles"
    failed=1
  elif ! grep -qE -- "$want" <<<"$out"; then
    echo "FAIL $c: wrong error"
    echo "$out" | sed 's/^/    /'
    failed=1
  else
    echo "ok   $c"
  fi
done

exit $failed
