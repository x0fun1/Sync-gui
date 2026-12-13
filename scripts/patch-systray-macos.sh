#!/usr/bin/env bash
set -euo pipefail

module_version="v1.2.2"
module_path="github.com/getlantern/systray"
go mod download "$module_path@$module_version"
source_file="$(go env GOMODCACHE)/github.com/getlantern/systray@$module_version/systray_darwin.m"

if [[ ! -f "$source_file" ]]; then
  echo "systray Objective-C source not found: $source_file" >&2
  exit 1
fi

echo "Patching systray Objective-C delegate in $source_file"

if grep -Eq '(^|[^[:alnum:]_])AppDelegate([^[:alnum:]_]|$)' "$source_file"; then
  chmod u+w "$source_file"
  temporary_file="$(mktemp)"
  trap 'rm -f "$temporary_file"' EXIT
  perl -pe 's/\bAppDelegate\b/SystrayAppDelegate/g' "$source_file" > "$temporary_file"
  cat "$temporary_file" > "$source_file"
fi

if grep -Eq '(^|[^[:alnum:]_])AppDelegate([^[:alnum:]_]|$)' "$source_file"; then
  echo "systray Objective-C AppDelegate rename did not complete" >&2
  exit 1
fi

grep -q '@implementation SystrayAppDelegate' "$source_file"
