// Package lr runs the parsers that package gen generates: a table-driven
// lexer, a GLR parser with error recovery, and pattern queries over the
// resulting trees.
//
// It implements the algorithms of the tree-sitter runtime, so that a grammar
// yields the same tree here as there, but not its data structures. Everything
// a parse allocates lives in a few pointer-free slices that the next parse
// reuses, and the finished tree is a single slice in source order.
package lr

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"slices"
	"sync"
	"unicode/utf8"
)

// Symbols that no grammar defines.
const (
	symEnd         = 0
	symErrorRepeat = 0xfffe // an unfinished run of skipped tokens
	symError       = 0xffff
	noToken        = 0xffff // lexer states that accept nothing
)

// stateNone is the lexer state of parse states that end an extra rule: they
// reduce without looking at the next token.
const stateNone = 0xffff

type actionKind uint8

// The order is that of the generator.
const (
	actAccept actionKind = iota
	actShift
	actShiftExtra
	actRecover
	actReduce
)

type action struct {
	kind       actionKind
	repetition bool
	count      uint8
	target     uint16 // state for shifts, symbol for reductions
	production uint16
	dynamic    int16
}

type cell struct {
	first    uint32 // index into Language.actions
	count    uint8
	choices  uint8 // actions other than shifts for repetitions, which are skipped
	reusable bool
}

type tableWord struct {
	bits  uint64
	first uint32 // index into val of the first entry of this word
}

// maxDenseEntries caps the memory of a dense row-deduplicated parse table
// (~2 MiB of uint16s). Grammars within this budget get branchless O(1) lookup;
// giant grammars (e.g. SQL, C++) stay on the compact sparse bitmap table.
const maxDenseEntries = 1 << 20

// table maps (state, sym) -> uint16. Smaller tables use a dense
// row-deduplicated slice with pre-multiplied row offsets for O(1) branchless
// lookup; larger tables fall back to a sparse bitmap per row.
type table struct {
	// Dense representation (nil when using sparse fallback).
	dense  []uint16
	rowOff []uint32 // row index * cols, by state
	base   uint16   // first symbol column in dense
	cols   uint16   // number of columns in dense

	// Sparse representation (nil when dense != nil).
	row   []uint16 // by state; states with equal rows share one
	width int      // bitmap words per row
	words []tableWord
	val   []uint16
}

func (t *table) atSparse(state, sym uint16) uint16 {
	w := t.words[int(t.row[state])*t.width+int(sym>>6)]
	bit := uint64(1) << (sym & 63)
	if w.bits&bit == 0 {
		return 0
	}
	return t.val[int(w.first)+bits.OnesCount64(w.bits&(bit-1))]
}

const (
	nextSkip     = 1 << 15 // the character precedes the token
	nextSelf     = 1 << 14 // asciiNext only: destination loops on itself with selfMask
	nextSelfSkip = 1 << 13 // asciiNext only: selfMask transitions carry nextSkip
	nextStateMask = (1 << 13) - 1
	gotoSelf     = 0xffff
)

// maxASCIIStates caps direct [state*128 + byte] ASCII lexer tables (~1 MiB).
// Must stay <= nextStateMask (8191) so nextSelf/nextSelfSkip fit in uint16.
const maxASCIIStates = 4096

type lexer struct {
	accept    []uint16
	eof       []uint16    // next state plus one at the end of input
	next      []uint16    // by state and character class: next state plus one
	asciiNext []uint16    // direct [state*128 + c] for ASCII when len(accept) <= maxASCIIStates
	selfMask  [][2]uint64 // per-state ASCII self-loop fast-skip bitmask (16B/state)
}

type lexMode struct{ lex, external, reserved uint16 }

type symbolInfo struct {
	name                      string
	visible, named, supertype bool
	public                    uint16
	subtypes                  []uint16 // the nodes that a supertype stands for
}

type fieldEntry struct {
	child     uint8
	field     uint16
	inherited bool
}

type production struct {
	aliases []uint16 // by child; may be shorter than the rule
	fields  []fieldEntry
}

// Language is a loaded grammar. It is immutable and safe for concurrent use.
type Language struct {
	Name string

	symbols     []symbolInfo
	symPublic   []uint16    // symbols[i].public packed for L1-resident flattening
	symFlags    []nodeFlags // isVisible|isNamed for symbols[i]
	fields      []string    // 1-based
	productions []production
	tokens      int // symbols below this are tokens
	word        uint16

	modes    []lexMode
	reserved [][]uint16
	cells    []cell
	actions  []action
	onToken  table // -> cells
	onRule   table // -> state

	classes  int
	ascii    [utf8.RuneSelf]uint16
	page     []uint8  // class block by rune>>8
	blocks   []uint16 // 256 classes each
	badClass uint16   // class of bytes that are not UTF-8
	main     lexer
	keywords lexer

	externalSyms []uint16
	externalSets [][]bool
	newScanner   func() Scanner
}

// Load returns a function that decodes a generated grammar on first use.
func Load(data []byte, newScanner func() Scanner) func() *Language {
	return sync.OnceValue(func() *Language {
		l, err := decode(data)
		if err != nil {
			panic("lr: corrupt grammar: " + err.Error())
		}
		if len(l.externalSyms) > 0 && newScanner == nil {
			panic("lr: grammar " + l.Name + " needs a scanner")
		}
		l.newScanner = newScanner
		return l
	})
}

// reader decodes the generator's output: a compressed stream of unsigned
// varints. See (*numbered).encode in package gen for the layout.
type reader struct {
	b   []byte
	err error
}

func (r *reader) int() int {
	v, n := binary.Uvarint(r.b)
	if n <= 0 || v > 1<<31 {
		r.b, r.err = nil, errors.New("unexpected end of data")
		return 0
	}
	r.b = r.b[n:]
	return int(v)
}

func (r *reader) u16() uint16 { return uint16(r.int()) }

// size reads the length of a list whose elements take at least a byte each.
func (r *reader) size() int {
	n := r.int()
	if n > len(r.b) {
		r.err = errors.New("list too long")
		r.b = nil
		return 0
	}
	return n
}

func (r *reader) string() string {
	n := r.size()
	s := string(r.b[:n])
	r.b = r.b[n:]
	return s
}

func list[T any](r *reader, read func() T) []T {
	out := make([]T, r.size())
	for i := range out {
		out[i] = read()
	}
	return out
}

func decode(data []byte) (*Language, error) {
	raw, err := io.ReadAll(flate.NewReader(bytes.NewReader(data)))
	if err != nil {
		return nil, err
	}
	r := &reader{b: raw}
	l := &Language{Name: r.string()}
	l.symbols = list(r, func() symbolInfo {
		s := symbolInfo{name: r.string()}
		f := r.int()
		s.visible, s.named, s.supertype = f&1 != 0, f&2 != 0, f&4 != 0
		s.public = r.u16()
		if s.supertype {
			s.subtypes = list(r, r.u16)
		}
		return s
	})
	l.symPublic = make([]uint16, len(l.symbols))
	l.symFlags = make([]nodeFlags, len(l.symbols))
	for i := range l.symbols {
		s := &l.symbols[i]
		l.symPublic[i] = s.public
		var sf nodeFlags
		if s.visible {
			sf |= isVisible
		}
		if s.named {
			sf |= isNamed
		}
		l.symFlags[i] = sf
	}
	l.fields = list(r, r.string)
	if len(l.fields) > int(nodeFieldMask) {
		return nil, errors.New("too many fields")
	}
	l.tokens = r.int()
	l.word = r.u16()
	l.productions = list(r, func() production {
		return production{
			aliases: list(r, r.u16),
			fields: list(r, func() fieldEntry {
				e := fieldEntry{child: uint8(r.int()), field: r.u16()}
				e.inherited = r.int() != 0
				return e
			}),
		}
	})

	l.reserved = list(r, func() []uint16 { return list(r, r.u16) })
	l.externalSyms = list(r, r.u16)
	// Some scanners look for a token beyond the last one, which is the first
	// token of the next set when the sets are the rows of a C array.
	n := len(l.externalSyms)
	sets := list(r, func() []int { return list(r, r.int) })
	rows := make([]bool, (len(sets)+1)*n)
	l.externalSets = make([][]bool, len(sets))
	for i, set := range sets {
		for _, j := range set {
			rows[i*n+j] = true
		}
		l.externalSets[i] = rows[i*n : (i+2)*n]
	}
	l.modes = make([]lexMode, r.size())
	for i := range l.modes {
		l.modes[i].lex = r.u16() - 1
	}
	for i := range l.modes {
		l.modes[i].external = r.u16()
	}
	for i := range l.modes {
		l.modes[i].reserved = r.u16()
	}

	l.cells = make([]cell, 1, 256)
	for n := r.size(); n > 0; n-- {
		c := cell{first: uint32(len(l.actions)), reusable: r.int() != 0}
		for k := r.size(); k > 0; k-- {
			a := action{kind: actionKind(r.int())}
			switch a.kind {
			case actShift:
				a.target = r.u16()
				a.repetition = r.int() != 0
			case actReduce:
				a.target = r.u16()
				a.count = uint8(r.int())
				d := r.int()
				a.dynamic = int16(d>>1) ^ -int16(d&1)
				a.production = r.u16()
			}
			l.actions = append(l.actions, a)
			if !a.repetition {
				c.choices++
			}
			c.count++
		}
		l.cells = append(l.cells, c)
	}
	l.onToken = r.table(len(l.modes), len(l.symbols), 0, l.tokens)
	l.onRule = r.table(len(l.modes), len(l.symbols), l.tokens, len(l.symbols))
	l.charClasses(r)
	l.main = r.lexer(l.classes, &l.ascii)
	l.keywords = r.lexer(l.classes, &l.ascii)
	if r.err == nil && len(r.b) > 0 {
		r.err = fmt.Errorf("%d trailing bytes", len(r.b))
	}
	return l, r.err
}

func (r *reader) table(states, symbols, colStart, colEnd int) table {
	rowIdx := make([]uint16, states)
	rows := 0
	for i := range rowIdx {
		if back := r.int(); back == 0 {
			rowIdx[i] = uint16(rows)
			rows++
		} else {
			rowIdx[i] = uint16(rows - back)
		}
	}
	values := list(r, r.u16)
	cols := colEnd - colStart
	if cols > 0 && rows*cols <= maxDenseEntries {
		rowOff := make([]uint32, states)
		for i, ri := range rowIdx {
			rowOff[i] = uint32(ri) * uint32(cols)
		}
		dense := make([]uint16, rows*cols)
		for i := range rows {
			off := i * cols
			for n := r.size(); n > 0; n-- {
				if len(values) == 0 {
					r.err = errors.New("missing table values")
					return table{}
				}
				sym := 0
				for k := r.size(); k > 0; k-- {
					if sym += r.int(); sym < colStart || sym >= colEnd {
						r.err = errors.New("bad table entry")
						return table{}
					}
					dense[off+sym-colStart] = values[0]
				}
				values = values[1:]
			}
		}
		return table{dense: dense, rowOff: rowOff, base: uint16(colStart), cols: uint16(cols)}
	}

	t := table{row: rowIdx, width: (symbols + 63) / 64}
	t.words = make([]tableWord, rows*t.width)
	line := make([]uint16, t.width*64)
	for i := range rows {
		row := t.words[i*t.width:][:t.width]
		for n := r.size(); n > 0; n-- {
			if len(values) == 0 {
				r.err = errors.New("missing table values")
				return t
			}
			sym := 0
			for k := r.size(); k > 0; k-- {
				if sym += r.int(); sym >= symbols {
					r.err = errors.New("bad table entry")
					return t
				}
				line[sym] = values[0]
				row[sym>>6].bits |= 1 << (sym & 63)
			}
			values = values[1:]
		}
		for k := range row {
			row[k].first = uint32(len(t.val))
			for word := row[k].bits; word != 0; word &= word - 1 {
				t.val = append(t.val, line[k<<6|bits.TrailingZeros64(word)])
			}
		}
	}
	return t
}

func (l *Language) charClasses(r *reader) {
	l.classes = r.int()
	l.badClass = r.u16()
	type run struct {
		start rune
		class uint16
	}
	runs := make([]run, r.size())
	at := 0
	for i := range runs {
		at += r.int()
		runs[i] = run{rune(at), r.u16()}
	}
	if len(runs) == 0 || runs[0].start != 0 {
		r.err = errors.New("bad character classes")
		return
	}
	index := map[[256]uint16]uint8{}
	uniform := map[uint16]uint8{}
	l.page = make([]uint8, (utf8.MaxRune+1)>>8)
	k := 0
	var block [256]uint16
	for p := range l.page {
		start := rune(p << 8)
		for k+1 < len(runs) && runs[k+1].start <= start {
			k++
		}
		if p > 0 && (k+1 == len(runs) || runs[k+1].start >= start+256) {
			cls := runs[k].class
			id, ok := uniform[cls]
			if !ok {
				for i := range block {
					block[i] = cls
				}
				id, ok = index[block]
				if !ok {
					id = uint8(len(index))
					index[block] = id
					l.blocks = append(l.blocks, block[:]...)
				}
				uniform[cls] = id
			}
			l.page[p] = id
			continue
		}
		for i := range block {
			c := start | rune(i)
			for k+1 < len(runs) && runs[k+1].start <= c {
				k++
			}
			block[i] = runs[k].class
		}
		if p == 0 {
			copy(l.ascii[:], block[:])
		}
		id, ok := index[block]
		if !ok {
			id = uint8(len(index))
			index[block] = id
			l.blocks = append(l.blocks, block[:]...)
		}
		l.page[p] = id
	}
	if len(index) > 256 {
		r.err = errors.New("too many character class blocks")
	}
}

func (r *reader) lexer(classes int, ascii *[utf8.RuneSelf]uint16) lexer {
	n := r.size()
	x := lexer{
		accept: make([]uint16, n),
		eof:    make([]uint16, n),
		next:   make([]uint16, n*classes),
	}
	for i := range n {
		x.accept[i] = r.u16() - 1
		x.eof[i] = r.u16()
		for c := 0; c < classes; {
			run, to := r.int()+1, r.int()
			v := uint16(to >> 1)
			if to&1 != 0 {
				v |= nextSkip
			}
			for ; run > 0 && c < classes; run-- {
				x.next[i*classes+c] = v
				c++
			}
			if r.err != nil {
				return x
			}
		}
	}
	if n > 0 && n <= maxASCIIStates {
		x.asciiNext = make([]uint16, n*utf8.RuneSelf)
		x.selfMask = make([][2]uint64, n)
		selfFlags := make([]uint16, n)
		for s := range n {
			row := x.next[s*classes : (s+1)*classes]
			dst := x.asciiNext[s*utf8.RuneSelf : (s+1)*utf8.RuneSelf]
			selfNormal := uint16(s + 1)
			selfSkipVal := selfNormal | nextSkip
			var normMask, skipMask [2]uint64
			for c := range utf8.RuneSelf {
				v := row[ascii[c]]
				dst[c] = v
				if c == '\n' {
					continue
				}
				if v == selfNormal {
					normMask[c>>6] |= 1 << (c & 63)
				} else if v == selfSkipVal {
					skipMask[c>>6] |= 1 << (c & 63)
				}
			}
			normCnt := bits.OnesCount64(normMask[0]) + bits.OnesCount64(normMask[1])
			skipCnt := bits.OnesCount64(skipMask[0]) + bits.OnesCount64(skipMask[1])
			if skipCnt > normCnt {
				x.selfMask[s] = skipMask
				selfFlags[s] = nextSelf | nextSelfSkip
			} else if normCnt > 0 {
				x.selfMask[s] = normMask
				selfFlags[s] = nextSelf
			}
		}
		// Tag every transition whose destination state has a self-loop mask so
		// entering an identifier/whitespace/comment/string state immediately
		// fast-scans from byte 1 without a second outer-loop iteration.
		for i, v := range x.asciiNext {
			if target := v & nextStateMask; target != 0 {
				if flag := selfFlags[target-1]; flag != 0 {
					x.asciiNext[i] = v | flag
				}
			}
		}
	}
	return x
}

func (l *Language) class(c rune) uint16 {
	return l.blocks[int(l.page[c>>8])<<8|int(c&0xff)]
}

func (l *Language) cell(state, sym uint16) cell {
	if int(sym) >= l.tokens {
		return cell{}
	}
	if d := l.onToken.dense; d != nil {
		return l.cells[d[l.onToken.rowOff[state]+uint32(sym)]]
	}
	return l.cells[l.onToken.atSparse(state, sym)]
}

func (l *Language) chooseCell(state, lexState, sym uint16) (c cell, from uint16) {
	c, from = l.cell(lexState, sym), lexState
	if lexState != state && !l.mustShift(c) {
		// The first token after a node that was reused, apart from extras.
		return l.cell(state, sym), state
	}
	return c, from
}

func (l *Language) actionsOf(c cell) []action { return l.actions[c.first:][:c.count] }

// mustShift reports whether the only possible action is to shift.
func (l *Language) mustShift(c cell) bool {
	if c.choices != 1 {
		return false
	}
	for _, a := range l.actionsOf(c) {
		if !a.repetition {
			return a.kind == actShift || a.kind == actShiftExtra
		}
	}
	return false
}

// roles returns the alias and the field of a child, given its index without
// extras. outer is the field of the node itself if that is hidden.
func (l *Language) roles(prod, index, outer uint16) (alias, field uint16) {
	p := &l.productions[prod]
	if int(index) < len(p.aliases) {
		alias = p.aliases[index]
	}
	for i := range p.fields {
		if e := &p.fields[i]; uint16(e.child) == index && !e.inherited {
			return alias, e.field
		}
	}
	return alias, outer
}

// next returns the state after sym in state, or 0.
func (l *Language) next(state, sym uint16) uint16 {
	switch {
	case sym >= symErrorRepeat:
		return 0
	case int(sym) < l.tokens:
		c := l.cell(state, sym)
		if c.count == 0 {
			return 0
		}
		switch a := &l.actions[c.first+uint32(c.count)-1]; a.kind {
		case actShift:
			return a.target
		case actShiftExtra:
			return state
		}
		return 0
	}
	var to uint16
	if d := l.onRule.dense; d != nil {
		col := sym - l.onRule.base
		if col < l.onRule.cols {
			to = d[l.onRule.rowOff[state]+uint32(col)]
		}
	} else {
		to = l.onRule.atSparse(state, sym)
	}
	if to == gotoSelf {
		return state
	}
	return to
}

func (l *Language) isReserved(state, sym uint16) bool {
	_, ok := slices.BinarySearch(l.reserved[l.modes[state].reserved], sym)
	return ok
}

func (l *Language) symbolFlags(sym uint16) nodeFlags {
	switch sym {
	case symError:
		return isVisible | isNamed
	case symErrorRepeat:
		return 0
	}
	return l.symFlags[sym]
}

func (l *Language) visibleNamed(sym uint16) (visible, named bool) {
	switch sym {
	case symError:
		return true, true
	case symErrorRepeat:
		return false, false
	}
	s := &l.symbols[sym]
	return s.visible, s.named
}
