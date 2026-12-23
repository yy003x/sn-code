#!/bin/sh
set -eu
root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
test_root=$(mktemp -d)
trap 'rm -rf "$test_root"' EXIT HUP INT TERM
mkdir -p "$test_root/prefix/bin"
PREFIX="$test_root/prefix" sh "$root/scripts/install.sh"
PREFIX="$test_root/prefix" sh "$root/scripts/install.sh"
for bin in sn-code sn-llm; do
  test ! -L "$test_root/prefix/bin/$bin"
  HOME="$test_root" SN_CODE_AGENT_DIR="$test_root/agent" "$test_root/prefix/bin/$bin" --help >/dev/null
done

# 任一目标是无关文件或软链接时，两个命令都不安装，原有文件保持不变。
for bin in sn-code sn-llm; do
  unrelated="$test_root/unrelated-$bin"
  symlink="$test_root/symlink-$bin"
  mkdir -p "$unrelated/bin" "$symlink/bin"
  printf '%s\n' 'unrelated command' > "$unrelated/bin/$bin"
  if PREFIX="$unrelated" sh "$root/scripts/install.sh" >/dev/null 2>&1; then
    printf 'Installer replaced an unrelated %s\n' "$bin" >&2
    exit 1
  fi
  test "$(cat "$unrelated/bin/$bin")" = 'unrelated command'
  test "$(find "$unrelated/bin" -mindepth 1 | wc -l | tr -d ' ')" = 1
  ln -s "$unrelated/bin/$bin" "$symlink/bin/$bin"
  if PREFIX="$symlink" sh "$root/scripts/install.sh" >/dev/null 2>&1; then
    printf 'Installer replaced a symlinked %s\n' "$bin" >&2
    exit 1
  fi
  test -L "$symlink/bin/$bin"
  test "$(find "$symlink/bin" -mindepth 1 | wc -l | tr -d ' ')" = 1
  test "$(cat "$unrelated/bin/$bin")" = 'unrelated command'
done
test ! -e "$test_root/.sn"
test ! -e "$test_root/.pi"
printf '%s\n' 'Install: fresh installation, idempotence, executable isolation and collision protection passed for sn-code and sn-llm'
