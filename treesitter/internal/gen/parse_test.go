package gen

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ggstaxx/ggcode/treesitter/internal/lr"
)

// TestTrees parses the files GEN_CORPUS/LANG/*.src with generated parsers
// and compares the trees with those of the reference implementation, listed
// in *.src.tree. Grammars come from GEN_ORACLE as in TestOracle.
func TestTrees(t *testing.T) {
	oracle, corpus := os.Getenv("GEN_ORACLE"), os.Getenv("GEN_CORPUS")
	if oracle == "" || corpus == "" {
		t.Skip("GEN_ORACLE and GEN_CORPUS are not set")
	}
	dirs, _ := os.ReadDir(corpus)
	for _, d := range dirs {
		t.Run(d.Name(), func(t *testing.T) {
			grammar, err := os.ReadFile(filepath.Join(oracle, d.Name()+".json"))
			if err != nil {
				t.Fatal(err)
			}
			_, data, err := Generate(grammar)
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			lang := lr.Load(data, nil)()
			t.Logf("tables: %d bytes, loaded in %v", len(data), time.Since(start))
			files, _ := filepath.Glob(filepath.Join(corpus, d.Name(), "*.src"))
			var mu sync.Mutex
			var bad, size int
			var took time.Duration
			var wg sync.WaitGroup
			work := make(chan string)
			for range 4 {
				wg.Go(func() {
					var p lr.Parser
					var tree lr.Tree
					for f := range work {
						src, _ := os.ReadFile(f)
						want, err := os.ReadFile(f + ".tree")
						if err != nil {
							t.Error(err)
							continue
						}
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
		if n.Field != 0 {
			field = l.FieldName(n.Field)
		}
		fmt.Fprintf(&b, "%d %d %d %s %d%d%d %s\n", len(ends), n.Start, n.End, l.SymbolName(n.Symbol),
			b2i(n.Flags&lr.Named != 0), b2i(n.Flags&lr.Missing != 0), b2i(n.Flags&lr.Extra != 0), field)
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
