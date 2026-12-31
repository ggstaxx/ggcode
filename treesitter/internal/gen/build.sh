#!/bin/sh
# Regenerates the parser packages under ../grammars from pinned grammars.
#
# Needs curl, tar, shasum (or sha256sum) and go. The versions must match those
# in ../tsgen/build.sh, because the queries are shared.
set -eu

here=$(cd "$(dirname "$0")" && pwd)
out=$here/../grammars
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

sha256() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | cut -d' ' -f1
  else
    shasum -a 256 "$1" | cut -d' ' -f1
  fi
}

generate() {
  package=$1 repo=$2 tag=$3 want=$4
  curl -sSLf -o "$work/$package.tar.gz" "https://github.com/$repo/archive/refs/tags/$tag.tar.gz"
  got=$(sha256 "$work/$package.tar.gz")
  if [ "$got" != "$want" ]; then
    echo "$repo $tag: checksum mismatch: $got" >&2
    exit 1
  fi
  mkdir -p "$work/$package"
  tar -xzf "$work/$package.tar.gz" -C "$work/$package" --strip-components=1
  (cd "$here" && go run ./lrgen -o "$out/$package" "$work/$package/src/grammar.json")
}

generate golang   tree-sitter/tree-sitter-go               v0.25.0 2dc241b97872c53195e01b86542b411a3c1a6201d9c946c78d5c60c063bba1ef
generate jsonlang tree-sitter/tree-sitter-json             v0.24.8 acf6e8362457e819ed8b613f2ad9a0e1b621a77556c296f3abea58f7880a9213
generate clang    tree-sitter/tree-sitter-c                v0.24.2 2eeb4db31f8fa0865e45488503d13403923bcb485a1bdb637abff8c42dd97364
generate difflang tree-sitter-grammars/tree-sitter-diff    v0.2.0 6092f7fd11e186d96d3c130fdbe8d03cfc426ee9cc62cf4a2112571b1b0372e6
