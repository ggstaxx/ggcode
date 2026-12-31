package gen

import (
	"cmp"
	"encoding/binary"
	"slices"
	"unicode"
)

// span is a half-open range of code points.
type span struct{ lo, hi uint32 }

const charEnd = unicode.MaxRune + 1

// charSet is a sorted list of disjoint, non-adjacent spans.
type charSet []span

func oneChar(r rune) charSet { return charSet{{uint32(r), uint32(r) + 1}} }

// normalize sorts and joins arbitrary spans.
func normalize(spans []span) charSet {
	slices.SortFunc(spans, func(a, b span) int { return cmp.Compare(a.lo, b.lo) })
	var out charSet
	for _, s := range spans {
		if s.lo >= s.hi {
			continue
		}
		if n := len(out); n > 0 && s.lo <= out[n-1].hi {
			out[n-1].hi = max(out[n-1].hi, s.hi)
		} else {
			out = append(out, s)
		}
	}
	return out
}

func (c charSet) union(o charSet) charSet {
	switch {
	case len(c) == 0:
		return slices.Clone(o)
	case len(o) == 0:
		return c
	}
	out := make(charSet, 0, len(c)+len(o))
	for i, j := 0, 0; i < len(c) || j < len(o); {
		var s span
		if j == len(o) || i < len(c) && c[i].lo <= o[j].lo {
			s = c[i]
			i++
		} else {
			s = o[j]
			j++
		}
		if n := len(out); n > 0 && s.lo <= out[n-1].hi {
			out[n-1].hi = max(out[n-1].hi, s.hi)
		} else {
			out = append(out, s)
		}
	}
	return out
}

func (c charSet) negate() charSet {
	var out charSet
	at := uint32(0)
	for _, s := range c {
		if at < s.lo {
			out = append(out, span{at, s.lo})
		}
		at = s.hi
	}
	if at < charEnd {
		out = append(out, span{at, charEnd})
	}
	return out
}

// partition splits two sets into what only c has, what both have, and what
// only o has.
func (c charSet) partition(o charSet) (left, both, right charSet) {
	add := func(to *charSet, lo, hi uint32) {
		if lo >= hi {
			return
		}
		if n := len(*to); n > 0 && (*to)[n-1].hi == lo {
			(*to)[n-1].hi = hi
			return
		}
		*to = append(*to, span{lo, hi})
	}
	i, j := 0, 0
	var at uint32
	for i < len(c) && j < len(o) {
		a, b := c[i], o[j]
		a.lo, b.lo = max(a.lo, at), max(b.lo, at)
		switch {
		case a.hi <= b.lo:
			add(&left, a.lo, a.hi)
			i++
		case b.hi <= a.lo:
			add(&right, b.lo, b.hi)
			j++
		default:
			lo, hi := max(a.lo, b.lo), min(a.hi, b.hi)
			add(&left, a.lo, lo)
			add(&right, b.lo, lo)
			add(&both, lo, hi)
			at = hi
			if a.hi == hi {
				i++
			}
			if b.hi == hi {
				j++
			}
		}
	}
	for ; i < len(c); i++ {
		add(&left, max(c[i].lo, at), c[i].hi)
	}
	for ; j < len(o); j++ {
		add(&right, max(o[j].lo, at), o[j].hi)
	}
	return left, both, right
}

func (c charSet) intersects(o charSet) bool {
	for i, j := 0, 0; i < len(c) && j < len(o); {
		switch {
		case c[i].hi <= o[j].lo:
			i++
		case o[j].hi <= c[i].lo:
			j++
		default:
			return true
		}
	}
	return false
}

func (c charSet) has(r rune) bool {
	_, ok := slices.BinarySearchFunc(c, uint32(r), func(s span, v uint32) int {
		switch {
		case s.hi <= v:
			return -1
		case s.lo > v:
			return 1
		}
		return 0
	})
	return ok
}

func (c charSet) size() (n int) {
	for _, s := range c {
		n += int(s.hi - s.lo)
	}
	return n
}

// compare orders sets by size first, so that a lexer state tries its
// single-character transitions before its large ones.
func (c charSet) compare(o charSet) int {
	if d := cmp.Compare(c.size(), o.size()); d != 0 {
		return d
	}
	for i := range min(len(c), len(o)) {
		if d := cmp.Compare(c[i].hi-c[i].lo, o[i].hi-o[i].lo); d != 0 {
			return d
		}
		if d := cmp.Compare(c[i].lo, o[i].lo); d != 0 {
			return d
		}
	}
	return 0
}

func (c charSet) appendKey(b []byte) []byte {
	b = binary.AppendUvarint(b, uint64(len(c)))
	for _, s := range c {
		b = binary.AppendUvarint(b, uint64(s.lo))
		b = binary.AppendUvarint(b, uint64(s.hi))
	}
	return b
}
