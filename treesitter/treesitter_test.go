package treesitter_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ggstaxx/ggcode/syntax"
	"github.com/ggstaxx/ggcode/treesitter"
)

func TestLanguagesHighlight(t *testing.T) {
	t.Parallel()
	eng := treesitter.NewEngine(treesitter.WithWorkers(2))
	t.Cleanup(func() { _ = eng.Close() })

	samples := []struct {
		lang      string
		code      string
		wantToken syntax.Token
		wantText  string
	}{
		{"go", "package main\n// hi\nfunc add(a, b int) int { return a + b }\n", syntax.TokenKeyword, "func"},
		{"rust", "fn main() {\n    let x: i32 = 42;\n    println!(\"hi\");\n}\n", syntax.TokenKeyword, "fn"},
		{"python", "def greet(name: str) -> str:\n    # say hello\n    return f'hi {name}'\n", syntax.TokenKeyword, "def"},
		{"javascript", "const add = (a, b) => a + b;\nconsole.log('ok');\n", syntax.TokenKeyword, "const"},
		{"typescript", "export interface User { id: number; name: string }\nconst u: User = { id: 1, name: 'a' };\n", syntax.TokenKeyword, "interface"},
		{"tsx", "export function App() { return <div className=\"box\">hi</div>; }\n", syntax.TokenKeyword, "function"},
		{"json", "{\"name\": \"ggcode\", \"count\": 42, \"ok\": true}\n", syntax.TokenNumber, "42"},
		{"yaml", "# config\nname: ggcode\nworkers: 4\nenabled: true\n", syntax.TokenComment, "# config"},
		{"toml", "[package]\nname = \"ggcode\"\nversion = \"0.1.0\"\nedition = 2024\n", syntax.TokenString, "\"ggcode\""},
		{"sql", "-- users query\nSELECT id, name FROM users WHERE active = TRUE LIMIT 10;\n", syntax.TokenKeyword, "SELECT"},
		{"bash", "#!/usr/bin/env bash\nfor f in *.go; do echo \"$f\"; done\n", syntax.TokenKeyword, "for"},
		{"css", "body .card { color: #ff00aa; margin: 12px; }\n", syntax.TokenProperty, "color"},
		{"html", "<!doctype html>\n<div class=\"hero\">Hello</div>\n", syntax.TokenTag, "div"},
		{"c", "#include <stdio.h>\nint main(void) { return 0; }\n", syntax.TokenKeyword, "return"},
		{"cpp", "template<typename T>\nclass Box { public: T value; };\n", syntax.TokenKeyword, "class"},
		{"markdown", "# Title\n\nSome **bold** and `code`.\n", syntax.TokenHeading, "Title"},
		{"diff", "--- a/file.go\n+++ b/file.go\n@@ -1 +1 @@\n-old\n+new\n", syntax.TokenDiffAdd, "new"},
	}

	for _, tc := range samples {
		t.Run(tc.lang, func(t *testing.T) {
			spans, err := eng.Highlight(tc.lang, tc.code)
			if err != nil {
				t.Fatalf("Highlight(%s): %v", tc.lang, err)
			}
			if len(spans) == 0 {
				t.Fatalf("Highlight(%s) produced 0 spans", tc.lang)
			}
			prevEnd := 0
			found := false
			for _, s := range spans {
				if s.Start < prevEnd || s.Start >= s.End || s.End > len(tc.code) {
					t.Fatalf("invalid span %+v (prevEnd=%d, len=%d)", s, prevEnd, len(tc.code))
				}
				prevEnd = s.End
				if s.Token == tc.wantToken && strings.Contains(tc.code[s.Start:s.End], strings.TrimSpace(tc.wantText)) {
					found = true
				}
			}
			if !found {
				var dbg []string
				for _, s := range spans {
					dbg = append(dbg, s.Token.String()+":"+tc.code[s.Start:s.End])
				}
				t.Errorf("Highlight(%s) did not tag %q as %v; spans=%v", tc.lang, tc.wantText, tc.wantToken, dbg)
			}
		})
	}

	langs := treesitter.Languages()
	if len(langs) != 17 || !slices.IsSorted(langs) {
		t.Fatalf("Languages() returned %d (%v), want 17 core languages in order", len(langs), langs)
	}
	for _, s := range samples {
		if !slices.Contains(langs, s.lang) {
			t.Errorf("Languages() has no %s", s.lang)
		}
	}

	// Core treesitter must not include Helix-only languages without opting in.
	if _, ok := treesitter.Lookup(syntax.DocumentSpec{Language: "ruby"}); ok {
		t.Error("core Lookup unexpectedly resolved Helix-only language ruby")
	}
}

func TestLookupAliasesPathsAndShebangs(t *testing.T) {
	t.Parallel()
	cases := []struct {
		spec syntax.DocumentSpec
		want string
	}{
		{syntax.DocumentSpec{Language: "golang"}, "go"},
		{syntax.DocumentSpec{Language: "C++"}, "cpp"},
		{syntax.DocumentSpec{Language: "postgres"}, "sql"},
		{syntax.DocumentSpec{Path: "Cargo.lock"}, "toml"},
		{syntax.DocumentSpec{Path: "src/app/widget.tsx"}, "tsx"},
		{syntax.DocumentSpec{Path: "db/schema.sql"}, "sql"},
		{syntax.DocumentSpec{Path: "include/foo.hpp"}, "cpp"},
		{syntax.DocumentSpec{Path: "include/foo.h"}, "c"},
		{syntax.DocumentSpec{Path: ".zshrc"}, "bash"},
		{syntax.DocumentSpec{FirstLine: "#!/usr/bin/env python3"}, "python"},
		{syntax.DocumentSpec{FirstLine: "#!/bin/bash -eu"}, "bash"},
		{syntax.DocumentSpec{FirstLine: "#!/usr/bin/env -S node"}, "javascript"},
	}
	for _, tc := range cases {
		cfg, ok := treesitter.Lookup(tc.spec)
		if !ok || cfg.Key != tc.want {
			t.Errorf("Lookup(%+v) = (%q, %v), want %q", tc.spec, cfg.Key, ok, tc.want)
		}
	}
	if _, ok := treesitter.Lookup(syntax.DocumentSpec{Language: "nonexistent-lang"}); ok {
		t.Error("expected unknown language to fail Lookup")
	}
}

func TestLanguageInjections(t *testing.T) {
	t.Parallel()
	eng := treesitter.NewEngine(treesitter.WithWorkers(2))
	t.Cleanup(func() { _ = eng.Close() })

	t.Run("markdown fenced go", func(t *testing.T) {
		md := "# Demo\n\nUse `inline` and **strong**.\n\n```go\nfunc main() { return }\n```\n"
		spans, err := eng.Highlight("markdown", md)
		if err != nil {
			t.Fatalf("markdown highlight: %v", err)
		}
		foundGoKeyword := false
		for _, s := range spans {
			if s.Token == syntax.TokenKeyword && md[s.Start:s.End] == "func" {
				foundGoKeyword = true
			}
		}
		if !foundGoKeyword {
			t.Fatalf("expected injected Go 'func' keyword inside markdown fence; got %+v", spans)
		}
	})

	t.Run("html script and style", func(t *testing.T) {
		doc := "<html><style>body { color: red; }</style><script>const x = 42;</script></html>"
		spans, err := eng.Highlight("html", doc)
		if err != nil {
			t.Fatalf("html highlight: %v", err)
		}
		var hasJSKw, hasCSSProp bool
		for _, s := range spans {
			txt := doc[s.Start:s.End]
			if s.Token == syntax.TokenKeyword && txt == "const" {
				hasJSKw = true
			}
			if s.Token == syntax.TokenProperty && txt == "color" {
				hasCSSProp = true
			}
		}
		if !hasJSKw || !hasCSSProp {
			t.Fatalf("expected injected JS keyword (%v) and CSS property (%v); spans=%+v", hasJSKw, hasCSSProp, spans)
		}
	})
}

func TestStepBudgetTimeoutCancelAndCloseRace(t *testing.T) {
	t.Parallel()
	eng := treesitter.NewEngine(
		treesitter.WithWorkers(1),
		treesitter.WithStepBudget(20_000),
		treesitter.WithTimeout(5*time.Second),
	)
	t.Cleanup(func() { _ = eng.Close() })

	huge := strings.Repeat("func f() { return }\n", 2000)
	if _, err := eng.Highlight("go", huge); !errors.Is(err, treesitter.ErrStepLimit) {
		t.Fatalf("expected ErrStepLimit, got %v", err)
	}

	engTimeout := treesitter.NewEngine(
		treesitter.WithWorkers(1),
		treesitter.WithStepBudget(0),
		treesitter.WithTimeout(3*time.Millisecond),
	)
	t.Cleanup(func() { _ = engTimeout.Close() })
	massive := strings.Repeat("SELECT a, b, c FROM users WHERE id = 1 AND name = 'x';\n", 15000)
	if _, err := engTimeout.Highlight("sql", massive); !errors.Is(err, treesitter.ErrTimeout) {
		t.Fatalf("expected ErrTimeout on massive SQL input, got %v", err)
	}

	// Context cancellation wakes parse cleanly and worker recovers for next call.
	engCancel := treesitter.NewEngine(
		treesitter.WithWorkers(1),
		treesitter.WithStepBudget(0),
		treesitter.WithTimeout(5*time.Second),
	)
	t.Cleanup(func() { _ = engCancel.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Millisecond)
	defer cancel()
	if _, err := engCancel.HighlightContext(ctx, "sql", massive, 0, len(massive)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
	spans, err := engCancel.Highlight("json", `{"ok": true}`)
	if err != nil || len(spans) == 0 {
		t.Fatalf("worker failed to recover after cancel: err=%v spans=%+v", err, spans)
	}

	// Close while waiters are blocked on workers=1 must never deadlock.
	engClose := treesitter.NewEngine(treesitter.WithWorkers(1), treesitter.WithTimeout(5*time.Second))
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			_, _ = engClose.Highlight("sql", massive)
		})
	}
	time.Sleep(5 * time.Millisecond)
	_ = engClose.Close()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Engine.Close deadlocked with waiting goroutines")
	}
}

func TestConcurrentHighlightingRace(t *testing.T) {
	t.Parallel()
	eng := treesitter.NewEngine(treesitter.WithWorkers(2))
	t.Cleanup(func() { _ = eng.Close() })

	jobs := []struct{ lang, src string }{
		{"go", "package p\nfunc f() int { return 1 }\n"},
		{"sql", "SELECT * FROM items WHERE price > 10;\n"},
		{"toml", "[server]\nport = 8080\n"},
		{"cpp", "int main() { return 0; }\n"},
		{"rust", "pub fn f() -> u32 { 7 }\n"},
		{"python", "def f(x): return x * 2\n"},
	}

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 6 {
				j := jobs[(id+i)%len(jobs)]
				lang, ok := eng.Resolve(syntax.DocumentSpec{Language: j.lang})
				if !ok {
					t.Errorf("Resolve(%s) failed", j.lang)
					return
				}
				sess := lang.Open()
				hl, err := sess.Update(context.Background(), syntax.String(j.src), nil)
				_ = sess.Close()
				if err != nil || hl == nil || len(hl.Spans(nil, 0, len(j.src))) == 0 {
					t.Errorf("concurrent Session.Update(%s): err=%v hl=%v", j.lang, err, hl)
					return
				}
			}
		}(g)
	}
	wg.Wait()
}
