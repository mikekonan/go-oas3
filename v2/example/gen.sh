#!/usr/bin/env bash
# Regenerates every fixture package from its spec.
# Usage: ./gen.sh <go-oas3-v2 binary>
set -euo pipefail

bin=$(cd "$(dirname "$1")" && pwd)/$(basename "$1")
cd "$(dirname "$0")"

# The package name is the directory name, so every fixture lives in its own
# directory and the result does not depend on where this module is checked out.
gen() {
  mkdir -p "$2"
  "$bin" -swagger-addr "$1" -package "example/$2" -path "$2"
}

gen swagger.yaml basic
gen generic_test.yaml generic
gen array_test.yaml arraytest
gen minimal_array.yaml minimal
gen simple_array_test.yaml simplearray
