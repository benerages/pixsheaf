#!/usr/bin/env bash
# Tests scripts/check-api-version.sh with throwaway specifications.
set -Eeuo pipefail
cd "$(dirname "$0")/../.."
script=scripts/check-api-version.sh

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

failures=0
# expect NAME STATUS TEXT VERSION_LINE TAG checks TAG against a specification
# with VERSION_LINE and compares the exit status and the output.
expect() {
  local out status=0
  # The second version is a schema property and must not be read.
  printf 'openapi: 3.1.0\ninfo:\n  title: Test\n%s\ncomponents:\n  version: "9.9"\n' "$4" >"$tmp/openapi.yaml"
  out=$(bash "$script" "$5" "$tmp/openapi.yaml" 2>&1) || status=$?
  if [[ $status == "$2" && $out == *"$3"* ]]; then
    echo "ok: $1"
  else
    printf 'FAILED: %s: want status %s and "%s", got status %s:\n%s\n' "$1" "$2" "$3" "$status" "$out" >&2
    failures=$((failures + 1))
  fi
}

expect "first release of the line" 0 "matches" '  version: "1.2"' v1.2.0
expect "later patch release" 0 "matches" '  version: "1.2"' v1.2.17
expect "new minor release" 1 'set info.version to "1.3"' '  version: "1.2"' v1.3.0
expect "minor version with the same first digit" 1 'set info.version to "1.20"' '  version: "1.2"' v1.20.0
expect "full version number" 1 'set info.version to "1.2"' '  version: 1.2.3' v1.2.3
expect "missing version" 1 "no info.version" '  summary: none' v1.2.3
expect "invalid tag" 1 "not a release tag" '  version: "1.2"' main

exit $((failures > 0))
