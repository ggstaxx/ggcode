package lr

import (
	"math"
	"strings"
)

// Reusing nodes of the previous tree
//
// The parser is a deterministic machine: what it does next depends on the
// states on its stack, the state of the external scanner and the text. While a
// node is being built, the parser never looks below it on the stack. So three
// things decide its shape: the parse state before it, the scanner state before
// it, and the text from its start up to the last byte that was looked at before
// it was complete (parseNode.reach). If all three are the same in the new text,
// parsing would build an equal node, and Update takes the old one instead. The
// result is therefore exactly the tree that Parse returns.
//
// Where the grammar is ambiguous, however, the parser follows several versions
// of the stack, and versions that are later dropped may well have looked below
// the node. Such a fork lasts until there is one version again. What was built
// during it depends on everything from the lowest place on the stack that any
// version went back to; parseNode.need is how far that is before the node. A
// node that contains the whole fork including that place has a need of 0 and
// can be reused. Recovery from errors looks at the whole stack.
//
// The one thing left to restore is that the token after a node is read before
// the node is complete, hence in another state than the one after the node.
// parseNode.after and stackNode.lexAs keep track of that state.

// Segment is a run of nodes, Nodes[From:To] of a new tree, that equals the
// run of the same length from Old on in the previous tree. The text of each
// segment is unchanged, too, but Offset bytes further on.
type Segment struct {
	From, To, Old uint32
	Offset        int
}

// keptNode is a node of the previous tree that has been put on the stack.
type keptNode struct {
	id           uint32
	index        uint32 // in the previous Tree, of the first node inside
	start        uint32 // in the previous text
	alias, field uint16
}

// previous is the last tree and a cursor in it.
type previous struct {
	root uint32
	text string

	active         bool
	limit          uint32 // nodes from here on are not part of it
	start          uint32 // text[start:oldEnd] was replaced by
	oldEnd, newEnd uint32 // src[start:newEnd]
	stack          []oldFrame
	kept           []keptNode
}

// oldFrame is a node on the path to the cursor and a position among its
// children.
type oldFrame struct {
	node       uint32
	start, end uint32
	first      uint32 // index in the Tree of the first node below
	field      uint16 // of hidden nodes, for their children

	child, pos, tree uint32
	index            uint16
}

// Update is Parse for a text that resembles the last one parsed: it takes
// over what did not change. The result is the same. old must be the tree
// from the last successful call of Parse or Update, and must not be t. The
// segments tell which parts of it are in t again; they are valid until the
// next call.
func (p *Parser) Update(lang *Language, src string, old, t *Tree) ([]Segment, error) {
	o, f := &p.old, &p.forest
	if o.root == 0 || p.lang != lang || len(src) > math.MaxInt32 || len(f.nodes) > 3*p.size+1<<12 {
		// Old nodes are never removed, so now and then it is time to start over.
		return nil, p.Parse(lang, src, t)
	}
	o.start, o.oldEnd, o.newEnd = difference(o.text, src)
	o.limit = uint32(len(f.nodes))
	oldKids := len(f.kids)
	o.stack, o.kept = o.stack[:0], o.kept[:0]
	o.active = true
	err := p.run(src)
	o.active = false
	if err == nil {
		p.flat.old, p.flat.kept, p.flat.limit = old, o.kept, o.limit
		p.flat.run(f, p.finished, t)
		p.flat.old = nil
		o.root, o.text = p.finished, src
	}
	for _, k := range o.kept {
		f.nodes[k.id].flags &^= isKept
	}
	if err != nil {
		f.nodes = f.nodes[:o.limit]
		f.kids = f.kids[:oldKids]
		return nil, err
	}
	return p.flat.segments, nil
}

// difference finds the smallest range that turns a into b.
func difference(a, b string) (start, endA, endB uint32) {
	const (
		big   = 4096
		block = 64
	)
	n := min(len(a), len(b))
	i := 0
	for i+big <= n && a[i:i+big] == b[i:i+big] {
		i += big
	}
	for i+block <= n && a[i:i+block] == b[i:i+block] {
		i += block
	}
	for i < n && a[i] == b[i] {
		i++
	}
	k := 0
	n -= i
	for k+big <= n && a[len(a)-k-big:len(a)-k] == b[len(b)-k-big:len(b)-k] {
		k += big
	}
	for k+block <= n && a[len(a)-k-block:len(a)-k] == b[len(b)-k-block:len(b)-k] {
		k += block
	}
	for k < n && a[len(a)-k-1] == b[len(b)-k-1] {
		k++
	}
	return uint32(i), uint32(len(a) - k), uint32(len(b) - k)
}

// reuse returns the largest node of the previous tree that parsing would
// build at the top of version v, whose next token is look, or 0.
func (p *Parser) reuse(v int, state uint16, look uint32) uint32 {
	o, f := &p.old, &p.forest
	at := p.stack.top(v).pos.bytes
	pos := at
	switch {
	case at < o.start:
	case at >= o.newEnd:
		pos = at - o.newEnd + o.oldEnd
	default:
		return 0
	}
	for n := len(o.stack); n > 0 && (n > 1 && o.stack[n-1].start >= pos || o.stack[n-1].end <= pos); n-- {
		o.stack = o.stack[:n-1]
	}
	if len(o.stack) == 0 {
		o.enter(f, o.root, 0, 0, 0, 0)
	}
	for {
		top := &o.stack[len(o.stack)-1]
		n := &f.nodes[top.node]
		if top.pos > pos {
			top.child, top.index, top.pos, top.tree = 0, 0, top.start, top.first
		}
		var id, end uint32
		var c *parseNode
		var alias, field uint16
		for ; ; top.child++ {
			if top.child == n.count {
				return 0
			}
			id = f.kids[n.first+top.child]
			c = &f.nodes[id]
			extra := c.flags&isExtra != 0
			alias, field = 0, 0
			if !extra {
				alias, field = f.lang.roles(n.production, top.index, top.field)
			}
			if end = top.pos + c.pad.bytes + c.size.bytes; end > pos {
				break
			}
			top.pos = end
			top.tree += c.descendants
			if alias != 0 || c.flags&isVisible != 0 {
				top.tree++
			}
			if !extra {
				top.index++
			}
		}
		if c.count == 0 {
			return 0
		}
		if top.pos == pos && c.state == state && c.need == 0 && c.cost == 0 && c.flags&unfit == 0 &&
			(c.flags&hasFork == 0 || p.last <= at) &&
			(pos >= o.oldEnd && at >= o.newEnd || end+c.reach <= o.start) &&
			(c.flags&usesColumn == 0 || pos < o.start || strings.IndexByte(p.lexer.text[o.newEnd:at], '\n') >= 0) {
			// All nodes from here down start with the same token.
			if !p.startsWith(id, look, p.stack.heads[v].external) {
				return 0
			}
			c.flags |= isKept
			o.kept = append(o.kept, keptNode{id, top.tree, pos + c.pad.bytes, alias, field})
			return id
		}
		o.enter(f, id, alias, field, top.pos, top.tree)
	}
}

func (o *previous) enter(f *forest, id uint32, alias, field uint16, pos, tree uint32) {
	n := &f.nodes[id]
	if alias != 0 || n.flags&isVisible != 0 {
		tree++
		field = 0
	}
	o.stack = append(o.stack, oldFrame{
		node: id, start: pos, end: pos + n.pad.bytes + n.size.bytes, first: tree, field: field,
		pos: pos, tree: tree,
	})
}

// startsWith reports whether the first token of node id equals look and was
// read in the scanner state after the token external.
func (p *Parser) startsWith(id, look, external uint32) bool {
	f := &p.forest
	b := &f.nodes[look]
	if b.flags&fromScanner == 0 && f.nodes[id].entry != f.nodes[external].scanner {
		return false
	}
	a := &f.nodes[id]
	for a.count > 0 {
		a = &f.nodes[f.kids[a.first]]
	}
	const same = isExtra | isMissing | isKeyword | fromScanner | changesScanner
	return a.sym == b.sym && a.pad == b.pad && a.size == b.size && a.scanner == b.scanner && (a.flags^b.flags)&same == 0
}

// Values of parseNode.need that are not distances.
const (
	needFork uint32 = 1<<31 + iota // built during a fork that is not over
	needAll                        // cannot be told
)

// needAfter converts the need of a child to that of its parent, which starts
// offset bytes before the child.
func needAfter(need, offset uint32) uint32 {
	if need >= needFork {
		return need
	}
	return need - offset
}

// fork describes the time from when there was more than one way to go on
// until only one is left.
type fork struct {
	open    bool
	column  bool   // some token depends on its column
	low     uint32 // lowest stack node that was gone back to
	read    uint32 // end of the text looked at
	merged  uint32 // stack node that several ways lead to, or 0
	lastLow uint32 // offset in the text of low when the last fork ended
}

func (k *fork) reached(node uint32) {
	k.low = min(k.low, node)
	if node < k.merged {
		k.merged = 0
	}
}

func (p *Parser) beginFork(node uint32) {
	if k := &p.fork; !k.open {
		*k = fork{open: true, low: node}
		pos := p.stack.nodes[node].pos.bytes
		if p.last > pos {
			// A version that was dropped got further. That affects in which order
			// the versions take turns, and thereby which is preferred.
			k.low = 0
		}
		if p.look != 0 {
			n := &p.forest.nodes[p.look]
			k.read = pos + n.pad.bytes + n.size.bytes + n.reach
			k.column = n.flags&usesColumn != 0
		}
	}
}

// endFork is called when there is only one version. The fork is not over if
// that has more than one history.
func (p *Parser) endFork() {
	k, s, f := &p.fork, &p.stack, &p.forest
	if k.merged != 0 {
		return
	}
	first := uint32(0) // of the nodes built during the fork
	for i := s.heads[0].node; i > k.low && s.nodes[i].link.tree != 0; i = s.nodes[i].link.node {
		if s.nodes[i].more != 0 {
			k.merged = i
			return
		}
		if n := &f.nodes[s.nodes[i].link.tree]; n.need < needFork {
			break
		}
		first = i
	}
	if p.last > s.top(0).pos.bytes {
		k.low = 0 // the order of versions stays affected; see beginFork
	}
	k.open = false
	k.lastLow = s.nodes[k.low].pos.bytes
	if first == 0 {
		return
	}
	for i := s.heads[0].node; i >= first; i = s.nodes[i].link.node {
		below := s.nodes[i].link.node
		n := &f.nodes[s.nodes[i].link.tree]
		if n.need != needFork {
			continue
		}
		if n.need = 0; below > k.low {
			n.need = max(1, s.nodes[below].pos.bytes-k.lastLow)
		}
		n.flags |= hasFork | unfit // for lack of what follows it
	}
	top := s.top(0)
	n := &f.nodes[top.link.tree]
	n.reach = max(n.reach+top.pos.bytes, k.read) - top.pos.bytes
	if k.column {
		n.flags |= usesColumn
	}
}

// settleToken completes a token at offset pos that is going to be shifted.
func (p *Parser) settleToken(n *parseNode, pos uint32) {
	if p.fork.open {
		n.need = max(n.need, needFork)
	} else if n.need == needFork {
		// It was read during a fork that has ended.
		n.need = max(1, pos-p.fork.lastLow)
		n.flags |= hasFork | unfit
	}
}

// settle completes a node that was reduced: extras are the nodes between it
// and the token that it was reduced on.
func (p *Parser) settle(n *parseNode, extras []uint32) {
	size := n.pad.bytes + n.size.bytes
	end := size
	next := func(id uint32) {
		t := &p.forest.nodes[id]
		if t.need > end {
			n.need = max(n.need, needAfter(t.need, end))
		}
		end += t.pad.bytes + t.size.bytes
		n.reach = max(n.reach, end+t.reach-size)
		n.flags |= t.flags & usesColumn
	}
	for _, id := range extras {
		next(id)
		if p.forest.nodes[id].cost != 0 {
			// The error was found before the node was complete, so the parser
			// must not get past the node without it.
			n.flags |= unfit
		}
	}
	if p.look != 0 {
		next(p.look)
		n.after = p.forest.nodes[p.look].state
		if n.after == 0 {
			n.flags |= unfit
		}
	}
	if !p.clean {
		n.flags |= unfit
	}
	if p.fork.open {
		n.need = max(n.need, needFork)
	}
}
