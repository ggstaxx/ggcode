package grammars_test

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/ggstaxx/ggcode/treesitter/internal/lr"
)

var seeds = []string{
	"", "<<A\n$x\nA\n", "<a><b></a>", "r##\"x\"#\"##", "R\"d(x)d\"", "`a ${b}`\n/*", "$a$ x $a$",
	"a:\n  - b\n c: |\n  x\n", "- a\n  > ```\n  b\n***c**", "if x:\n\tf'''{a}\n  b", "a :b{c:d}/*", "\"\"\"\\\"\"\"\"",
}

// FuzzScanners looks for text on which a translated scanner panics, as C
// code that reads outside an array does in Go. GEN_CORPUS adds seeds.
func FuzzScanners(f *testing.F) {
	names := slices.Sorted(maps.Keys(languages))
	for i, name := range names {
		for _, s := range seeds {
			f.Add(byte(i), s)
		}
		files, _ := filepath.Glob(filepath.Join(os.Getenv("GEN_CORPUS"), name, "*.src"))
		for k := 0; k < len(files); k += len(files)/40 + 1 {
			if b, err := os.ReadFile(files[k]); err == nil && len(b) < 2000 {
				f.Add(byte(i), string(b))
			}
		}
	}
	tooLong := errors.New("too many steps")
	f.Fuzz(func(t *testing.T, lang byte, src string) {
		steps := 0
		p := lr.Parser{Check: func(n int) error {
			if steps += n; steps > 5e6 {
				return tooLong
			}
			return nil
		}}
		var tree lr.Tree
		if err := p.Parse(languages[names[int(lang)%len(names)]](), src, &tree); err != nil && err != tooLong {
			t.Fatal(err)
		}
		if p.Failed > 0 {
			t.Fatal("the scanner failed")
		}
	})
}
