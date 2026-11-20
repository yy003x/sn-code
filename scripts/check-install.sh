#!/bin/sh
set -eu
root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
test_root=$(mktemp -d)
trap 'rm -rf "$test_root"' EXIT HUP INT TERM
mkdir -p "$test_root/prefix/bin" "$test_root/unrelated/bin" "$test_root/symlink/bin"
PREFIX="$test_root/prefix" sh "$root/scripts/install.sh"
test ! -L "$test_root/prefix/bin/sn-code"
PREFIX="$test_root/prefix" sh "$root/scripts/install.sh"
HOME="$test_root" SN_CODE_AGENT_DIR="$test_root/agent" "$test_root/prefix/bin/sn-code" --help >/dev/null
printf '%s\n' 'unrelated command' > "$test_root/unrelated/bin/sn-code"
if PREFIX="$test_root/unrelated" sh "$root/scripts/install.sh" >/dev/null 2>&1; then
  printf '%s\n' 'Installer replaced an unrelated command' >&2
  exit 1
fi
test "$(cat "$test_root/unrelated/bin/sn-code")" = 'unrelated command'
ln -s "$test_root/unrelated/bin/sn-code" "$test_root/symlink/bin/sn-code"
if PREFIX="$test_root/symlink" sh "$root/scripts/install.sh" >/dev/null 2>&1; then
  printf '%s\n' 'Installer replaced a symlink' >&2
  exit 1
fi
test -L "$test_root/symlink/bin/sn-code"
test "$(cat "$test_root/unrelated/bin/sn-code")" = 'unrelated command'
test ! -e "$test_root/.sn"
test ! -e "$test_root/.pi"
printf '%s\n' 'Install: fresh installation, idempotence, executable isolation and collision protection passed'
