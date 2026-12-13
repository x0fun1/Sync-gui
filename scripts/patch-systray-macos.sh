#!/usr/bin/env bash
set -euo pipefail

go mod download github.com/getlantern/systray
module_dir="$(go list -m -f '{{.Dir}}' github.com/getlantern/systray)"
source_file="$module_dir/systray_darwin.m"

if [[ ! -f "$source_file" ]]; then
  echo "systray Objective-C source not found: $source_file" >&2
  exit 1
fi

if grep -Eq '(^|[^[:alnum:]_])AppDelegate([^[:alnum:]_]|$)' "$source_file"; then
  chmod u+w "$source_file"
  perl -pi -e 's/\bAppDelegate\b/SystrayAppDelegate/g' "$source_file"
fi

if grep -Eq '(^|[^[:alnum:]_])AppDelegate([^[:alnum:]_]|$)' "$source_file"; then
  echo "systray Objective-C AppDelegate rename did not complete" >&2
  exit 1
fi

grep -q '@implementation SystrayAppDelegate' "$source_file"
