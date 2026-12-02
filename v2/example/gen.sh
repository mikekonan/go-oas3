#!/usr/bin/env bash
# Regenerates every fixture package from its spec.
# Usage: ./gen.sh <go-oas3-v2 binary> [go-oas3 v1.0.81 binary]
# The second binary regenerates difftest/v1gen, the v1 side of the diff test.
set -euo pipefail

abs() { echo "$(cd "$(dirname "$1")" && pwd)/$(basename "$1")"; }
bin=$(abs "$1")
v1=${2:+$(abs "$2")}
cd "$(dirname "$0")"

# The package name is the directory name, so every fixture lives in its own
# directory and the result does not depend on where this module is checked out.
gen() {
  mkdir -p "$2"
  "$bin" -swagger-addr "$1" -package "example/$2" -path "$2" "${@:3}"
}

gen swagger.yaml basic
gen generic_test.yaml generic
gen array_test.yaml arraytest
gen minimal_array.yaml minimal
gen simple_array_test.yaml simplearray
gen params.yaml params
gen difftest/difftest.yaml difftest/v2gen -compat
if [[ -n $v1 ]]; then
  mkdir -p difftest/v1gen
  "$v1" -swagger-addr difftest/difftest.yaml -package example/difftest/v1gen -path difftest/v1gen >/dev/null
fi
