package helix

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ggstaxx/ggcode/syntax"
	"github.com/ggstaxx/ggcode/treesitter"
	"github.com/ggstaxx/ggcode/treesitter/internal/lr"
	"github.com/ggstaxx/ggcode/treesitter/internal/pack"
)

var (
	update    = flag.Bool("update", false, "rewrite testdata/highlights.txt")
	helixTime = flag.Duration("helixtime", 20*time.Millisecond, "time limit of TestHelixUpdates for each language")
	helixSeed = flag.Uint64("helixseed", 1, "seed for TestHelixUpdates")
)

// helixSamples reads a text for each language of helixEntries. The texts come
// from the tests of the grammars.
func helixSamples(t testing.TB) map[string]string {
	b, err := os.ReadFile("testdata/helix_samples.txt")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	key := ""
	for line := range strings.Lines(string(b)) {
		if k, ok := strings.CutPrefix(line, "-- "); ok && strings.HasSuffix(k, " --\n") {
			key = strings.TrimSuffix(k, " --\n")
			continue
		}
		out[key] += line
	}
	return out
}

func readQuery(dir, name string, outer []string) (string, bool) {
	if slices.Contains(outer, dir) {
		return "", false
	}
	raw, err := fs.ReadFile(queryFS, path.Join("queries", dir, name))
	if err != nil {
		return "", false
	}
	src := string(raw)
	const inherits = "; inherits:"
	if !strings.HasPrefix(src, inherits) && !strings.Contains(src, "\n"+inherits) {
		return src, true
	}
	var b strings.Builder
	for line := range strings.Lines(src) {
		list, ok := strings.CutPrefix(line, inherits)
		if !ok {
			b.WriteString(line)
			continue
		}
		for lang := range strings.SplitSeq(list, ",") {
			q, _ := readQuery(path.Join(path.Dir(dir), strings.TrimSpace(lang)), name, append(outer, dir))
			b.WriteString(q)
			b.WriteByte('\n')
		}
	}
	return b.String(), true
}

func appendSpans(b []byte, src string, spans []syntax.Span) []byte {
	for _, s := range spans {
		b = fmt.Appendf(b, "%d-%d %v %q\n", s.Start, s.End, s.Token, src[s.Start:s.End])
	}
	return b
}

// outdated lists the queries that ask for nodes that the grammar does not
// have: either Helix has the same mismatch, or the grammar is a later version.
var outdated = []string{
	"bitbake/highlights.scm", "dtd/highlights.scm", "prql/highlights.scm", "verilog/highlights.scm",
	"astro/injections.scm", "vue/highlights.scm",
}

// TestHighlightAll checks every Helix language's queries and compares the
// highlights of each sample (including injected languages) with
// testdata/highlights.txt.
func TestHighlightAll(t *testing.T) {
	samples := helixSamples(t)
	eng := Registry().(*treesitter.Engine)
	var got bytes.Buffer
	for i := range helixEntries {
		e := &helixEntries[i]
		dir := e.Queries
		if dir == "" {
			dir = e.Key
		}
		for _, file := range []string{"highlights.scm", "injections.scm"} {
			src, ok := readQuery(dir, file, nil)
			if !ok {
				if file == "highlights.scm" {
					t.Errorf("%s has no highlights", e.Key)
				}
				continue
			}
			q, err := lr.NewQuery(e.Load(), src)
			if err != nil {
				t.Errorf("%s/%s: %v", e.Key, file, err)
			} else if len(q.Unknown) > 0 && !slices.Contains(outdated, e.Key+"/"+file) {
				t.Errorf("%s/%s: unknown nodes %q", e.Key, file, q.Unknown)
			}
		}
		src := samples[e.Key]
		spans, err := eng.Highlight(e.Key, src)
		if err != nil || len(spans) == 0 {
			t.Errorf("%s: %d spans, %v", e.Key, len(spans), err)
		}
		fmt.Fprintf(&got, "%s %d %.8x\n", e.Key, len(spans), sha256.Sum256(appendSpans(nil, src, spans)))
	}
	const file = "testdata/highlights.txt"
	if *update {
		if err := os.WriteFile(file, got.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	old := strings.Split(string(want), "\n")
	for line := range strings.SplitSeq(got.String(), "\n") {
		if line == "" {
			continue
		}
		if !slices.Contains(old, line) {
			t.Errorf("not as in %s: %s", file, line)
		}
	}

	langs := Languages()
	if len(langs) < 300 || !slices.IsSorted(langs) {
		t.Fatalf("helix.Languages() returned %d entries, want >= 300 sorted", len(langs))
	}
}

// readTexts reads a file of texts that each follow their length in four bytes.
func readTexts(file string) (out []string) {
	b, _ := os.ReadFile(file)
	for len(b) >= 4 {
		n := int(binary.LittleEndian.Uint32(b))
		if len(b) < 4+n {
			break
		}
		out = append(out, string(b[4:4+n]))
		b = b[4+n:]
	}
	return out
}

// helixTexts returns the texts for a language in HELIX_CORPUS/NAME.in, or its
// sample.
func helixTexts(e *pack.Entry, samples map[string]string) []string {
	out := []string{samples[e.Key]}
	for _, s := range readTexts(filepath.Join(os.Getenv("HELIX_CORPUS"), e.Key+".in")) {
		if len(s) > 0 && len(s) < 20000 {
			out = append(out, s)
		}
	}
	return out
}

// TestHelixUpdates checks that after random edits both the syntax tree and
// the highlights are those of a new text.
func TestHelixUpdates(t *testing.T) {
	samples := helixSamples(t)
	tooLong := errors.New("too many steps")
	for i := range helixEntries {
		entry := &helixEntries[i]
		t.Run(entry.Key, func(t *testing.T) {
			t.Parallel()
			texts := helixTexts(entry, samples)
			src := ""
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("%q: panic: %v", src, r)
				}
			}()
			lang := entry.Load()
			e := NewEngine(treesitter.WithTimeout(0), treesitter.WithStepBudget(1e7), treesitter.WithWorkers(1))
			defer e.Close()
			resolved, hasSession := e.Resolve(syntax.DocumentSpec{Language: entry.Key})
			steps := 0
			check := func(n int) error {
				if steps += n; steps > 3e6 {
					return tooLong
				}
				return nil
			}
			full, inc := lr.Parser{Check: check}, lr.Parser{Check: check}
			var trees [2]lr.Tree
			var want lr.Tree
			r := rand.New(rand.NewPCG(*helixSeed, 3))
			for limit := time.Now().Add(*helixTime); time.Now().Before(limit); {
				src = texts[r.IntN(len(texts))]
				var sess syntax.Session
				if hasSession {
					sess = resolved.Open()
				}
				if steps = 0; inc.Parse(lang, src, &trees[0]) != nil {
					if sess != nil {
						_ = sess.Close()
					}
					continue
				}
				for j := range 12 {
					from := r.IntN(len(src) + 1)
					to := min(len(src), from+r.IntN(2)*r.IntN(30))
					o := texts[r.IntN(len(texts))]
					k := r.IntN(len(o) + 1)
					insert := o[k:min(len(o), k+r.IntN(2)*r.IntN(40))]
					if r.IntN(2) == 0 {
						insert = []string{"x", " ", "\n", "\"", "`", "{", ")", "/*", "}", "<", "\n\n", "*", "\xff", "#", "'", "end", "  "}[r.IntN(17)]
					}
					before := src
					src = src[:from] + insert + src[to:]
					steps = 0
					_, err := inc.Update(lang, src, &trees[j%2], &trees[1-j%2])
					steps = 0
					if err2 := full.Parse(lang, src, &want); err != nil || err2 != nil {
						if err != nil && err != tooLong || err2 != nil && err2 != tooLong {
							t.Fatal(err, err2)
						}
						break
					}
					if !slices.Equal(trees[1-j%2].Nodes, want.Nodes) {
						t.Fatalf("other tree\nbefore: %q\nafter:  %q", before, src)
					}
					if sess == nil {
						continue
					}
					got, err := sess.Update(context.Background(), syntax.String(src), nil)
					spans, err2 := e.Highlight(entry.Key, src)
					if errors.Is(err2, treesitter.ErrStepLimit) {
						break
					}
					if err != nil || err2 != nil {
						t.Fatal(err, err2)
					}
					if !slices.Equal(got.Spans(nil, 0, len(src)), spans) {
						t.Fatalf("other highlights\nbefore: %q\nafter:  %q", before, src)
					}
				}
				if sess != nil {
					_ = sess.Close()
				}
			}
		})
	}
}

func TestInjectedText(t *testing.T) {
	eng := Registry().(*treesitter.Engine)
	for _, c := range []struct {
		lang, src, text string
		want            syntax.Token
	}{
		{"markdown", "text *a*\n", "a*", syntax.TokenEmphasis},
		{"markdown", "> ```go\n> x := `\n> a`\n> ```\n", "a`", syntax.TokenString},
		// Cross-pack injection: core markdown injecting Helix ruby/java/zig.
		{"markdown", "```ruby\ndef greet(name)\n  puts name\nend\n```\n", "def", syntax.TokenKeyword},
		{"markdown", "```java\npublic class Demo { int x = 1; }\n```\n", "class", syntax.TokenKeyword},
		{"html", "<style>a { color: red }</style>", "color", syntax.TokenProperty},
		{"erb", "<% if a %>\n<b>x</b>\n<% end %>\n", "end", syntax.TokenKeyword},
		{"ejs", "<% if (a) { %><b>x</b><% } else { %>y<% } %>\n", "else", syntax.TokenKeyword},
		{"php", "<b>x</b><?php f(); ?><i>y</i>\n", "i>y", syntax.TokenTag},
		{"nix", "{ x = ''\n  a\n''; }\n", "x", syntax.TokenProperty},
		{"github-action", "jobs:\n  a:\n    steps:\n      - run: |\n          if true; then echo x; fi\n", "then", syntax.TokenKeyword},
	} {
		spans, err := eng.Highlight(c.lang, c.src)
		if err != nil {
			t.Fatal(err)
		}
		at := strings.LastIndex(c.src, c.text)
		i := slices.IndexFunc(spans, func(s syntax.Span) bool { return s.Start <= at && at < s.End })
		if i < 0 || spans[i].Token != c.want {
			t.Errorf("%s: %q: %q is not a %v: %v", c.lang, c.src, c.text, c.want, spans)
		}
	}
}

func TestLookupHelix(t *testing.T) {
	for _, c := range []struct{ language, path, line, want string }{
		{path: "a/Main.java", want: "java"},
		{path: "x.kt", want: "kotlin"},
		{path: "x.rb", want: "ruby"},
		{path: "Dockerfile", want: "dockerfile"},
		{path: "Dockerfile.dev", want: "dockerfile"},
		{path: "docker-compose.yml", want: "docker-compose"},
		{path: "r/.github/workflows/ci.yml", want: "github-action"},
		{path: "r/config.yml", want: "yaml"},
		{path: "a/index.html.ep", want: "embedded-perl"},
		{path: "a/index.html", want: "html"},
		{path: "go.mod", want: "gomod"},
		{path: "x.go", want: "go"},
		{language: "ruby", want: "ruby"},
		{line: "#!/usr/bin/env ruby", want: "ruby"},
		{line: "#!/usr/bin/lua5.4", want: "lua"},
	} {
		cfg, ok := Lookup(syntax.DocumentSpec{Language: c.language, Path: c.path, FirstLine: c.line})
		if !ok || cfg.Key != c.want {
			t.Errorf("%+v is %q (ok=%v)", c, cfg.Key, ok)
		}
	}
}

func TestWithPackCustomEngine(t *testing.T) {
	t.Parallel()
	eng := treesitter.NewEngine(treesitter.WithWorkers(1), treesitter.WithPack(Pack()))
	defer eng.Close()

	spans, err := eng.Highlight("ruby", "def hello\n  42\nend\n")
	if err != nil || len(spans) == 0 {
		t.Fatalf("WithPack(helix.Pack()) ruby highlight: spans=%d err=%v", len(spans), err)
	}
	if _, ok := eng.Lookup(syntax.DocumentSpec{Path: "Main.java"}); !ok {
		t.Fatal("expected WithPack engine to resolve java")
	}
}
