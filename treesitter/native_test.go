package treesitter

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

var nativeSamples = map[string]string{
	"go":   "package p\n\n// 주석\nfunc (r *T) f(a int) string {\n\tif x := a << 2; x > 0x1f {\n\t\treturn fmt.Sprintf(`raw`, \"s\\n\", 'c', 1.5)\n\t}\n\tm := map[string][]int{\"a\": {1, 2}}\n\tgo func() { ch <- m }()\n\treturn nil\n}\n",
	"json": "{\"a\": [1, -2.5e3, true, null], \"b\\u00e9\": {\"c\": \"x\\n\"}}\n",
	"c":    "#include <stdio.h>\n#define MAX(a, b) ((a) > (b) ? (a) : (b))\n/* c */\nstatic int main(int argc, char **argv) {\n  struct s *p = (struct s *)argv;\n  for (int i = 0; i < 10; i++) p->x[i] = sizeof(int) * 0xffUL;\n  printf(\"%d\\n\", p->y);\n  return NULL;\n}\n",
	"diff": "diff --git a/x.go b/x.go\nindex 83db48f..bf269f4 100644\n--- a/x.go\n+++ b/x.go\n@@ -1,3 +1,3 @@ func f\n context\n-old line\n+new line\n",
}

// nativeInputs returns the files HIGHLIGHT_CORPUS/LANG/*.src or, without
// that, a sample and broken variants of it.
func nativeInputs(t *testing.T, key string) map[string][]byte {
	inputs := map[string][]byte{}
	if corpus := os.Getenv("HIGHLIGHT_CORPUS"); corpus != "" {
		files, _ := filepath.Glob(filepath.Join(corpus, key, "*.src"))
		for _, f := range files {
			src, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			inputs[f] = src
		}
		return inputs
	}
	s := nativeSamples[key]
	if s == "" {
		t.Fatalf("no sample for %s", key)
	}
	inputs["sample"] = []byte(s)
	for i := range s {
		inputs[fmt.Sprint("cut at ", i)] = []byte(s[:i+1])
		inputs[fmt.Sprint("without ", i)] = []byte(s[:i] + s[i+1:])
		inputs[fmt.Sprint("brace at ", i)] = []byte(s[:i] + "{" + s[i:])
		inputs[fmt.Sprint("quote at ", i)] = []byte(s[:i] + "\"" + s[i:])
		inputs[fmt.Sprint("bad byte at ", i)] = []byte(s[:i] + "\xff" + s[i:])
	}
	return inputs
}

// TestNativeMatchesWasm compares the generated Go parsers with the reference
// implementation.
func TestNativeMatchesWasm(t *testing.T) {
	for id, l := range natives {
		if l == nil {
			continue
		}
		key := catalog[id].Key
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			w := &tsWorker{engine: NewEngine(WithTimeout(0), WithStepBudget(0))}
			defer w.reset()
			inputs := nativeInputs(t, key)
			var bad, size int
			var native, wasm time.Duration
			for f, src := range inputs {
				size += len(src)
				for _, r := range [][2]int{{0, len(src)}, {len(src) / 3, len(src) / 2}} {
					t0 := time.Now()
					got, gotInj, err1 := w.native.highlight(context.Background(), &w.engine.cfg, LanguageID(id), src, r[0], r[1], true)
					t1 := time.Now()
					want, wantInj, err2 := w.highlightWasm(context.Background(), LanguageID(id), src, r[0], r[1], true)
					if r[0] == 0 {
						native += t1.Sub(t0)
						wasm += time.Since(t1)
					}
					if err1 != nil || err2 != nil {
						t.Fatal(f, err1, err2)
					}
					if len(got)+len(want) > 0 && !reflect.DeepEqual(got, want) || len(gotInj)+len(wantInj) > 0 && !reflect.DeepEqual(gotInj, wantInj) {
						if bad++; bad <= 3 {
							for i := range got {
								if i >= len(want) || got[i] != want[i] {
									t.Errorf("%s [%d,%d) span %d of %d/%d: got %v", f, r[0], r[1], i, len(got), len(want), got[i])
									if i < len(want) {
										t.Errorf("want %v", want[i])
									}
									break
								}
							}
						}
					}
				}
			}
			t.Logf("%d of %d differ; %d bytes: native %v, wasm %v", bad, 2*len(inputs), size, native, wasm)
			if bad > 0 {
				t.Fail()
			}
		})
	}
}

func TestNativeLimits(t *testing.T) {
	src := []byte(strings.Repeat(nativeSamples["go"], 200))
	run := func(ctx context.Context, opts ...Option) error {
		w := &tsWorker{engine: NewEngine(opts...)}
		_, _, err := w.native.highlight(ctx, &w.engine.cfg, LangGo, src, 0, len(src), false)
		if err != nil {
			// The worker must remain usable.
			w.engine.cfg.stepBudget, w.engine.cfg.timeout = 0, 0
			if spans, _, err := w.native.highlight(context.Background(), &w.engine.cfg, LangGo, src, 0, len(src), false); err != nil || len(spans) == 0 {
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
