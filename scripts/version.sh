#!/usr/bin/env bash
# Compare stable semver values. Only a strictly newer version can be released.
set -euo pipefail
stable='^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$'
if [[ ! $1 =~ $stable || ! $2 =~ $stable ]]; then
  echo 'Expected stable X.Y.Z versions' >&2
  exit 1
fi
if [[ $1 == "$2" ]]; then
  echo false
elif [[ $(printf '%s\n' "$1" "$2" | sort -V | tail -1) == "$1" ]]; then
  echo true
else
  echo 'Version must not decrease' >&2
  exit 1
fi
