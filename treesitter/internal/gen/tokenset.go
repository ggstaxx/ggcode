package gen

import (
	"encoding/binary"
	"math/bits"
)

// tokenSpace numbers everything that can be a lookahead: lexed tokens, then
// external tokens, then the two end markers. All sets of one grammar share a
// width, so set operations are plain word loops.
type tokenSpace struct {
	terminals, externals int
	words                int
}

func newTokenSpace(terminals, externals int) tokenSpace {
	return tokenSpace{terminals, externals, (terminals + externals + 2 + 63) / 64}
}

func (t tokenSpace) bit(s symbol) int {
	switch s.kind() {
	case kindTerminal:
		return s.index()
	case kindExternal:
		return t.terminals + s.index()
	case kindEnd:
		return t.terminals + t.externals
	case kindEndOfExtra:
		return t.terminals + t.externals + 1
	}
	panic("gen: non-terminal in a token set")
}

func (t tokenSpace) symbol(bit int) symbol {
	switch {
	case bit < t.terminals:
		return terminal(bit)
	case bit < t.terminals+t.externals:
		return external(bit - t.terminals)
	case bit == t.terminals+t.externals:
		return symEnd
	}
	return symEndOfExtra
}

func (t tokenSpace) size() int       { return t.terminals + t.externals + 2 }
func (t tokenSpace) empty() tokenSet { return make(tokenSet, t.words) }

func (t tokenSpace) of(s symbol) tokenSet {
	set := t.empty()
	set.add(t.bit(s))
	return set
}

// allTerminals is the set of every lexed token.
func (t tokenSpace) allTerminals() tokenSet {
	set := t.empty()
	for i := range t.terminals {
		set.add(i)
	}
	return set
}

type tokenSet []uint64

func (s tokenSet) has(bit int) bool { return s[bit>>6]>>(bit&63)&1 != 0 }
func (s tokenSet) add(bit int)      { s[bit>>6] |= 1 << (bit & 63) }
func (s tokenSet) remove(bit int)   { s[bit>>6] &^= 1 << (bit & 63) }

// union adds o to s and reports whether s grew.
func (s tokenSet) union(o tokenSet) bool {
	var grew uint64
	o = o[:len(s)]
	for i := range s {
		grew |= o[i] &^ s[i]
		s[i] |= o[i]
	}
	return grew != 0
}

func (s tokenSet) intersects(o tokenSet) bool {
	for i := range s {
		if s[i]&o[i] != 0 {
			return true
		}
	}
	return false
}

func (s tokenSet) isEmpty() bool {
	for _, w := range s {
		if w != 0 {
			return false
		}
	}
	return true
}

func (s tokenSet) appendKey(b []byte) []byte {
	for _, w := range s {
		b = binary.LittleEndian.AppendUint64(b, w)
	}
	return b
}

// each visits the members in ascending order.
func (s tokenSet) each(f func(bit int)) {
	for i, w := range s {
		for ; w != 0; w &= w - 1 {
			f(i<<6 + bits.TrailingZeros64(w))
		}
	}
}
