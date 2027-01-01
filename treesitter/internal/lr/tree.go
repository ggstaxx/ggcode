package lr

import (
	"slices"
	"unsafe"

	"github.com/ggstaxx/ggcode/treesitter/internal/shift16"
)

// Node is a visible syntax node, packed to 16 bytes (four per 64-byte cache
// line) so {Start, End, Next, Symbol|meta} fits in one 128-bit SIMD register.
type Node struct {
	Start, End uint32 // byte offsets
	Next       uint32 // index of the first node after this one's descendants
	Symbol     uint16
	meta       uint16 // low 13 bits: 1-based field (0..8191); high 3 bits: NodeFlags
}

var _ [16]byte = [unsafe.Sizeof(Node{})]byte{}

const (
	nodeFieldMask  uint16 = 0x1fff
	nodeFlagsShift        = 13
)

// Field returns the 1-based field index, or 0 if none.
func (n Node) Field() uint16 { return n.meta & nodeFieldMask }

// Flags returns the node's visibility and error-recovery flags.
func (n Node) Flags() NodeFlags { return NodeFlags(n.meta >> nodeFlagsShift) }

type NodeFlags uint8

const (
	Named   NodeFlags = 1 << iota
	Extra             // a node allowed anywhere, such as a comment
	Missing           // inserted by error recovery; empty
)

// SymbolError is the symbol of nodes that hold unparsable text.
const SymbolError = symError

// Tree is a syntax tree without its hidden nodes, in source order: the
// first child of node i is i+1 if that is before Nodes[i].Next, and the next
// sibling of a child c is Nodes[c].Next.
type Tree struct {
	Nodes []Node
}

// Renamed calls yield for every visible symbol that has another name than the
// nodes made from it.
func (l *Language) Renamed(yield func(name, node string, named bool)) {
	for _, s := range l.symbols {
		if p := l.symbols[s.public]; s.visible && s.name != p.name {
			yield(s.name, p.name, s.named)
		}
	}
}

// SymbolName returns the name of a node's symbol.
func (l *Language) SymbolName(sym uint16) string {
	if sym == symError {
		return "ERROR"
	}
	return l.symbols[sym].name
}

// FieldName returns the name of a field.
func (l *Language) FieldName(f uint16) string { return l.fields[f-1] }

// flattener turns the parser's tree into a Tree.
type flattener struct {
	stack []flatFrame

	// What is in the previous tree is copied from there.
	old      *Tree
	kept     []keptNode // in source order
	limit    uint32     // later nodes are not in the previous tree
	segments []Segment
}

type flatFrame struct {
	node  uint32 // in the forest
	out   int32  // in the tree, or -1 for hidden nodes
	child uint32
	index uint16 // child, not counting extras
	field uint16 // of hidden nodes, for their children
	pos   uint32
}

// Compile-time check that (isNamed, isExtra, isMissing) == (Named, Extra, Missing) << 1
// so flattener can convert nodeFlags to NodeFlags without branches.
var _ [0]struct{} = [isNamed>>1 ^ nodeFlags(Named)]struct{}{}
var _ [0]struct{} = [isExtra>>1 ^ nodeFlags(Extra)]struct{}{}
var _ [0]struct{} = [isMissing>>1 ^ nodeFlags(Missing)]struct{}{}

func (w *flattener) run(f *forest, root uint32, t *Tree) {
	nodes := f.nodes
	kids := f.kids
	symPublic := f.lang.symPublic
	symFlags := f.lang.symFlags
	prods := f.lang.productions

	rn := &nodes[root]
	if need := int(rn.descendants) + 1; cap(t.Nodes) < need {
		t.Nodes = make([]Node, 0, need)
	}
	outNodes := t.Nodes[:0]
	stack := w.stack[:0]
	w.segments = w.segments[:0]

	// Emit root node.
	{
		pos := rn.pad.bytes
		out := int32(-1)
		if rn.flags&isVisible != 0 {
			out = 0
			sym := rn.sym
			if sym != symError {
				sym = symPublic[sym]
			}
			flags := uint16(rn.flags>>1) & 0x7
			outNodes = append(outNodes, Node{
				Start:  pos,
				End:    pos + rn.size.bytes,
				Next:   1,
				Symbol: sym,
				meta:   flags << nodeFlagsShift,
			})
		}
		if rn.count > 0 {
			stack = append(stack, flatFrame{node: root, out: out, pos: pos})
		}
	}

	hasOld := w.old != nil
	limit := w.limit

	for len(stack) > 0 {
		top := &stack[len(stack)-1]
		n := &nodes[top.node]
		count := n.count
		if top.child == count {
			if top.out >= 0 {
				outNodes[top.out].Next = uint32(len(outNodes))
			}
			stack = stack[:len(stack)-1]
			continue
		}

		first := n.first
		prod := &prods[n.production]
		aliases := prod.aliases
		fields := prod.fields
		hasRoles := len(aliases) > 0 || len(fields) > 0

		for top.child < count {
			id := kids[first+top.child]
			c := &nodes[id]
			pos := top.pos
			if top.child > 0 {
				pos += c.pad.bytes
			}
			top.pos = pos + c.size.bytes
			top.child++

			var alias, field uint16
			if c.flags&isExtra == 0 {
				idx := top.index
				top.index = idx + 1
				field = top.field
				if hasRoles {
					if int(idx) < len(aliases) {
						alias = aliases[idx]
					}
					for i := range fields {
						if e := &fields[i]; uint16(e.child) == idx && !e.inherited {
							field = e.field
							break
						}
					}
				}
			}

			if hasOld && id < limit && c.flags&isKept != 0 {
				t.Nodes = outNodes
				if w.copy(c, id, alias, field, pos, t) {
					outNodes = t.Nodes
					continue
				}
			}

			out := int32(-1)
			childField := field
			if alias != 0 || c.flags&isVisible != 0 {
				out = int32(len(outNodes))
				flags := uint16(c.flags>>1) & 0x7
				var sym uint16
				if alias != 0 {
					sym = alias
					if symFlags[alias]&isNamed != 0 {
						flags |= uint16(Named)
					} else {
						flags &^= uint16(Named)
					}
				} else if c.sym != symError {
					sym = symPublic[c.sym]
				} else {
					sym = symError
				}
				outNodes = append(outNodes, Node{
					Start:  pos,
					End:    pos + c.size.bytes,
					Next:   uint32(out) + 1,
					Symbol: sym,
					meta:   (field & nodeFieldMask) | flags<<nodeFlagsShift,
				})
				childField = 0
			}
			if c.count > 0 {
				stack = append(stack, flatFrame{node: id, out: out, field: childField, pos: pos})
				break
			}
		}
	}

	t.Nodes = outNodes
	w.stack = stack
}

// copy takes the nodes of id from the previous tree.
func (w *flattener) copy(n *parseNode, id uint32, alias, field uint16, pos uint32, t *Tree) bool {
	for i := range w.kept {
		k := &w.kept[i]
		if k.id != id {
			continue // it was on the stack but did not make it into the tree
		}
		w.kept = w.kept[i+1:]
		if k.alias != alias || k.field != field {
			return false
		}
		count := n.descendants
		if alias != 0 || n.flags&isVisible != 0 {
			count++
		}
		if count == 0 {
			return true
		}
		from := uint32(len(t.Nodes))
		need := int(from + count)
		if cap(t.Nodes) < need {
			t.Nodes = slices.Grow(t.Nodes, int(count))
		}
		t.Nodes = t.Nodes[:need]
		moved, later := pos-k.start, from-k.index
		shift16.Copy(t.Nodes[from:], w.old.Nodes[k.index:k.index+count], moved, moved, later)
		w.segments = append(w.segments, Segment{from, from + count, k.index, int(pos) - int(k.start)})
		return true
	}
	return false
}

