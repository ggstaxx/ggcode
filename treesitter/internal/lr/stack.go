package lr

import "slices"

// The parse stack is a graph: when the grammar is ambiguous at some point,
// several versions of the stack are pursued at once, sharing their common
// part. Versions that reach the same state again are merged.

const maxLinks = 8

type stackLink struct{ node, tree uint32 }

// moreLinks stores up to maxLinks-1 additional links inline without heap
// pointers, avoiding a per-node slice allocation on every GLR merge.
type moreLinks struct {
	n     uint8
	links [maxLinks - 1]stackLink
}

// stackNode is a state together with the tree that led to it.
type stackNode struct {
	link  stackLink
	pos   span
	cost  uint32
	count uint32 // visible nodes so far, to measure progress
	prec  int32
	more  uint32 // index into stack.more of further links, plus one
	state uint16
	lexAs uint16 // state in which to read the next token, if not in state
	base  bool   // the bottom of the stack
}

type headStatus uint8

const (
	headActive headStatus = iota
	headPaused            // hit an error
	headHalted            // to be removed
)

type summaryEntry struct {
	pos   span
	depth int
	state uint16
}

type stackHead struct {
	node         uint32
	countAtError uint32
	external     uint32 // last token from the external scanner
	lookahead    uint32 // when paused
	status       headStatus
	summary      []summaryEntry // earlier states, for recovery
}

type stack struct {
	nodes     []stackNode
	more      []moreLinks
	heads     []stackHead
	trees     *forest
	slices    []stackSlice
	iters     []stackIter
	treeArena   []uint32         // backing store for stackSlice.trees during walk
	freeTrees   [][]uint32       // recycled stackIter.trees buffers
	freeSummary [][]summaryEntry // recycled stackHead.summary buffers

	// Links normally lead to older nodes, except where versions merged:
	// linkedTo is the newest node that a node from linkedFrom on leads to.
	linkedFrom, linkedTo uint32
}

func (s *stack) reset() {
	s.nodes = append(s.nodes[:0], stackNode{base: true, state: 1})
	s.more = s.more[:0]
	for i := range s.heads {
		if cap(s.heads[i].summary) > 0 && len(s.freeSummary) < maxVersions+maxVersionsExtra {
			s.freeSummary = append(s.freeSummary, s.heads[i].summary[:0])
		}
	}
	clear(s.heads)
	s.heads = append(s.heads[:0], stackHead{})
	s.treeArena = s.treeArena[:0]
	s.linkedFrom, s.linkedTo = ^uint32(0), 0
}

func (s *stack) top(v int) *stackNode { return &s.nodes[s.heads[v].node] }

// lexState returns the state in which version v reads its next token.
func (s *stack) lexState(v int) uint16 {
	n := s.top(v)
	if n.lexAs != 0 {
		return n.lexAs
	}
	return n.state
}

func (s *stack) links(n *stackNode) int {
	switch {
	case n.base:
		return 0
	case n.more == 0:
		return 1
	}
	return 1 + int(s.more[n.more-1].n)
}

func (s *stack) linkAt(n *stackNode, i int) *stackLink {
	if i == 0 {
		return &n.link
	}
	return &s.more[n.more-1].links[i-1]
}

func (s *stack) push(v int, tree uint32, state uint16) {
	h := &s.heads[v]
	n := s.nodes[h.node]
	n.link = stackLink{h.node, tree}
	n.more, n.base, n.state, n.lexAs = 0, false, state, 0
	if tree != 0 {
		t := &s.trees.nodes[tree]
		n.pos = n.pos.add(t.pad).add(t.size)
		n.cost += t.cost
		n.count += t.progress()
		n.prec += t.prec
	} else {
		h.countAtError = n.count
	}
	h.node = uint32(len(s.nodes))
	s.nodes = append(s.nodes, n)
}

// forget drops nodes that no version can reach once the only version is
// back at node n.
func (s *stack) forget(n uint32) {
	if n < s.linkedFrom {
		s.linkedFrom, s.linkedTo = ^uint32(0), 0
		s.more = s.more[:0]
	}
	if n >= s.linkedTo {
		s.nodes = s.nodes[:n+1]
	}
}

func (s *stack) errorCost(v int) uint32 {
	h, n := &s.heads[v], s.top(v)
	if h.status == headPaused || n.state == 0 && n.link.tree == 0 {
		return n.cost + costRecovery
	}
	return n.cost
}

func (s *stack) countSinceError(v int) uint32 {
	h, n := &s.heads[v], s.top(v)
	h.countAtError = min(h.countAtError, n.count)
	return n.count - h.countAtError
}

func (s *stack) advancedSinceError(v int) bool {
	h, n := &s.heads[v], s.top(v)
	if n.cost == 0 {
		return true
	}
	for !n.base && n.link.tree != 0 {
		t := &s.trees.nodes[n.link.tree]
		if t.pad.bytes+t.size.bytes > 0 {
			return true
		}
		if n.count <= h.countAtError || t.cost != 0 {
			break
		}
		n = &s.nodes[n.link.node]
	}
	return false
}

func (s *stack) remove(v int) {
	if sum := s.heads[v].summary; cap(sum) > 0 && len(s.freeSummary) < maxVersions+maxVersionsExtra {
		s.freeSummary = append(s.freeSummary, sum[:0])
	}
	s.heads = slices.Delete(s.heads, v, v+1)
}

// replace moves version from over version to.
func (s *stack) replace(from, to int) {
	if from == to {
		return
	}
	if s.heads[from].summary == nil {
		s.heads[from].summary = s.heads[to].summary
	} else if sum := s.heads[to].summary; cap(sum) > 0 && len(s.freeSummary) < maxVersions+maxVersionsExtra {
		s.freeSummary = append(s.freeSummary, sum[:0])
	}
	s.heads[to] = s.heads[from]
	s.heads[from].summary = nil
	s.remove(from)
}

func (s *stack) copyVersion(v int) int {
	h := s.heads[v]
	h.summary = nil
	s.heads = append(s.heads, h)
	return len(s.heads) - 1
}

func (s *stack) canMerge(a, b int) bool {
	x, y := &s.heads[a], &s.heads[b]
	m, n := s.top(a), s.top(b)
	return x.status == headActive && y.status == headActive &&
		m.state == n.state && m.pos.bytes == n.pos.bytes && m.cost == n.cost &&
		s.trees.sameScannerState(x.external, y.external)
}

func (s *stack) merge(a, b int) bool {
	if !s.canMerge(a, b) {
		return false
	}
	to, from := s.heads[a].node, s.heads[b].node
	for i := range s.links(&s.nodes[from]) {
		s.addLink(to, *s.linkAt(&s.nodes[from], i))
	}
	if n := s.top(a); n.state == 0 {
		s.heads[a].countAtError = n.count
	}
	s.remove(b)
	return true
}

func (s *stack) addLink(to uint32, link stackLink) {
	if link.node == to {
		return
	}
	n := &s.nodes[to]
	from := &s.nodes[link.node]
	prec := from.prec
	if link.tree != 0 {
		prec += s.trees.nodes[link.tree].prec
	}
	for i := range s.links(n) {
		have := s.linkAt(n, i)
		if !s.trees.equivalent(have.tree, link.tree) {
			continue
		}
		if have.node == link.node {
			// Two ways to parse the same text between the same states.
			if link.tree != 0 && s.trees.nodes[link.tree].prec > s.trees.nodes[have.tree].prec {
				have.tree = link.tree
				n.prec = prec
			}
			return
		}
		if h := &s.nodes[have.node]; h.state == from.state && h.pos.bytes == from.pos.bytes && h.cost == from.cost {
			for j := range s.links(from) {
				s.addLink(have.node, *s.linkAt(from, j))
			}
			n.prec = max(n.prec, prec)
			return
		}
	}
	if s.links(n) == maxLinks {
		return
	}
	if n.base {
		return
	}
	if n.more == 0 {
		s.more = append(s.more, moreLinks{})
		n.more = uint32(len(s.more))
	}
	ml := &s.more[n.more-1]
	ml.links[ml.n] = link
	ml.n++
	s.linkedFrom, s.linkedTo = min(s.linkedFrom, to), max(s.linkedTo, link.node)
	count := from.count
	if link.tree != 0 {
		count += s.trees.nodes[link.tree].progress()
	}
	n.count, n.prec = max(n.count, count), max(n.prec, prec)
}

// A stackSlice is one way to pop: the trees removed and the new version
// without them.
type stackSlice struct {
	trees   []uint32
	version int
}

type stackIter struct {
	node  uint32
	trees []uint32 // last first
	count int
}

type popMode uint8

const (
	popCount popMode = iota
	popError
	popAll
	popSummary
)

const maxIters = 64

func (s *stack) allocIterTrees(src []uint32) []uint32 {
	var buf []uint32
	if n := len(s.freeTrees); n > 0 {
		buf = s.freeTrees[n-1][:0]
		s.freeTrees = s.freeTrees[:n-1]
	}
	return append(buf, src...)
}

func (s *stack) releaseIterTrees(buf []uint32) {
	if cap(buf) > 0 && len(s.freeTrees) < maxIters {
		s.freeTrees = append(s.freeTrees, buf[:0])
	}
}

// walk follows every path down from version v. The result is valid until
// the next call.
func (s *stack) walk(v int, mode popMode, goal int) []stackSlice {
	// popError may run inside recoverTo while an outer popCount result is still
	// being iterated, so keep earlier arena entries intact for popError.
	if mode != popError {
		s.treeArena = s.treeArena[:0]
	}
	s.slices = s.slices[:0]
	for i := range s.iters {
		s.releaseIterTrees(s.iters[i].trees)
	}
	s.iters = append(s.iters[:0], stackIter{node: s.heads[v].node, trees: s.allocIterTrees(nil)})
	var summary []summaryEntry
	if mode == popSummary {
		if cap(s.heads[v].summary) > 0 {
			summary = s.heads[v].summary[:0]
		} else if n := len(s.freeSummary); n > 0 {
			summary = s.freeSummary[n-1][:0]
			s.freeSummary = s.freeSummary[:n-1]
		}
	}
	found := false
	for len(s.iters) > 0 {
		for i, size := 0, len(s.iters); i < size; i++ {
			it := &s.iters[i]
			n := &s.nodes[it.node]
			pop, stop := false, n.base
			switch mode {
			case popCount:
				if it.count == goal {
					pop, stop = true, true
				}
			case popError:
				if len(it.trees) > 0 {
					stop = true
					if !found && s.trees.nodes[it.trees[0]].sym == symError {
						found, pop = true, true
					}
				}
			case popAll:
				pop = n.base
			case popSummary:
				if it.count > goal {
					stop = true
					break
				}
				seen := false
				for j := len(summary) - 1; j >= 0 && summary[j].depth >= it.count; j-- {
					if summary[j].depth == it.count && summary[j].state == n.state {
						seen = true
						break
					}
				}
				if !seen {
					summary = append(summary, summaryEntry{n.pos, it.count, n.state})
				}
			}
			if pop {
				from := len(s.treeArena)
				for k := len(it.trees) - 1; k >= 0; k-- {
					s.treeArena = append(s.treeArena, it.trees[k])
				}
				to := len(s.treeArena)
				var trees []uint32
				if to > from {
					trees = s.treeArena[from:to:to]
				}
				s.addSlice(v, it.node, trees)
			}
			if stop {
				s.releaseIterTrees(it.trees)
				s.iters = slices.Delete(s.iters, i, i+1)
				i--
				size--
				continue
			}
			for j := 1; j <= s.links(n); j++ {
				to := i
				link := n.link
				if j < s.links(n) {
					if len(s.iters) >= maxIters {
						continue
					}
					link = *s.linkAt(n, j)
					to = len(s.iters)
					s.iters = append(s.iters, stackIter{trees: s.allocIterTrees(s.iters[i].trees), count: s.iters[i].count})
				}
				next := &s.iters[to]
				next.node = link.node
				if link.tree == 0 {
					next.count++
					continue
				}
				if mode != popSummary {
					next.trees = append(next.trees, link.tree)
				}
				if s.trees.nodes[link.tree].flags&isExtra == 0 {
					next.count++
				}
			}
		}
	}
	if mode == popSummary {
		s.heads[v].summary = summary
	}
	return s.slices
}

func (s *stack) addSlice(v int, node uint32, trees []uint32) {
	for i, v := range slices.Backward(s.slices) {
		if version := v.version; s.heads[version].node == node {
			s.slices = slices.Insert(s.slices, i+1, stackSlice{trees, version})
			return
		}
	}
	h := s.heads[v]
	s.heads = append(s.heads, stackHead{node: node, countAtError: h.countAtError, external: h.external})
	s.slices = append(s.slices, stackSlice{trees, len(s.heads) - 1})
}

// popErrorTree removes the error node on top of version v, if there is one.
func (s *stack) popErrorTree(v int) []uint32 {
	n := s.top(v)
	for i := range s.links(n) {
		if t := s.linkAt(n, i).tree; t != 0 && s.trees.nodes[t].sym == symError {
			if pop := s.walk(v, popError, 1); len(pop) > 0 {
				s.replace(pop[0].version, v)
				return pop[0].trees
			}
			break
		}
	}
	return nil
}
