package gen

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"fmt"
	"slices"
	"strings"
)

// writer builds the stream that package lr decodes: unsigned varints, with
// lists and strings preceded by their length.
type writer struct{ b []byte }

func (w *writer) int(v int) {
	if v < 0 {
		panic("gen: negative value in table")
	}
	w.b = binary.AppendUvarint(w.b, uint64(v))
}

func (w *writer) string(s string) {
	w.int(len(s))
	w.b = append(w.b, s...)
}

func (w *writer) ints(v []int) {
	w.int(len(v))
	for _, x := range v {
		w.int(x)
	}
}

// Generate reads a grammar.json file and returns the name of the grammar and
// its tables in the form that lr.Load accepts.
func Generate(grammar []byte) (name string, data []byte, err error) {
	t, err := build(grammar)
	if err != nil {
		return "", nil, err
	}
	raw, err := t.number().encode()
	if err != nil {
		return "", nil, err
	}
	var out bytes.Buffer
	z, err := flate.NewWriter(&out, flate.BestCompression)
	if err != nil {
		return "", nil, err
	}
	z.Write(raw)
	if err := z.Close(); err != nil {
		return "", nil, err
	}
	return t.name, out.Bytes(), nil
}

func (n *numbered) encode() ([]byte, error) {
	w := &writer{}
	w.string(n.name)
	w.int(len(n.symbols))
	for _, s := range n.symbols {
		w.string(strings.TrimRight(s.name, "\x00"))
		w.int(b2i(s.visible) | b2i(s.named)<<1 | b2i(s.supertype)<<2)
		w.int(s.public)
	}
	w.int(len(n.fields))
	for _, f := range n.fields {
		w.string(f)
	}
	w.int(n.tokens)
	w.int(n.word)
	w.int(len(n.infos))
	for _, info := range n.infos {
		w.ints(info.aliases)
		w.int(len(info.fields))
		for _, f := range info.fields {
			w.int(f.child)
			w.int(f.field)
			w.int(b2i(f.inherited))
		}
	}
	if n.parse.maxChild > 255 {
		return nil, fmt.Errorf("a rule has %d children, more than the limit of 255", n.parse.maxChild)
	}
	n.encodeModes(w)
	n.encodeActions(w)
	if err := n.encodeLexers(w); err != nil {
		return nil, err
	}
	return w.b, nil
}

func (n *numbered) encodeModes(w *writer) {
	states := n.parse.states
	reserved := make([]int, len(states))
	sets := [][]int{{}}
	for i := range states {
		var set []int
		states[i].reserved.each(func(bit int) {
			if id, ok := n.ids[n.space.symbol(bit)]; ok {
				set = append(set, id)
			}
		})
		slices.Sort(set)
		id := slices.IndexFunc(sets, func(s []int) bool { return slices.Equal(s, set) })
		if id < 0 {
			id = len(sets)
			sets = append(sets, set)
		}
		reserved[i] = id
	}
	w.int(len(sets))
	for _, s := range sets {
		w.ints(s)
	}

	externals := make([]int, len(n.g.externals))
	for i, e := range n.g.externals {
		s := external(i)
		if e.internal != noSymbol {
			s = e.internal
		}
		externals[i] = n.ids[s]
	}
	w.ints(externals)
	w.int(len(n.parse.extStates))
	for _, set := range n.parse.extStates {
		var valid []int
		set.each(func(bit int) { valid = append(valid, n.space.symbol(bit).index()) })
		w.ints(valid)
	}

	w.int(len(states))
	for i := range states {
		if states[i].term(symEndOfExtra) != nil {
			w.int(0)
		} else {
			w.int(states[i].lex + 1)
		}
	}
	for i := range states {
		w.int(states[i].extLex)
	}
	for _, id := range reserved {
		w.int(id)
	}
}

type tableEntry struct{ sym, val int }

func (n *numbered) encodeActions(w *writer) {
	var cells [][]byte
	ids := map[string]int{}
	tokens := make([][]tableEntry, len(n.parse.states))
	rules := make([][]tableEntry, len(n.parse.states))
	for i := range n.parse.states {
		s := &n.parse.states[i]
		for _, t := range s.terms {
			c := writer{}
			c.int(b2i(t.reusable))
			c.int(len(t.actions))
			for _, a := range t.actions {
				c.int(int(a.kind))
				switch a.kind {
				case actShift:
					c.int(int(a.state))
					c.int(b2i(a.repetition))
				case actReduce:
					c.int(n.ids[a.sym])
					c.int(int(a.count))
					c.int(int(uint32(a.dynamic<<1 ^ a.dynamic>>31)))
					c.int(int(a.production))
				}
			}
			id, ok := ids[string(c.b)]
			if !ok {
				cells = append(cells, c.b)
				id = len(cells)
				ids[string(c.b)] = id
			}
			tokens[i] = append(tokens[i], tableEntry{n.ids[t.sym], id})
		}
		for _, g := range s.gotos {
			to := int(g.state)
			if g.state == gotoExtra {
				to = 0xffff
			}
			rules[i] = append(rules[i], tableEntry{n.ids[g.sym], to})
		}
	}
	w.int(len(cells))
	for _, c := range cells {
		w.b = append(w.b, c...)
	}
	encodeTable(w, tokens)
	encodeTable(w, rules)
}

// encodeTable writes a table by state and symbol. Equal rows are stored
// once. Within a row, symbols are grouped by value, because most tokens of a
// state share a few actions.
func encodeTable(w *writer, states [][]tableEntry) {
	ids := map[string]int{}
	var values []int
	groups := writer{}
	for _, row := range states {
		slices.SortFunc(row, func(a, b tableEntry) int { return a.sym - b.sym })
		key := fmt.Sprint(row)
		if id, ok := ids[key]; ok {
			w.int(len(ids) - id)
			continue
		}
		ids[key] = len(ids)
		w.int(0)
		byValue := map[int][]int{}
		var order []int
		for _, e := range row {
			if byValue[e.val] == nil {
				order = append(order, e.val)
			}
			byValue[e.val] = append(byValue[e.val], e.sym)
		}
		slices.SortStableFunc(order, func(a, b int) int { return len(byValue[a]) - len(byValue[b]) })
		groups.int(len(order))
		for _, v := range order {
			values = append(values, v)
			groups.int(len(byValue[v]))
			last := 0
			for _, sym := range byValue[v] {
				groups.int(sym - last)
				last = sym
			}
		}
	}
	w.ints(values)
	w.b = append(w.b, groups.b...)
}

// notUTF8 stands for a byte that is not part of a valid character.
const notUTF8 = charEnd

// atEnd returns the state to enter at the end of input, or -1.
//
// The reference implementation reads NUL there. Its generated code checks
// for that, except in states with many transitions on single characters,
// where a transition on NUL also applies at the end. The Go grammar relies
// on it: "\x00" ends its last statement.
func (s *lexState) atEnd() int {
	if s.eof >= 0 {
		return s.eof
	}
	ranges, to := 0, -1
	for _, m := range s.moves {
		if m.skip || slices.ContainsFunc(m.chars, func(sp span) bool { return sp.hi-sp.lo > 2 || sp.hi > 1<<16 }) {
			break
		}
		ranges += len(m.chars)
		if m.chars.has(0) {
			to = m.state
		}
	}
	if ranges < 8 {
		return -1
	}
	return to
}

func (n *numbered) encodeLexers(w *writer) error {
	lexers := []*lexTable{&n.main, &n.words}
	// A negated set such as [^a] also matches invalid bytes. As in the
	// reference implementation it does not match NUL.
	open := func(s charSet) bool { return s.has(charEnd-1) && s.has(0) }
	var cuts []int
	for _, l := range lexers {
		for i := range l.states {
			for _, m := range l.states[i].moves {
				for _, sp := range m.chars {
					cuts = append(cuts, int(sp.lo), int(sp.hi))
				}
			}
		}
	}
	cuts = append(cuts, 0, 1, int(notUTF8))
	slices.Sort(cuts)
	cuts = slices.Compact(cuts)

	// The column of a character is where each state goes on it. Characters
	// with equal columns form a class.
	columns := make([][]byte, len(cuts))
	set := func(k, to int) { columns[k] = binary.AppendUvarint(columns[k], uint64(to)) }
	row := make([]int, len(cuts))
	for _, l := range lexers {
		for i := range l.states {
			clear(row)
			for _, m := range l.states[i].moves {
				to := (m.state+1)<<1 | b2i(m.skip)
				for _, sp := range m.chars {
					k, _ := slices.BinarySearch(cuts, int(sp.lo))
					for ; k < len(cuts) && cuts[k] < int(sp.hi); k++ {
						row[k] = to
					}
				}
				if open(m.chars) {
					row[0] = 0
					row[len(cuts)-1] = to
				}
			}
			for k, to := range row {
				set(k, to)
			}
		}
	}
	class := make([]int, len(cuts))
	var first []int // a member of each class
	ids := map[string]int{}
	for k, c := range columns {
		id, ok := ids[string(c)]
		if !ok {
			id = len(first)
			ids[string(c)] = id
			first = append(first, k)
		}
		class[k] = id
	}
	if len(first) > 256 {
		return fmt.Errorf("%d character classes exceed the limit of 256", len(first))
	}
	w.int(len(first))
	w.int(class[len(class)-1])
	var runs [][2]int
	for k := range cuts[:len(cuts)-1] {
		if k == 0 || class[k] != class[k-1] {
			runs = append(runs, [2]int{cuts[k], class[k]})
		}
	}
	w.int(len(runs))
	last := 0
	for _, r := range runs {
		w.int(r[0] - last)
		w.int(r[1])
		last = r[0]
	}

	read := make([]int, len(first)) // position in each class's column
	for _, l := range lexers {
		if len(l.states) >= 1<<15 {
			return fmt.Errorf("%d lexer states exceed the limit of %d", len(l.states), 1<<15-1)
		}
		w.int(len(l.states))
		for i := range l.states {
			s := &l.states[i]
			if s.accept == noSymbol {
				w.int(0)
			} else {
				w.int(n.ids[s.accept] + 1)
			}
			w.int(s.atEnd() + 1)
			for c, k := range first {
				v, size := binary.Uvarint(columns[k][read[c]:])
				read[c] += size
				row[c] = int(v)
			}
			for c := 0; c < len(first); {
				end := c + 1
				for end < len(first) && row[end] == row[c] {
					end++
				}
				w.int(end - c - 1)
				w.int(row[c])
				c = end
			}
		}
	}
	return nil
}
