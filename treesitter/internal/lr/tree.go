package lr

// Node is a visible syntax node.
type Node struct {
	Start, End uint32 // byte offsets
	Next       uint32 // index of the first node after this one's descendants
	Symbol     uint16
	Field      uint16 // 1-based, 0 if none
	Flags      NodeFlags
}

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

func (w *flattener) run(f *forest, root uint32, t *Tree) {
	t.Nodes = t.Nodes[:0]
	w.stack, w.segments = w.stack[:0], w.segments[:0]
	w.enter(f, root, 0, 0, 0, t)
	for len(w.stack) > 0 {
		top := &w.stack[len(w.stack)-1]
		n := &f.nodes[top.node]
		if top.child == n.count {
			if top.out >= 0 {
				t.Nodes[top.out].Next = uint32(len(t.Nodes))
			}
			w.stack = w.stack[:len(w.stack)-1]
			continue
		}
		id := f.kids[n.first+top.child]
		c := &f.nodes[id]
		pos := top.pos
		if top.child > 0 {
			pos += c.pad.bytes
		}
		top.pos = pos + c.size.bytes
		top.child++
		var alias, field uint16
		if c.flags&isExtra == 0 {
			alias, field = f.lang.roles(n.production, top.index, top.field)
			top.index++
		}
		if w.old != nil && id < w.limit && c.flags&isKept != 0 && w.copy(c, id, alias, field, pos, t) {
			continue
		}
		w.enter(f, id, alias, field, pos, t)
	}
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
		t.Nodes = append(t.Nodes, w.old.Nodes[k.index:k.index+count]...)
		if moved, later := pos-k.start, from-k.index; moved != 0 || later != 0 {
			nodes := t.Nodes[from:]
			for i := range nodes {
				nodes[i].Start += moved
				nodes[i].End += moved
				nodes[i].Next += later
			}
		}
		w.segments = append(w.segments, Segment{from, from + count, k.index, int(pos) - int(k.start)})
		return true
	}
	return false
}

// enter emits node id and arranges for its children to follow. pos is the
// node's start; for the root it is computed here.
func (w *flattener) enter(f *forest, id uint32, alias, field uint16, pos uint32, t *Tree) {
	n := &f.nodes[id]
	if len(w.stack) == 0 {
		pos = n.pad.bytes
	}
	out := int32(-1)
	if alias != 0 || n.flags&isVisible != 0 {
		out = int32(len(t.Nodes))
		node := Node{Start: pos, End: pos + n.size.bytes, Next: uint32(out) + 1, Symbol: n.sym, Field: field}
		named := n.flags&isNamed != 0
		if alias != 0 {
			node.Symbol = alias
			named = f.lang.symbols[alias].named
		} else if n.sym != symError {
			node.Symbol = f.lang.symbols[n.sym].public
		}
		if named {
			node.Flags |= Named
		}
		if n.flags&isExtra != 0 {
			node.Flags |= Extra
		}
		if n.flags&isMissing != 0 {
			node.Flags |= Missing
		}
		t.Nodes = append(t.Nodes, node)
		field = 0
	}
	if n.count > 0 {
		w.stack = append(w.stack, flatFrame{node: id, out: out, field: field, pos: pos})
	}
}
