package grammars_test

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/bashlang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/clang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/cpplang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/csslang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/difflang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/golang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/htmllang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/jslang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/jsonlang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/mdinline"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/mdlang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/pylang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/rustlang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/sqllang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/tomllang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/tslang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/tsxlang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/yamllang"
	"github.com/ggstaxx/ggcode/treesitter/internal/lr"
)

var languages = map[string]func() *lr.Language{
	"go":              golang.Language,
	"rust":            rustlang.Language,
	"python":          pylang.Language,
	"javascript":      jslang.Language,
	"typescript":      tslang.Language,
	"tsx":             tsxlang.Language,
	"json":            jsonlang.Language,
	"yaml":            yamllang.Language,
	"toml":            tomllang.Language,
	"sql":             sqllang.Language,
	"bash":            bashlang.Language,
	"css":             csslang.Language,
	"html":            htmllang.Language,
	"c":               clang.Language,
	"cpp":             cpplang.Language,
	"markdown":        mdlang.Language,
	"markdown_inline": mdinline.Language,
	"diff":            difflang.Language,
}

// TestTrees parses the files GEN_CORPUS/LANG/*.src and compares the trees
// with those of the reference implementation, listed in *.src.tree.
func TestTrees(t *testing.T) {
	corpus := os.Getenv("GEN_CORPUS")
	if corpus == "" {
		t.Skip("GEN_CORPUS is not set")
	}
	for name, language := range languages {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			lang := language()
			files, _ := filepath.Glob(filepath.Join(corpus, name, "*.src"))
			var mu sync.Mutex
			var bad, size int
			var took time.Duration
			var wg sync.WaitGroup
			work := make(chan string)
			for range 2 {
				wg.Go(func() {
					steps := 0
					p := lr.Parser{Check: func(n int) error {
						if steps += n; steps > 1e8 {
							return errors.New("too many steps")
						}
						return nil
					}}
					var tree lr.Tree
					for f := range work {
						src, _ := os.ReadFile(f)
						want, err := os.ReadFile(f + ".tree")
						if err != nil {
							t.Error(err)
							continue
						}
						steps = 0
						start := time.Now()
						err = p.Parse(lang, string(src), &tree)
						d := time.Since(start)
						got := dumpTree(lang, &tree)
						mu.Lock()
						took += d
						size += len(src)
						if err != nil || !bytes.Equal(got, want) {
							if bad++; bad <= 5 {
								t.Errorf("%s: %v %s", f, err, firstDifference(got, want))
							}
						}
						mu.Unlock()
					}
				})
			}
			for _, f := range files {
				work <- f
			}
			close(work)
			wg.Wait()
			t.Logf("%d of %d files differ; %d bytes in %v", bad, len(files), size, took)
		})
	}
}

func dumpTree(l *lr.Language, t *lr.Tree) []byte {
	var b bytes.Buffer
	var ends []uint32
	for i := range t.Nodes {
		for len(ends) > 0 && ends[len(ends)-1] <= uint32(i) {
			ends = ends[:len(ends)-1]
		}
		n := &t.Nodes[i]
		field := "-"
		if f := n.Field(); f != 0 {
			field = l.FieldName(f)
		}
		flags := n.Flags()
		fmt.Fprintf(&b, "%d %d %d %s %d%d%d %s\n", len(ends), n.Start, n.End, l.SymbolName(n.Symbol),
			b2i(flags&lr.Named != 0), b2i(flags&lr.Missing != 0), b2i(flags&lr.Extra != 0), field)
		ends = append(ends, n.Next)
	}
	return b.Bytes()
}

func firstDifference(got, want []byte) string {
	g, w := strings.Split(string(got), "\n"), strings.Split(string(want), "\n")
	for i := range g {
		if i >= len(w) || g[i] != w[i] {
			from := max(0, i-2)
			return fmt.Sprintf("line %d\n got: %q\nwant: %q", i+1, g[from:min(i+3, len(g))], w[min(from, len(w)):min(i+3, len(w))])
		}
	}
	return "shorter than wanted"
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
