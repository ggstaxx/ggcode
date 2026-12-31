package lr_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/golang"
	"github.com/ggstaxx/ggcode/treesitter/internal/grammars/jsonlang"
	"github.com/ggstaxx/ggcode/treesitter/internal/lr"
)

func matches(t *testing.T, l *lr.Language, query, src string, from, to int) []string {
	t.Helper()
	q, err := lr.NewQuery(l, query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	var p lr.Parser
	var tree lr.Tree
	if err := p.Parse(l, src, &tree); err != nil {
		t.Fatal(err)
	}
	var out []string
	var m lr.Matcher
	err = m.Run(q, &tree, from, to, nil, nil, func(pattern int, _ uint32, caps []lr.Capture) error {
		s := fmt.Sprint(pattern)
		for _, c := range caps {
			n := tree.Nodes[c.Node]
			s += fmt.Sprintf(" %s=%s", q.Captures[c.ID], src[n.Start:n.End])
		}
		out = append(out, s)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestQuery(t *testing.T) {
	const src = `[1, "a", 2, {"k": 3, "l": [4]}]`
	for _, c := range []struct {
		query string
		want  []string
	}{
		{`(number) @n`, []string{"0 n=1", "0 n=2", "0 n=3", "0 n=4"}},
		{`(pair key: (_) @k value: (number) @v)`, []string{`0 k="k" v=3`}},
		{`(pair value: [(number) (array)] @v)`, []string{"0 v=3", "0 v=[4]"}},
		{`"[" @open "," @comma`, []string{"0 open=[", "1 comma=,", "1 comma=,", "1 comma=,", "1 comma=,", "0 open=["}},
		{`(document (array . (_) @first))`, []string{"0 first=1"}},
		{`(document (array (_) @last .))`, []string{`0 last={"k": 3, "l": [4]}`}},
		{`(document (array (number)+ @n))`, []string{"0 n=1 n=2"}},
		{`(document (array (null)? @no (string) @s))`, []string{`0 s="a"`}},
		{`(document (array (number) @a . (string) @b))`, []string{`0 a=1 b="a"`}},
		{`((number) @a . (string) @b)`, []string{`0 a=1 b="a"`}},
		{`(pair !value) @p`, nil},
		{`(_ (number) @n) @parent`, []string{
			"0 parent=" + src + " n=1", "0 parent=" + src + " n=2", `0 parent="k": 3 n=3`, "0 parent=[4] n=4"}},
	} {
		if got := matches(t, jsonlang.Language(), c.query, src, 0, len(src)); !slices.Equal(got, c.want) {
			t.Errorf("%s\n got %q\nwant %q", c.query, got, c.want)
		}
	}
	if got := matches(t, jsonlang.Language(), `(number) @n`, src, 9, 20); !slices.Equal(got, []string{"0 n=2", "0 n=3"}) {
		t.Errorf("range: got %q", got)
	}
}

func TestQueryErrors(t *testing.T) {
	for query, offset := range map[string]int{
		`(pair`: 5, `[(number)`: 9, `"[`: 2, `((null) (#eq? @x "a"))`: 15,
	} {
		_, err := lr.NewQuery(jsonlang.Language(), query)
		if e, ok := err.(*lr.QueryError); !ok || e.Offset != offset {
			t.Errorf("%s: got %v, want an error at %d", query, err, offset)
		}
	}
	// What the grammar does not have matches nothing.
	q, err := lr.NewQuery(jsonlang.Language(), `[(nonsense) (null)] @a (pair nope: (_)) @b`)
	if err != nil || !slices.Equal(q.Unknown, []string{"nonsense", "nope:"}) {
		t.Errorf("got %v, %v", q, err)
	}
	if got := matches(t, jsonlang.Language(), `[(nonsense) (number)] @a (pair nope: (_)) @b (array (nonsense)) @c`, `[1, {"a": 2}]`, 0, 13); !slices.Equal(got, []string{"0 a=1", "0 a=2"}) {
		t.Errorf("unknown nodes: got %q", got)
	}
}

// Deeply nested and highly repetitive input must not overflow any stack.
func TestDepth(t *testing.T) {
	const n = 100_000
	var p lr.Parser
	var tree lr.Tree
	for _, src := range []string{
		strings.Repeat("[", n) + strings.Repeat("]", n),
		"[" + strings.Repeat("1,", n) + "1]",
	} {
		if err := p.Parse(jsonlang.Language(), src, &tree); err != nil {
			t.Fatal(err)
		}
		if len(tree.Nodes) < 2*n || int(tree.Nodes[0].Next) != len(tree.Nodes) {
			t.Errorf("%d nodes, root ends at %d", len(tree.Nodes), tree.Nodes[0].Next)
		}
	}
}

func TestUpdateAbortReturnsNilSegmentsAndRecovers(t *testing.T) {
	t.Parallel()
	lang := golang.Language()
	src1 := "package p\nfunc a() int { return 1 }\nfunc b() int { return 2 }\n"
	src2 := "package p\nfunc a() int { return 1 }\nfunc b() int { return 3 }\n"
	var p lr.Parser
	var t0, t1, want lr.Tree
	if err := p.Parse(lang, src1, &t0); err != nil {
		t.Fatal(err)
	}
	// First successful incremental update produces non-empty reused segments.
	segs, err := p.Update(lang, src2, &t0, &t1)
	if err != nil || len(segs) == 0 {
		t.Fatalf("expected reused segments, got segs=%d err=%v", len(segs), err)
	}
	t0, t1 = t1, t0

	// Aborted update must return nil segments and leave previous state usable.
	abort := errors.New("abort")
	p.Check = func(int) error { return abort }
	if segs, err := p.Update(lang, src1, &t0, &t1); !errors.Is(err, abort) || segs != nil {
		t.Fatalf("aborted Update = (%v, %v), want (nil, abort)", segs, err)
	}
	p.Check = nil
	if _, err := p.Update(lang, src1, &t0, &t1); err != nil {
		t.Fatalf("Update after abort: %v", err)
	}
	var full lr.Parser
	if err := full.Parse(lang, src1, &want); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(t1.Nodes, want.Nodes) {
		t.Fatal("tree after aborted Update differs from full Parse")
	}
}

func FuzzParse(f *testing.F) {
	f.Add("package p\nfunc f() { x := []int{1, 2}; }\n")
	f.Add("\ufeffpackage p // \xff\x00")
	f.Fuzz(func(t *testing.T, src string) {
		var p lr.Parser
		var tree lr.Tree
		if err := p.Parse(golang.Language(), src, &tree); err != nil {
			t.Fatal(err)
		}
		for i, n := range tree.Nodes {
			if n.Start > n.End || int(n.End) > len(src) || int(n.Next) <= i || int(n.Next) > len(tree.Nodes) {
				t.Fatalf("node %d is %+v", i, n)
			}
			for c := uint32(i) + 1; c < n.Next; c = tree.Nodes[c].Next {
				if tree.Nodes[c].Start < n.Start || tree.Nodes[c].End > n.End {
					t.Fatalf("child %d of node %d sticks out", c, i)
				}
			}
		}
	})
}
