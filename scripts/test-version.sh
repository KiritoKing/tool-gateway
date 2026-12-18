#!/usr/bin/env bash
set -euo pipefail
check() {
  local output
  output=$(bash scripts/version.sh "$1" "$2")
  [[ "$output" == "$3" ]]
}
check 0.2.0 0.2.0 false
check 0.2.1 0.2.0 true
check 1.10.0 1.9.9 true
for invalid in 0.1.9 v0.2.1 0.2.01 0.2.1-rc1 0.2.1.1 ''; do
  if bash scripts/version.sh "$invalid" 0.2.0 >/dev/null 2>&1; then
    echo "Unexpected version accepted: $invalid" >&2
    exit 1
  fi
done
