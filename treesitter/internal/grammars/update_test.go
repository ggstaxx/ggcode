package grammars_test

import (
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ggstaxx/ggcode/treesitter/internal/lr"
)

// edited returns src with a random change.
func edited(r *rand.Rand, src string, others []string) string {
	from := r.IntN(len(src) + 1)
	to := from
	switch r.IntN(4) {
	case 0:
		to = min(len(src), from+1+r.IntN(3))
	case 1:
		to = min(len(src), from+r.IntN(80))
	}
	bits := []string{"", "x", " ", "\n", "(", ")", "{", "}", "\"", "'", "`", "/*", "*/", "//", "#", ";", ",", ":", "=", "0", "<a>", "</a>", "\n\n", "  ", "\t", "- ", "|", "\xff", "é", "if ", "end"}
	insert := bits[r.IntN(len(bits))]
	switch r.IntN(6) {
	case 0: // copy a part from elsewhere
		o := others[r.IntN(len(others))]
		i := r.IntN(len(o) + 1)
		insert = o[i:min(len(o), i+r.IntN(60))]
	case 1:
		i := r.IntN(len(src) + 1)
		insert = src[i:min(len(src), i+r.IntN(60))]
	}
	return src[:from] + insert + src[to:]
}

// updateSources returns the files GEN_CORPUS/LANG/*.src or a few lines that
// are not in the language.
func updateSources(name string) []string {
	var out []string
	files, _ := filepath.Glob(filepath.Join(os.Getenv("GEN_CORPUS"), name, "*.src"))
	for _, f := range files {
		if b, err := os.ReadFile(f); err == nil && len(b) > 0 && len(b) < 1<<16 {
			out = append(out, string(b))
		}
	}
	if len(out) == 0 {
		out = seeds
	}
	return out
}

var (
	updateTime = flag.Duration("updatetime", 5*time.Second, "time limit of TestUpdate for each language")
	updateSeed = flag.Uint64("updateseed", 1, "seed for TestUpdate")
)

// TestUpdate checks that Update returns what Parse does, whatever changed.
func TestUpdate(t *testing.T) {
	for name, language := range languages {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			lang := language()
			sources := updateSources(name)
			r := rand.New(rand.NewPCG(*updateSeed, 2))
			var full, inc lr.Parser
			var trees [2]lr.Tree
			var want lr.Tree
			var kept, total, edits int
			var fast, slow time.Duration
			steps := 0
			check := func(n int) error {
				if steps += n; steps > 3e6 {
					return fmt.Errorf("too many steps")
				}
				return nil
			}
			full.Check, inc.Check = check, check
			limit := time.Now().Add(*updateTime)
			for i := 0; time.Now().Before(limit) && (i < len(sources) || i < 50 || *updateSeed > 1); i++ {
				src := sources[r.IntN(len(sources))]
				steps = 0
				if inc.Parse(lang, src, &trees[0]) != nil {
					continue
				}
				now := 0
				for range 12 {
					before := src
					src = edited(r, src, sources)
					steps = 0
					t0 := time.Now()
					segments, err := inc.Update(lang, src, &trees[now], &trees[1-now])
					t1 := time.Now()
					steps = 0
					if full.Parse(lang, src, &want) != nil || err != nil {
						break
					}
					slow += time.Since(t1)
					fast += t1.Sub(t0)
					edits++
					old, got := &trees[now], &trees[1-now]
					now = 1 - now
					if !slices.Equal(got.Nodes, want.Nodes) {
						k := 0
						for k < len(got.Nodes) && k < len(want.Nodes) && got.Nodes[k] == want.Nodes[k] {
							k++
						}
						t.Fatalf("node %d of %d/%d differs\nbefore: %q\nafter:  %q\ngot  %s\nwant %s", k, len(got.Nodes), len(want.Nodes), before, src, outline(lang, got, k), outline(lang, &want, k))
					}
					total += len(got.Nodes)
					for _, s := range segments {
						kept += int(s.To - s.From)
						for i := s.From; i < s.To; i++ {
							a, b := old.Nodes[s.Old+i-s.From], got.Nodes[i]
							if a.Symbol != b.Symbol || int(a.Start)+s.Offset != int(b.Start) || before[a.Start:a.End] != src[b.Start:b.End] {
								t.Fatalf("segment %v: %v is not %v", s, a, b)
							}
						}
					}
				}
			}
			t.Logf("%d edits, %d%% of nodes kept, %v instead of %v", edits, 100*kept/max(1, total), fast, slow)
		})
	}
}

func outline(l *lr.Language, t *lr.Tree, at int) string {
	var b strings.Builder
	for i := max(0, at-3); i < min(len(t.Nodes), at+4); i++ {
		n := t.Nodes[i]
		fmt.Fprintf(&b, "%s[%d-%d]f%d>%d ", l.SymbolName(n.Symbol), n.Start, n.End, n.Field(), n.Next)
	}
	return b.String()
}
