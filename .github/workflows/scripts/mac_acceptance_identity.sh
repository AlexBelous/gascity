#!/usr/bin/env bash
set -euo pipefail
commit=$(git rev-parse --verify HEAD)
[[ "$commit" =~ ^[0-9a-f]{40}$ ]] || { echo 'invalid checkout commit' >&2; exit 1; }
host=$(uname -sm)
version=$(go version)
[[ -n "$version" ]] || { echo 'empty Go version' >&2; exit 1; }
env_values=$(make -s test-acceptance-platform-go | paste -sd : -)
[[ "$env_values" =~ ^darwin:(arm64|amd64):(0|1)$ ]] || { echo "invalid Go platform: $env_values" >&2; exit 1; }
case "$host:$env_values" in
  'Darwin arm64:darwin:arm64:'*|'Darwin x86_64:darwin:amd64:'*) ;;
  *) echo "host and Go platform mismatch: $host / $env_values" >&2; exit 1 ;;
esac
printf '%s|%s|%s|%s\n' "$commit" "$host" "$version" "$env_values"
