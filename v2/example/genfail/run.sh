#!/usr/bin/env bash
# Every spec here must stop generation, and the error must match the spec's
# "# want:" line. A spec that generates, or fails for another reason, is a
# hole in the check of the spec.
# Usage: ./run.sh <go-oas3-v2 binary>
set -euo pipefail
bin=$(cd "$(dirname "$1")" && pwd)/$(basename "$1")
cd "$(dirname "$0")"

# A leading underscore keeps the go tool's ./... away from the directory. The
# directory exists, so the checks of the writer run too.
tmp=_tmp
trap 'rm -rf "$tmp"' EXIT

failed=0
for c in *.yaml; do
  want=$(sed -n 's|^# want: ||p' "$c")
  [[ -n $want ]] || { echo "FAIL $c: no # want: line"; failed=1; continue; }
  # A "# flags:" line adds flags of the generator.
  read -ra flags <<<"$(sed -n 's|^# flags: ||p' "$c")"
  rm -rf "$tmp" && mkdir "$tmp"
  if out=$("$bin" -swagger-addr "$c" -package example/genfail -path "$tmp" "${flags[@]}" 2>&1); then
    echo "FAIL $c: generates"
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
