package gen

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestOracle compares generated tables with those of the reference
// generator. GEN_ORACLE names a directory holding, per language, NAME.json
// (the grammar) and NAME.txt (a dump of the reference parser.c).
//
// Parse states are matched by following transitions from the start state,
// because the reference orders states of equal size arbitrarily.
func TestOracle(t *testing.T) {
	dir := os.Getenv("GEN_ORACLE")
	if dir == "" {
		t.Skip("GEN_ORACLE is not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".json")
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			data, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			tb, err := build(data)
			if err != nil {
				t.Fatal(err)
			}
			took := time.Since(start)
			var out strings.Builder
			tb.number().dump(&out)
			want, err := os.ReadFile(strings.TrimSuffix(f, ".json") + ".txt")
			if err != nil {
				t.Fatal(err)
			}
			got, ref := readDump(out.String()), readDump(string(want))
			// How parse states share lexer states depends on their order, so
			// take on the reference's order before comparing those.
			pair := compareDumps(t, got, ref, false)
			if t.Failed() {
				return
			}
			tb.reorder(pair)
			out.Reset()
			tb.number().dump(&out)
			got = readDump(out.String())
			t.Logf("%v, lexer states %d+%d", took.Round(time.Millisecond), len(tb.main.states), len(tb.words.states))
			compareDumps(t, got, ref, true)
		})
	}
}

type dump struct {
	head   []string
	states []map[string]string // symbol -> actions
	lexes  []string
}

func readDump(s string) *dump {
	d := &dump{}
	sc := bufio.NewScanner(strings.NewReader(s))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		l := sc.Text()
		switch {
		case strings.HasPrefix(l, "state "):
			d.states = append(d.states, map[string]string{})
			d.lexes = append(d.lexes, strings.SplitN(l, " ", 3)[2])
		case strings.HasPrefix(l, "t "), strings.HasPrefix(l, "g "):
			p := strings.SplitN(l, " ", 3)
			d.states[len(d.states)-1][p[0]+p[1]] = p[2]
		default:
			d.head = append(d.head, l)
		}
	}
	return d
}

// reorder moves state i to position to[i] and assigns lexer states again.
func (t *tables) reorder(to []int) {
	states := make([]parseState, len(to))
	for i := range states {
		s := t.parse.states[i]
		s.references(func(id int32) int32 { return int32(to[id]) })
		states[to[i]] = s
	}
	t.parse.states = states
	t.main, t.words = buildLexTables(t.parse, t.g, t.lex, t.space, t.relation, t.keywords)
}

// compareDumps returns, for each of our states, the matching reference state.
func compareDumps(t *testing.T, got, want *dump, lexers bool) []int {
	t.Helper()
	bad := 0
	report := func(format string, args ...any) {
		if bad++; bad <= 12 {
			t.Errorf(format, args...)
		}
	}
	for i := range max(len(got.head), len(want.head)) {
		g, w := "-", "-"
		if i < len(got.head) {
			g = got.head[i]
		}
		if i < len(want.head) {
			w = want.head[i]
		}
		if g != w {
			report("table header: got %q, want %q", g, w)
		}
	}
	taken := make([]int, len(want.states))
	if bad > 0 {
		return nil
	}
	pair := make([]int, len(got.states))
	for i := range pair {
		pair[i] = -1
	}
	queue := []int{0, 1}
	taken[0], taken[1] = 1, 1
	pair[0], pair[1] = 0, 1
	link := func(from int, sym, a, b string) {
		var x, y int
		fmt.Sscan(a, &x)
		fmt.Sscan(b, &y)
		if pair[x] < 0 {
			pair[x] = y
			if taken[y]++; taken[y] > 1 {
				report("state %d is split", y)
			}
			queue = append(queue, x)
		} else if pair[x] != y {
			report("state %d %s: goes to %d, which matches %d, not %d", from, sym, x, pair[x], y)
		}
	}
	lexPair := map[string]string{}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		g, w := got.states[id], want.states[pair[id]]
		gl, wl := strings.Fields(got.lexes[id]), strings.Fields(want.lexes[pair[id]])
		if gl[1] != wl[1] {
			report("state %d: external lexer state %s, want %s", id, gl[1], wl[1])
		}
		if m, ok := lexPair[gl[0]]; lexers && ok && m != wl[0] {
			report("state %d: lexer state %s matches %s, not %s", id, gl[0], m, wl[0])
		}
		lexPair[gl[0]] = wl[0]
		var syms []string
		for s := range g {
			syms = append(syms, s)
		}
		for s := range w {
			if _, ok := g[s]; !ok {
				report("state %d (%d): missing %s = %s", id, pair[id], s, w[s])
			}
		}
		slices.Sort(syms)
		for _, s := range syms {
			ws, ok := w[s]
			if !ok {
				report("state %d (%d): extra %s = %s", id, pair[id], s, g[s])
				continue
			}
			if s[0] == 'g' {
				link(id, s, g[s], ws)
				continue
			}
			gf, wf := strings.Fields(g[s]), strings.Fields(ws)
			if len(gf) != len(wf) {
				report("state %d (%d): %s = %s, want %s", id, pair[id], s, g[s], ws)
				continue
			}
			for i := range gf {
				if gf[i][0] == 'S' && wf[i][0] == 'S' && strings.HasSuffix(gf[i], "r") == strings.HasSuffix(wf[i], "r") {
					link(id, s, strings.TrimRight(gf[i][1:], "r"), strings.TrimRight(wf[i][1:], "r"))
				} else if gf[i] != wf[i] {
					report("state %d (%d): %s = %s, want %s", id, pair[id], s, g[s], ws)
				}
			}
		}
	}
	// States that only refer to themselves survive in both generators but
	// cannot be reached; any assignment of them will do.
	for i, free := 0, 0; i < len(pair); i++ {
		if pair[i] < 0 {
			for taken[free] > 0 {
				free++
			}
			pair[i] = free
			taken[free]++
		}
	}
	if bad > 12 {
		t.Errorf("... and %d more differences", bad-12)
	}
	return pair
}
