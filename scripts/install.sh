#!/bin/sh
set -eu

root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
prefix=${PREFIX:-"$HOME/.local"}
# sn-code 与 sn-llm 一起安装：任一目标冲突时两个都不安装，避免留下版本不一致的一半。
binaries="sn-code sn-llm"

for bin in $binaries; do
  test -x "$root/build/$bin" || {
    printf '%s\n' 'Build first: make build' >&2
    exit 1
  }
  target="$prefix/bin/$bin"
  if [ -L "$target" ]; then
    printf 'Refusing to replace symlink: %s\n' "$target" >&2
    exit 1
  elif [ -e "$target" ]; then
    # 只替换本产品的 Go 二进制；不以通用版本输出判断文件归属。
    go version -m "$target" | awk -v want="github.com/yy003x/sn-code/cmd/$bin" '$1 == "path" && $2 == want { found=1 } END { exit !found }' || {
      printf 'Refusing unrelated command: %s\n' "$target" >&2
      exit 1
    }
  fi
done

mkdir -p "$prefix/bin"
stage=$(mktemp -d "$prefix/bin/.sn-code-install.XXXXXX")
trap 'rm -rf "$stage"' EXIT HUP INT TERM
for bin in $binaries; do
  cp "$root/build/$bin" "$stage/$bin"
  chmod 755 "$stage/$bin"
done
for bin in $binaries; do
  mv -f "$stage/$bin" "$prefix/bin/$bin"
  printf 'Installed %s (standalone Go binary)\n' "$prefix/bin/$bin"
done
