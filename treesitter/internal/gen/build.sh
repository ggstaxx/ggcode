#!/bin/sh
# Regenerates the parser packages under ../grammars and the queries under
# ../../queries from pinned grammars, and then those of the languages that come
# from the Helix editor, which the helix command describes.
#
# Needs curl, tar, shasum (or sha256sum), git, clang and go. HELIX_WORK may name
# a directory that keeps the repositories of the Helix languages between runs.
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

# fetch ID REPO ARCHIVE SHA256
fetch() {
  curl -sSLf -o "$work/$1.tar.gz" "https://github.com/$2/archive/$3.tar.gz"
  got=$(sha256 "$work/$1.tar.gz")
  if [ "$got" != "$4" ]; then
    echo "$2 $3: checksum mismatch: $got" >&2
    exit 1
  fi
  mkdir -p "$work/$1"
  tar -xzf "$work/$1.tar.gz" -C "$work/$1" --strip-components=1
}

(cd "$here" && go build -o "$work/lrgen" ./lrgen)

# generate PACKAGE ID [DIR of the grammar in the archive]
generate() {
  src=$work/$2${3:+/$3}/src
  scanner=
  [ ! -f "$src/scanner.c" ] || scanner=$src/scanner.c
  "$work/lrgen" -o "$out/$1" ${scanner:+-scanner "$scanner"} -clang "${CLANG:-clang}" "$src/grammar.json"
  cp "$work/$2/LICENSE" "$out/$1/LICENSE"
}

fetch go         tree-sitter/tree-sitter-go                refs/tags/v0.25.0 2dc241b97872c53195e01b86542b411a3c1a6201d9c946c78d5c60c063bba1ef
fetch rust       tree-sitter/tree-sitter-rust              refs/tags/v0.24.2 061e90a539a55a6aa65dceb0ad6425c50ab1a6e3e6d4ba430e2795ed4550f10e
fetch python     tree-sitter/tree-sitter-python            refs/tags/v0.25.0 4609a3665a620e117acf795ff01b9e965880f81745f287a16336f4ca86cf270c
fetch javascript tree-sitter/tree-sitter-javascript        refs/tags/v0.25.0 9712fc283d3dc01d996d20b6392143445d05867a7aad76fdd723824468428b86
fetch typescript tree-sitter/tree-sitter-typescript        refs/tags/v0.23.2 2c4ce711ae8d1218a3b2f899189298159d672870b5b34dff5d937bed2f3e8983
fetch json       tree-sitter/tree-sitter-json              refs/tags/v0.24.8 acf6e8362457e819ed8b613f2ad9a0e1b621a77556c296f3abea58f7880a9213
fetch yaml       tree-sitter-grammars/tree-sitter-yaml     refs/tags/v0.7.2  aeaff5731bb8b66c7054c8aed33cd5edea5f4cd2ac71654f3f6c2ba2073d8fac
fetch toml       tree-sitter-grammars/tree-sitter-toml     refs/tags/v0.7.0  7d52a7d4884f307aabc872867c69084d94456d8afcdc63b0a73031a8b29036dc
fetch sql        DerekStride/tree-sitter-sql               df94628d6880d4850573bd8e632959b118c457de f40dbe7cb1cfc64a31cb54074779302d37ec7ceaf8031f0d98c98f96835be69b
fetch bash       tree-sitter/tree-sitter-bash              refs/tags/v0.25.1 2e785a761225b6c433410ef9c7b63cfb0a4e83a35a19e0f2aec140b42c06b52d
fetch css        tree-sitter/tree-sitter-css               refs/tags/v0.25.0 03965344d8c0435dc54fb45b281578420bb7db8b99df4d34e7e74105a274cb79
fetch html       tree-sitter/tree-sitter-html              refs/tags/v0.23.2 21fa4f2d4dcb890ef12d09f4979a0007814f67f1c7294a9b17b0108a09e45ef7
fetch c          tree-sitter/tree-sitter-c                 refs/tags/v0.24.2 2eeb4db31f8fa0865e45488503d13403923bcb485a1bdb637abff8c42dd97364
fetch cpp        tree-sitter/tree-sitter-cpp               refs/tags/v0.23.4 7a2c55afe3028f4105f25762ea58cc16537d1f5a1dcd9cca90410b3cd5d46051
fetch markdown   tree-sitter-grammars/tree-sitter-markdown refs/tags/v0.5.4  481ce2c1cce7b1130bc8455c186052bd0fa461f1ff488666994c6a3da7fca2ac
fetch diff       tree-sitter-grammars/tree-sitter-diff     refs/tags/v0.2.0  6092f7fd11e186d96d3c130fdbe8d03cfc426ee9cc62cf4a2112571b1b0372e6

# SQL takes longer than all others together.
pids=
while read -r args; do
  generate $args &
  pids="$pids $!"
done <<EOF
golang   go
rustlang rust
pylang   python
jslang   javascript
tslang   typescript typescript
tsxlang  typescript tsx
jsonlang json
yamllang yaml
tomllang toml
sqllang  sql
bashlang bash
csslang  css
htmllang html
clang    c
cpplang  cpp
mdlang   markdown tree-sitter-markdown
mdinline markdown tree-sitter-markdown-inline
difflang diff
EOF
for pid in $pids; do wait "$pid"; done

# Collect pinned queries and upstream licenses under treesitter/queries/<lang>/.
queries_root=$here/../../queries

concat() {
  : > "$2"
  for q in $1; do
    printf '; From %s/%s\n\n' "${q%%:*}" "${q#*:}" >> "$2"
    cat "$work/${q%%:*}/${q#*:}" >> "$2"
    printf '\n' >> "$2"
  done
}

collect_queries() {
  name=$1 hl=$2 inj=$3 lics=$4
  dir="$queries_root/$name"
  rm -rf "$dir"
  mkdir -p "$dir"
  concat "$hl" "$dir/highlights.scm"
  [ -z "$inj" ] || concat "$inj" "$dir/injections.scm"
  for l in $lics; do
    if [ "$l" = "${lics%% *}" ]; then
      cp "$work/${l%%:*}/${l#*:}" "$dir/LICENSE"
    else
      cp "$work/${l%%:*}/${l#*:}" "$dir/LICENSE.${l%%:*}"
    fi
  done
}

collect_queries go              "go:queries/highlights.scm" "" "go:LICENSE"
collect_queries rust            "rust:queries/highlights.scm" "rust:queries/injections.scm" "rust:LICENSE"
collect_queries python          "python:queries/highlights.scm" "" "python:LICENSE"
collect_queries javascript      "javascript:queries/highlights.scm javascript:queries/highlights-jsx.scm javascript:queries/highlights-params.scm" "javascript:queries/injections.scm" "javascript:LICENSE"
collect_queries typescript      "javascript:queries/highlights.scm typescript:queries/highlights.scm" "javascript:queries/injections.scm" "typescript:LICENSE javascript:LICENSE"
collect_queries tsx             "javascript:queries/highlights.scm javascript:queries/highlights-jsx.scm typescript:queries/highlights.scm" "javascript:queries/injections.scm" "typescript:LICENSE javascript:LICENSE"
collect_queries json            "json:queries/highlights.scm" "" "json:LICENSE"
collect_queries yaml            "yaml:queries/highlights.scm" "" "yaml:LICENSE"
collect_queries toml            "toml:queries/highlights.scm" "" "toml:LICENSE"
collect_queries sql             "sql:queries/highlights.scm" "" "sql:LICENSE"
collect_queries bash            "bash:queries/highlights.scm" "" "bash:LICENSE"
collect_queries css             "css:queries/highlights.scm" "" "css:LICENSE"
collect_queries html            "html:queries/highlights.scm" "html:queries/injections.scm" "html:LICENSE"
collect_queries c               "c:queries/highlights.scm" "" "c:LICENSE"
collect_queries cpp             "c:queries/highlights.scm cpp:queries/highlights.scm" "cpp:queries/injections.scm" "cpp:LICENSE c:LICENSE"
collect_queries markdown        "markdown:tree-sitter-markdown/queries/highlights.scm" "markdown:tree-sitter-markdown/queries/injections.scm" "markdown:LICENSE"
collect_queries markdown_inline "markdown:tree-sitter-markdown-inline/queries/highlights.scm" "markdown:tree-sitter-markdown-inline/queries/injections.scm" "markdown:LICENSE"
collect_queries diff            "diff:queries/highlights.scm" "diff:queries/injections.scm" "diff:LICENSE"

# This command reads TOML with the parser generated above.
(cd "$here" && go build -o "$work/helix" ./helix)
"$work/helix" -lrgen "$work/lrgen" -clang "${CLANG:-clang}" ${HELIX_WORK:+-work "$HELIX_WORK"} "$here/../.."
