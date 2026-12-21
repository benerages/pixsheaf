#!/usr/bin/env bash
# Checks that info.version in the API specification is the X.Y of a release
# tag vX.Y.Z. The specification leaves out the patch number because patch
# releases do not change the API and are tagged without a commit
# (scripts/patch-release.sh).
#   scripts/check-api-version.sh v1.2.3 [api/openapi.yaml]
set -Eeuo pipefail
tag=${1:?usage: $0 <tag> [specification]}
spec=${2:-$(dirname "$0")/../api/openapi.yaml}

if [[ ! $tag =~ ^v([0-9]+\.[0-9]+)\.[0-9]+$ ]]; then
  echo "check-api-version: $tag is not a release tag (vX.Y.Z)" >&2
  exit 1
fi
want=${BASH_REMATCH[1]}

# The version key directly under info, without quotes.
got=$(awk '/^[^ #]/ { info = /^info:/ } info && /^  version:/ { gsub(/["\047]/, "", $2); print $2 }' "$spec")
if [[ -z $got ]]; then
  echo "check-api-version: no info.version in $spec" >&2
  exit 1
fi
if [[ $got != "$want" ]]; then
  echo "check-api-version: $spec has version $got, but the release is $tag: set info.version to \"$want\" and run scripts/generate-api.sh" >&2
  exit 1
fi
echo "API version $got matches $tag"
