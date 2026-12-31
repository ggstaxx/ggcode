package treesitter

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ggstaxx/ggcode/syntax"
	"github.com/ggstaxx/ggcode/treesitter/internal/lr"
)

// helixSamples reads a text for each language of helixCatalog. The texts come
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

// outdated lists the queries that ask for nodes that the grammar does not
// have: either Helix has the same mismatch, or the grammar is a later version.
var outdated = []string{
	"bitbake/highlights.scm", "dtd/highlights.scm", "prql/highlights.scm", "verilog/highlights.scm",
	"astro/injections.scm", "vue/highlights.scm",
}

// TestHighlightAll compares the highlights of a sample for each language,
// including the languages inside of it, with testdata/highlights.txt.
func TestHighlightAll(t *testing.T) {
	helix := helixSamples(t)
	var got bytes.Buffer
	for id := range languageCount {
		cfg := id.config()
		src := samples[cfg.Key]
		if id >= langCount {
			src = helix[cfg.Key]
		}
		if cfg.ID != id {
			t.Errorf("%s has the ID %d instead of %d", cfg.Key, cfg.ID, id)
		}
		for _, file := range []string{"highlights.scm", "injections.scm"} {
			src, ok := cfg.readQueryFile(file)
			if !ok {
				if file == "highlights.scm" {
					t.Errorf("%s has no highlights", cfg.Key)
				}
				continue
			}
			q, err := compileQuery(id.grammar().load(), src)
			if err != nil {
				t.Errorf("%s/%s: %v", cfg.Key, file, err)
			} else if len(q.Unknown) > 0 && !slices.Contains(outdated, cfg.Key+"/"+file) {
				t.Errorf("%s/%s: unknown nodes %q", cfg.Key, file, q.Unknown)
			}
		}
		spans, err := Registry().(*Engine).Highlight(cfg.Key, src)
		if err != nil || len(spans) == 0 {
			t.Errorf("%s: %d spans, %v", cfg.Key, len(spans), err)
		}
		fmt.Fprintf(&got, "%s %d %.8x\n", cfg.Key, len(spans), sha256.Sum256(appendResult(nil, src, spans, nil)))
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
		if !slices.Contains(old, line) {
			t.Errorf("not as in %s: %s", file, line)
		}
	}
}

var (
	helixTime = flag.Duration("helixtime", 20*time.Millisecond, "time limit of TestHelixUpdates for each language")
	helixSeed = flag.Uint64("helixseed", 1, "seed for TestHelixUpdates")
)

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
func helixTexts(cfg *LanguageConfig, samples map[string]string) []string {
	out := []string{samples[cfg.Key]}
	for _, s := range readTexts(filepath.Join(os.Getenv("HELIX_CORPUS"), cfg.Key+".in")) {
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
	for id := langCount; id < languageCount; id++ {
		cfg := id.config()
		t.Run(cfg.Key, func(t *testing.T) {
			t.Parallel()
			texts := helixTexts(cfg, samples)
			src := ""
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("%q: panic: %v", src, r)
				}
			}()
			lang := id.grammar().load()
			e := NewEngine(WithTimeout(0), WithStepBudget(1e7), WithWorkers(1))
			defer e.Close()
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
				s := &tsSession{engine: e, doc: document{lang: id}}
				if steps = 0; inc.Parse(lang, src, &trees[0]) != nil {
					continue
				}
				for i := range 12 {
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
					_, err := inc.Update(lang, src, &trees[i%2], &trees[1-i%2])
					steps = 0
					if err2 := full.Parse(lang, src, &want); err != nil || err2 != nil {
						if err != nil && err != tooLong || err2 != nil && err2 != tooLong {
							t.Fatal(err, err2)
						}
						break
					}
					if !slices.Equal(trees[1-i%2].Nodes, want.Nodes) {
						t.Fatalf("other tree\nbefore: %q\nafter:  %q", before, src)
					}
					got, err := s.Update(context.Background(), syntax.String(src), nil)
					spans, err2 := e.highlightWithLang(context.Background(), id, src, 0, len(src), 0)
					if errors.Is(err2, ErrStepLimit) {
						break
					}
					if err != nil || err2 != nil {
						t.Fatal(err, err2)
					}
					if !slices.Equal(got.Spans(nil, 0, len(src)), spans) {
						t.Fatalf("other highlights\nbefore: %q\nafter:  %q", before, src)
					}
				}
			}
		})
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

func TestInjectedText(t *testing.T) {
	for _, c := range []struct {
		lang, src, text string
		want            syntax.Token
	}{
		{"markdown", "text *a*\n", "a*", syntax.TokenEmphasis},
		{"markdown", "> ```go\n> x := `\n> a`\n> ```\n", "a`", syntax.TokenString},
		{"html", "<style>a { color: red }</style>", "color", syntax.TokenProperty},
		{"erb", "<% if a %>\n<b>x</b>\n<% end %>\n", "end", syntax.TokenKeyword},
		{"ejs", "<% if (a) { %><b>x</b><% } else { %>y<% } %>\n", "else", syntax.TokenKeyword},
		{"php", "<b>x</b><?php f(); ?><i>y</i>\n", "i>y", syntax.TokenTag},
		{"nix", "{ x = ''\n  a\n''; }\n", "x", syntax.TokenProperty},
		{"github-action", "jobs:\n  a:\n    steps:\n      - run: |\n          if true; then echo x; fi\n", "then", syntax.TokenKeyword},
	} {
		spans, err := Registry().(*Engine).Highlight(c.lang, c.src)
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
			t.Errorf("%+v is %q", c, cfg.Key)
		}
	}
}
