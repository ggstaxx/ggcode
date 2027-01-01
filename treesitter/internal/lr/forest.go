package lr

import (
	"slices"
	"unsafe"
)

// Error costs, in the units of the reference implementation.
const (
	costRecovery    = 500
	costMissing     = 110
	costSkippedTree = 100
	costSkippedLine = 30
	costSkippedChar = 1
)

type nodeFlags uint16

const (
	isVisible nodeFlags = 1 << iota
	isNamed
	isExtra // may appear anywhere; does not count as a child of its rule
	isMissing
	isKeyword
	fromScanner    // contains a token of the external scanner
	changesScanner // ... that changed the scanner's state
	usesColumn     // depends on the text before it on its line
	unfit          // not to be reused itself, though a node around it may be
	hasFork        // contains one, see update.go
	isKept         // taken from the previous tree in this parse
)

// parseNode is a node of the trees under construction, hidden ones
// included. Nodes are immutable once another node or the stack refers to
// them, so versions of the stack can share them. Packed to 64 bytes (one cache
// line) to avoid split-line loads during parsing and flattening.
type parseNode struct {
	pad, size   span // white space before the node, and the node itself
	first       uint32
	count       uint32 // children are forest.kids[first:first+count]
	cost        uint32
	descendants uint32 // visible nodes below
	prec        int32
	scanner     uint32 // state of the external scanner after this token
	entry       uint32 // state of the external scanner before the node
	reach       uint32 // bytes after the node that it depends on
	need        uint32 // bytes before the node that it depends on; see update.go
	sym         uint16
	state       uint16 // parse state a token was read in, or before the node
	after       uint16 // parse state in which the next token was read, or 0
	leaf        uint16 // symbol of the first token
	production  uint16
	flags       nodeFlags
}

var _ [64]byte = [unsafe.Sizeof(parseNode{})]byte{}
var _ [0]struct{} = [isVisible - 1]struct{}{}

// progress is the number of nodes this one adds to a stack version.
func (n *parseNode) progress() uint32 {
	c := n.descendants
	if n.flags&isVisible != 0 {
		c++
	}
	if n.sym == symErrorRepeat {
		c++
	}
	return c
}

// forest holds all nodes of a parse. Node 0 means "none".
type forest struct {
	lang  *Language
	nodes []parseNode
	kids  []uint32

	scanners   []string // states of the external scanner; 0 is the initial one
	scannerIDs map[string]uint32
}

func (f *forest) reset(l *Language, srcLen int) {
	f.lang = l
	if cap(f.nodes) == 0 {
		want := min(srcLen/3+16, 1<<20)
		f.nodes = make([]parseNode, 0, want)
		f.kids = make([]uint32, 0, want)
	}
	f.nodes = append(f.nodes[:0], parseNode{})
	f.kids = f.kids[:0]
	clear(f.scanners)
	f.scanners = append(f.scanners[:0], "")
	clear(f.scannerIDs)
}

func (f *forest) children(id uint32) []uint32 {
	n := &f.nodes[id]
	return f.kids[n.first:][:n.count]
}

func (f *forest) add(n parseNode) uint32 {
	f.nodes = append(f.nodes, n)
	return uint32(len(f.nodes) - 1)
}

func (f *forest) token(sym uint16, pad, size span, state uint16, flags nodeFlags) uint32 {
	flags |= f.lang.symbolFlags(sym)
	if sym == symEnd {
		flags |= isExtra
	}
	n := parseNode{pad: pad, size: size, sym: sym, leaf: sym, state: state, flags: flags}
	if flags&isMissing != 0 {
		n.cost = costMissing + costRecovery
	}
	return f.add(n)
}

func errorExtent(s span) uint32 {
	return costRecovery + costSkippedChar*s.bytes + costSkippedLine*s.rows
}

// node creates a node over children, which it copies.
func (f *forest) node(sym uint16, children []uint32, production uint16) uint32 {
	first := uint32(len(f.kids))
	f.kids = append(f.kids, children...)
	return f.nodeAt(sym, first, production)
}

// nodeAt creates a node whose children are the end of f.kids from first on.
func (f *forest) nodeAt(sym uint16, first uint32, production uint16) uint32 {
	kids := f.kids[first:]
	nodes := f.nodes
	n := parseNode{
		first:      first,
		count:      uint32(len(kids)),
		sym:        sym,
		production: production,
		flags:      f.lang.symbolFlags(sym),
	}
	isErr := sym >= symErrorRepeat
	aliases := f.lang.productions[production].aliases
	end, read := uint32(0), uint32(0)
	if !isErr && len(aliases) == 0 {
		for i, id := range kids {
			c := &nodes[id]
			if i == 0 {
				n.pad, n.size, n.leaf, n.entry = c.pad, c.size, c.leaf, c.entry
			} else {
				n.size.bytes += c.pad.bytes + c.size.bytes
				n.size.rows += c.pad.rows + c.size.rows
			}
			if c.need > end {
				n.need = max(n.need, needAfter(c.need, end))
			}
			end += c.pad.bytes + c.size.bytes
			read = max(read, end+c.reach)
			n.flags |= c.flags & (fromScanner | changesScanner | usesColumn | hasFork)
			if c.cost != 0 {
				n.cost += c.cost
				if c.sym == symErrorRepeat {
					// This node pays for the same text again below.
					n.cost -= errorExtent(c.size)
				}
			}
			n.prec += c.prec
			n.descendants += c.descendants + uint32(c.flags&isVisible)
		}
		n.reach = read - end
		return f.add(n)
	}
	index := 0
	if len(kids) > 0 {
		n.entry = nodes[kids[0]].entry
	}
	for i, id := range kids {
		c := &nodes[id]
		if i == 0 {
			n.pad, n.size, n.leaf = c.pad, c.size, c.leaf
		} else {
			n.size = n.size.add(c.pad).add(c.size)
		}
		if c.need > end {
			n.need = max(n.need, needAfter(c.need, end))
		}
		end += c.pad.bytes + c.size.bytes
		read = max(read, end+c.reach)
		n.flags |= c.flags & (fromScanner | changesScanner | usesColumn | hasFork)
		n.cost += c.cost
		extra := c.flags&isExtra != 0
		if c.sym == symErrorRepeat {
			// This node pays for the same text again below.
			n.cost -= errorExtent(c.size)
		} else if isErr && !extra && !(c.sym == symError && c.count == 0) {
			if c.flags&isVisible != 0 {
				n.cost += costSkippedTree
			} else if c.count > 0 {
				n.cost += costSkippedTree * f.visibleChildren(id)
			}
		}
		n.prec += c.prec
		n.descendants += c.descendants
		if !extra && index < len(aliases) && aliases[index] != 0 && c.sym != symEnd || c.flags&isVisible != 0 {
			n.descendants++
		}
		if !extra {
			index++
		}
	}
	n.reach = read - end
	if isErr {
		n.cost += errorExtent(n.size)
	}
	return f.add(n)
}

// visibleChildren counts direct visible children looking through hidden nodes.
// Used only during error recovery when computing skipped-tree error cost.
func (f *forest) visibleChildren(id uint32) uint32 {
	var total uint32
	var buf [32]uint32
	todo := append(buf[:0], id)
	for len(todo) > 0 {
		cur := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		n := &f.nodes[cur]
		aliases := f.lang.productions[n.production].aliases
		index := 0
		for _, cid := range f.kids[n.first : n.first+n.count] {
			c := &f.nodes[cid]
			extra := c.flags&isExtra != 0
			if !extra && index < len(aliases) && aliases[index] != 0 && c.sym != symEnd || c.flags&isVisible != 0 {
				total++
			} else if c.count > 0 {
				todo = append(todo, cid)
			}
			if !extra {
				index++
			}
		}
	}
	return total
}

// compare orders trees by shape, as the last resort between two parses.
func (f *forest) compare(a, b uint32) int {
	type pair struct{ a, b uint32 }
	todo := []pair{{a, b}}
	for len(todo) > 0 {
		p := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if p.a == p.b {
			continue
		}
		x, y := &f.nodes[p.a], &f.nodes[p.b]
		switch {
		case x.sym != y.sym:
			if x.sym < y.sym {
				return -1
			}
			return 1
		case x.count != y.count:
			if x.count < y.count {
				return -1
			}
			return 1
		}
		for i := int(x.count) - 1; i >= 0; i-- {
			todo = append(todo, pair{f.kids[int(x.first)+i], f.kids[int(y.first)+i]})
		}
	}
	return 0
}

// equivalent reports whether two trees are interchangeable for the parser.
func (f *forest) equivalent(a, b uint32) bool {
	if a == b {
		return true
	}
	if a == 0 || b == 0 {
		return false
	}
	x, y := &f.nodes[a], &f.nodes[b]
	if x.sym != y.sym {
		return false
	}
	if x.cost > 0 && y.cost > 0 {
		return true
	}
	return x.pad.bytes == y.pad.bytes && x.size.bytes == y.size.bytes && x.count == y.count &&
		(x.flags^y.flags)&isExtra == 0 && x.scanner == y.scanner
}

func (f *forest) sameScannerState(a, b uint32) bool {
	return f.nodes[a].scanner == f.nodes[b].scanner
}

func (f *forest) scannerState(b []byte) uint32 {
	if len(b) == 0 {
		return 0
	}
	id, ok := f.scannerIDs[string(b)]
	if !ok {
		if f.scannerIDs == nil {
			f.scannerIDs = map[string]uint32{}
		}
		s := string(b)
		id = uint32(len(f.scanners))
		f.scanners = append(f.scanners, s)
		f.scannerIDs[s] = id
	}
	return id
}

func (f *forest) lastExternal(id uint32) uint32 {
	if f.nodes[id].flags&fromScanner == 0 {
		return 0
	}
	for f.nodes[id].count > 0 {
		kids := f.children(id)
		for _, kid := range slices.Backward(kids) {
			if f.nodes[kid].flags&fromScanner != 0 {
				id = kid
				break
			}
		}
	}
	return id
}

func (f *forest) isExtra(id uint32) bool { return f.nodes[id].flags&isExtra != 0 }

// withExtra returns the token id marked as extra or not.
func (f *forest) withExtra(id uint32, extra bool) uint32 {
	n := f.nodes[id]
	if n.flags&isExtra != 0 == extra {
		return id
	}
	n.flags ^= isExtra
	return f.add(n)
}
