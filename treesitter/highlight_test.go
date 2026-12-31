package treesitter

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ggstaxx/ggcode/syntax"
)

// samples has a text for each language.
var samples = map[string]string{
	"go":              "package p\n\n// 주석\nfunc (r *T) f(a int) string {\n\tif x := a << 2; x > 0x1f {\n\t\treturn fmt.Sprintf(`raw`, \"s\\n\", 'c', 1.5)\n\t}\n\tm := map[string][]int{\"a\": {1, 2}}\n\tgo func() { ch <- m }()\n\treturn nil\n}\n",
	"json":            "{\"a\": [1, -2.5e3, true, null], \"b\\u00e9\": {\"c\": \"x\\n\"}}\n",
	"c":               "#include <stdio.h>\n#define MAX(a, b) ((a) > (b) ? (a) : (b))\n/* c */\nstatic int main(int argc, char **argv) {\n  struct s *p = (struct s *)argv;\n  for (int i = 0; i < 10; i++) p->x[i] = sizeof(int) * 0xffUL;\n  printf(\"%d\\n\", p->y);\n  return NULL;\n}\n",
	"diff":            "diff --git a/x.go b/x.go\nindex 83db48f..bf269f4 100644\n--- a/x.go\n+++ b/x.go\n@@ -1,3 +1,3 @@ func f\n context\n-old line\n+new line\n",
	"rust":            "//! doc\nuse std::fmt;\n#[derive(Debug)]\nstruct P<'a, T: Copy> { x: &'a T }\nimpl<'a> fmt::Display for P<'a, i32> {\n    fn fmt(&self, f: &mut fmt::Formatter) -> fmt::Result { write!(f, \"{}\\n\", self.x) }\n}\n/* a /* nested */ */\nfn main() { let s = r##\"raw \"# x\"##; let c = 'c'; let y = 1.5f32 as u8; }\n",
	"python":          "@dec\ndef f(a: int = 1, *b) -> str:\n    \"\"\"doc\"\"\"\n    if a:\n        x = f'{a!r:>{b}} \\n' + rb\"raw\"\n    elif not b: pass\n    return [i for i in range(10)]\nclass A(B):\n    y = 0x1f  # note\n",
	"javascript":      "import a from \"b\";\n// note\nclass A extends B { #p = 1; get x() { return `t ${a + `n${1}`} \\n`; } }\nconst f = async (x) => { await x?.y; return /re[/]g/gi.test(x) }\nlet i = 0\n++i\n<!-- html\nvar o = <div className=\"c\">text {f} &amp;</div>;\n",
	"typescript":      "interface I<T> { a?: string; readonly b: T[] }\ntype U = \"x\" | keyof I<number>;\nabstract class A { constructor(private x: number) {} abstract f(): void\n  g(): U { return `a${this.x}` as U } }\nenum E { A = 1, B }\nlet v = <any>null!\n",
	"tsx":             "import React from \"react\";\ntype P = { n: number };\nconst C = ({ n }: P) => <A.B x=\"y\" {...n}>text {`t${n}`}<br/></A.B>;\nfunction f<T,>(x: T): T | undefined { return x /* c */ }\n",
	"yaml":            "%YAML 1.2\n---\n# note\na: &x 1.5\nb:\n  - *x\n  - \"q\\n\": 'it''s'\nc: |-\n  block\n   text\n\nd: {e: [true, ~], f: !!str x}\n? k\n: >\n folded\n...\n",
	"toml":            "# note\ntitle = \"a\\n\"\n[t.u]\nd = 1979-05-27T07:32:00Z\ns = '''raw'''\nm = \"\"\"\nx \"\"y\"\"\"\na = [1, 2.5, { b = true }]\n[[p]]\n",
	"sql":             "-- note\nSELECT a.id, COUNT(*) AS n FROM t a\nLEFT JOIN u ON a.id = u.id WHERE a.x LIKE 'y%' AND b > 1.5;\nCREATE FUNCTION f() RETURNS int AS $x$ SELECT 1; $x$ LANGUAGE sql;\n",
	"bash":            "#!/bin/bash\nf() { local x=${1:-a}; echo \"$x $(date +%s)\" > /dev/null; }\ncat <<EOF | grep -v 'b'\nt $HOME `ls`\nEOF\nif [[ $a =~ ^x.*$ && -f b ]]; then f $((1 + 2)); fi\nfor i in {1..3}; do :; done # note\n",
	"css":             "@import \"a.css\";\n/* note */\n@media (max-width: 10px) { a:hover > .b #c::before { color: #fff; margin: -1.5em auto !important } }\n.a { &:not(.b) c { width: calc(1% + var(--x)); } }\n",
	"html":            "<!DOCTYPE html>\n<html><head><style>a { b: c }</style><script>let x = \"</b>\";</script></head>\n<!-- note --><body class=\"a\" id=b><p>one<p>two &amp; <br/><x-y>z</x-y></i></body></html>\n",
	"cpp":             "#include <vector>\nnamespace a::b {\ntemplate <typename T, int N = 2> class C : public D {\n public:\n  explicit C(T&& x) noexcept : x_(std::move(x)) {}\n  auto f() const -> int { return [&](auto y) { return y + 0x1'0p2; }(1); }\n};\nconst char *s = R\"d(raw )\" x)d\"; // note\n}\n",
	"markdown":        "# Title\ntext *a*\n> quote\n> - item\n>\n1. one\n\n   ```go\n   x := 1\n   ```\n| a | b |\n|---|:-:|\n| 1 | 2 |\n\nSet\n===\n<div>\n[r]: http://x \"t\"\n",
	"markdown_inline": "*a **b** c* __d__ `` c ` `` [l](http://x \"t\") ![i][r] <b>h</b> ~~s~~ $m$ \\* &amp; <http://a.b>\n",
}

// variants returns a sample and broken versions of it, in a fixed order.
func variants(s string) []string {
	out := []string{s}
	for i := range s {
		out = append(out, s[:i], s[:i]+s[i+1:], s[:i]+"{"+s[i:], s[:i]+"\""+s[i:], s[:i]+"\xff"+s[i:])
	}
	return out
}

func appendResult(b []byte, src string, spans []syntax.Span, injs []injectionRange) []byte {
	for _, s := range spans {
		b = fmt.Appendf(b, "%d-%d %v %q\n", s.Start, s.End, s.Token, src[s.Start:s.End])
	}
	for _, i := range injs {
		b = fmt.Appendf(b, "%d-%d in %s\n", i.start, i.end, i.language)
	}
	return b
}

var update = flag.Bool("update", false, "rewrite the files in testdata/highlight")

// TestHighlights compares highlights with testdata/highlight/LANG.txt, which
// holds those of the sample and a hash of those of all its variants. The files
// were written by tree-sitter's own C code, so think twice before updating
// them.
func TestHighlights(t *testing.T) {
	for id := range langCount {
		key := catalog[id].Key
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			var w worker
			var got []byte
			hash := sha256.New()
			for i, src := range variants(samples[key]) {
				for _, r := range [][2]int{{0, len(src)}, {len(src) / 3, len(src) / 2}} {
					if r[1] == 0 {
						continue
					}
					spans, injs, err := w.highlight(context.Background(), &engineConfig{}, id, src, r[0], r[1], true)
					if err != nil {
						t.Fatalf("%q: %v", src, err)
					}
					text := appendResult(nil, src, spans, injs)
					if hash.Write(append(text, 0)); i == 0 && r[0] == 0 {
						got = text
					}
				}
			}
			got = fmt.Appendf(got, "variants %x\n", hash.Sum(nil))
			file := filepath.Join("testdata", "highlight", key+".txt")
			if *update {
				if err := os.WriteFile(file, got, 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("got\n%s\nwant\n%s", got, want)
			}
		})
	}
}

func TestLimits(t *testing.T) {
	src := strings.Repeat(samples["go"], 200)
	run := func(ctx context.Context, opts ...Option) error {
		var w worker
		cfg := NewEngine(opts...).cfg
		_, _, err := w.highlight(ctx, &cfg, LangGo, src, 0, len(src), false)
		if err != nil {
			// The worker must remain usable.
			if spans, _, err := w.highlight(context.Background(), &engineConfig{}, LangGo, src, 0, len(src), false); err != nil || len(spans) == 0 {
				t.Errorf("after an aborted parse: %d spans, %v", len(spans), err)
			}
		}
		return err
	}
	if err := run(context.Background(), WithStepBudget(5000)); !errors.Is(err, ErrStepLimit) {
		t.Errorf("step budget: got %v", err)
	}
	if err := run(context.Background(), WithTimeout(1)); !errors.Is(err, ErrTimeout) {
		t.Errorf("timeout: got %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := run(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: got %v", err)
	}
}

func TestMatchGlob(t *testing.T) {
	for _, c := range []struct {
		pattern, name string
		want          bool
	}{
		{"i3/config", "/home/x/.config/i3/config", true},
		{"i3/config", "i3/config", true},
		{"i3/config", "ai3/config", false},
		{"i3/config", "i3/config/x", false},
		{"/etc/x", "/etc/x", true},
		{"/etc/x", "a/etc/x", false},
		{"dockerfile.*", "a/dockerfile.dev", true},
		{"jj/**/*.toml", "jj/a.toml", true},
		{"jj/**/*.toml", "x/jj/a/b/c.toml", true},
		{"jj/**/*.toml", "x/jj/a/b/c.txt", false},
		{".github/workflows/*.yml", "r/.github/workflows/ci.yml", true},
		{".github/workflows/*.yml", "r/.github/workflows/a/ci.yml", false},
	} {
		if got := matchGlob(c.pattern, c.name); got != c.want {
			t.Errorf("%s matches %s: %v", c.pattern, c.name, got)
		}
	}
}
