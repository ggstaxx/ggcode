package gen

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// Go's regexp/syntax is not used here for two reasons: it factors and
// simplifies expressions in ways that change the shape of the token automata,
// and it follows Go's syntax rather than the JavaScript-flavoured one grammar
// authors write.

type reKind uint8

const (
	reEmpty reKind = iota
	reLiteral
	reClass
	reRepeat
	reGroup
	reConcat
	reAlternate
)

type regex struct {
	kind     reKind
	text     []rune
	class    charSet
	min, max int // reRepeat; max < 0 means unbounded
	subs     []*regex
}

func (r *regex) equal(o *regex) bool {
	return r.kind == o.kind && r.min == o.min && r.max == o.max &&
		slices.Equal(r.text, o.text) && slices.Equal(r.class, o.class) &&
		slices.EqualFunc(r.subs, o.subs, (*regex).equal)
}

type regexParser struct {
	src  []rune
	pos  int
	fold bool
}

func parseRegex(pattern string, fold bool) (*regex, error) {
	p := &regexParser{src: []rune(pattern), fold: fold}
	r, err := p.alternation()
	if err == nil && p.pos < len(p.src) {
		err = errors.New("unbalanced )")
	}
	if err != nil {
		return nil, fmt.Errorf("pattern %q: %w", pattern, err)
	}
	return r, nil
}

func (p *regexParser) more() bool { return p.pos < len(p.src) }

func (p *regexParser) accept(s string) bool {
	rs := []rune(s)
	if len(p.src)-p.pos < len(rs) || !slices.Equal(p.src[p.pos:p.pos+len(rs)], rs) {
		return false
	}
	p.pos += len(rs)
	return true
}

func (p *regexParser) alternation() (*regex, error) {
	var options []*regex
	for {
		r, err := p.concat()
		if err != nil {
			return nil, err
		}
		options = append(options, r)
		if !p.accept("|") {
			return alternate(options), nil
		}
	}
}

func (p *regexParser) concat() (*regex, error) {
	var parts []*regex
	for p.more() && p.src[p.pos] != '|' && p.src[p.pos] != ')' {
		r, err := p.atom()
		if err != nil {
			return nil, err
		}
		if r, err = p.quantified(r); err != nil {
			return nil, err
		}
		parts = append(parts, r)
	}
	return concat(parts), nil
}

func (p *regexParser) quantified(r *regex) (*regex, error) {
	for p.more() {
		q := &regex{kind: reRepeat, subs: []*regex{r}}
		switch {
		case p.accept("*"):
			q.max = -1
		case p.accept("+"):
			q.min, q.max = 1, -1
		case p.accept("?"):
			q.max = 1
		case p.counted():
			p.pos++
			end := slices.Index(p.src[p.pos:], '}')
			if end < 0 {
				return nil, errors.New("unterminated {")
			}
			lo, hi, ranged := strings.Cut(string(p.src[p.pos:p.pos+end]), ",")
			p.pos += end + 1
			var err error
			if q.min, err = strconv.Atoi(lo); err != nil {
				return nil, fmt.Errorf("bad repetition count: %w", err)
			}
			q.max = q.min
			if ranged {
				q.max = -1
				if hi != "" {
					if q.max, err = strconv.Atoi(hi); err != nil {
						return nil, fmt.Errorf("bad repetition count: %w", err)
					}
				}
			}
		default:
			return r, nil
		}
		// Laziness does not change which strings a token matches.
		p.accept("?")
		if q.min == 1 && q.max == 1 {
			continue
		}
		r = q
	}
	return r, nil
}

// counted reports whether a repetition count like {2,3} follows. Other braces
// stand for themselves, as in the versions of tree-sitter that many grammars
// were made for.
func (p *regexParser) counted() bool {
	if p.src[p.pos] != '{' {
		return false
	}
	end := slices.Index(p.src[p.pos:], '}')
	return end > 1 && unicode.IsDigit(p.src[p.pos+1]) &&
		!slices.ContainsFunc(p.src[p.pos+1:p.pos+end], func(r rune) bool { return r != ',' && !unicode.IsDigit(r) })
}

func (p *regexParser) atom() (*regex, error) {
	c := p.src[p.pos]
	switch c {
	case '(':
		p.pos++
		capture := !p.accept("?:")
		if capture && p.more() && p.src[p.pos] == '?' {
			return nil, errors.New("unsupported group syntax")
		}
		r, err := p.alternation()
		if err != nil {
			return nil, err
		}
		if !p.accept(")") {
			return nil, errors.New("missing )")
		}
		if capture {
			r = &regex{kind: reGroup, subs: []*regex{r}}
		}
		return r, nil
	case '[':
		set, err := p.bracket()
		if err != nil {
			return nil, err
		}
		return classOf(set), nil
	case '.':
		p.pos++
		return classOf(oneChar('\n').negate()), nil
	case '^', '$':
		return nil, errors.New("assertions are not supported")
	case '*', '+', '?':
		return nil, errors.New("nothing to repeat")
	case '\\':
		set, err := p.escape()
		if err != nil {
			return nil, err
		}
		return classOf(p.folded(set)), nil
	}
	p.pos++
	return classOf(p.folded(oneChar(c))), nil
}

// folded applies the i flag. The long s and the Kelvin sign fold onto ASCII
// letters; letting them in would stop case-insensitive keywords from being
// recognized as keywords, so they are left alone.
func (p *regexParser) folded(set charSet) charSet {
	if !p.fold {
		return set
	}
	var extra []span
	for _, s := range set {
		for r := rune(s.lo); r < rune(s.hi); r++ {
			if r == 0x17f || r == 0x212a {
				continue
			}
			for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
				if f != 0x17f && f != 0x212a {
					extra = append(extra, span{uint32(f), uint32(f) + 1})
				}
			}
		}
	}
	return set.union(normalize(extra))
}

func (p *regexParser) bracket() (charSet, error) {
	p.pos++ // [
	negated := p.accept("^")
	var set charSet
	for p.more() && p.src[p.pos] == '-' {
		p.pos++
		set = set.union(oneChar('-'))
	}
	if set == nil && p.accept("]") {
		set = oneChar(']')
	}
	// Operators apply to all that is on either side of them.
	var left charSet
	op := ""
	combine := func() {
		switch op {
		case "":
			left = set
		case "&&":
			left = left.minus(set.negate())
		case "--":
			left = left.minus(set)
		case "~~":
			left = left.minus(set).union(set.minus(left))
		}
		set = nil
	}
	for {
		if !p.more() {
			return nil, errors.New("missing ]")
		}
		if p.accept("]") {
			break
		}
		if two := string(p.src[p.pos:min(p.pos+2, len(p.src))]); two == "&&" || two == "--" || two == "~~" {
			combine()
			op = two
			p.pos += 2
			continue
		}
		if p.src[p.pos] == '[' {
			inner, ok := p.posix()
			if !ok {
				var err error
				if inner, err = p.bracket(); err != nil {
					return nil, err
				}
			}
			set = set.union(inner)
			continue
		}
		lo, err := p.classAtom()
		if err != nil {
			return nil, err
		}
		if lo.size() == 1 && p.pos+1 < len(p.src) && p.src[p.pos] == '-' && p.src[p.pos+1] != ']' && p.src[p.pos+1] != '-' {
			p.pos++
			hi, err := p.classAtom()
			if err != nil {
				return nil, err
			}
			if hi.size() != 1 || lo[0].lo > hi[0].lo {
				return nil, errors.New("invalid class range")
			}
			lo = charSet{{lo[0].lo, hi[0].hi}}
		}
		set = set.union(p.folded(lo))
	}
	combine()
	if negated {
		left = left.negate()
	}
	return left, nil
}

var posixClasses = map[string]string{
	"alnum": "0-9A-Za-z", "alpha": "A-Za-z", "ascii": "\x00-\x7f", "blank": "\t ", "cntrl": "\x00-\x1f\x7f", "digit": "0-9",
	"graph": "!-~", "lower": "a-z", "print": " -~", "punct": "!-/:-@\\[-`{-~", "space": "\t-\r ", "upper": "A-Z", "word": "0-9A-Za-z_",
	"xdigit": "0-9A-Fa-f",
}

// posix parses a class like [:alpha:].
func (p *regexParser) posix() (charSet, bool) {
	rest := string(p.src[p.pos:min(p.pos+12, len(p.src))])
	name, _, ok := strings.Cut(strings.TrimPrefix(rest, "[:"), ":]")
	class := posixClasses[strings.TrimPrefix(name, "^")]
	if !ok || rest[:2] != "[:" || class == "" {
		return nil, false
	}
	p.pos += len(name) + 4
	q := &regexParser{src: []rune("[" + strings.Repeat("^", len(name)-len(strings.TrimPrefix(name, "^"))) + class + "]"), fold: p.fold}
	set, err := q.bracket()
	return set, err == nil
}

func (p *regexParser) classAtom() (charSet, error) {
	if !p.more() {
		return nil, errors.New("missing ]")
	}
	if p.src[p.pos] == '\\' {
		return p.escape()
	}
	p.pos++
	return oneChar(p.src[p.pos-1]), nil
}

func (p *regexParser) escape() (charSet, error) {
	p.pos++ // backslash
	if !p.more() {
		return nil, errors.New("trailing backslash")
	}
	c := p.src[p.pos]
	p.pos++
	switch c {
	case 'n':
		return oneChar('\n'), nil
	case 'r':
		return oneChar('\r'), nil
	case 't':
		return oneChar('\t'), nil
	case 'f':
		return oneChar('\f'), nil
	case 'v':
		return oneChar('\v'), nil
	case 'a':
		return oneChar('\a'), nil
	case 'd':
		return charSet{{'0', '9' + 1}}, nil
	case 'D':
		return charSet{{'0', '9' + 1}}.negate(), nil
	case 's':
		return charSet{{'\t', '\r' + 1}, {' ', ' ' + 1}}, nil
	case 'S':
		return charSet{{'\t', '\r' + 1}, {' ', ' ' + 1}}.negate(), nil
	case 'w':
		return charSet{{'0', '9' + 1}, {'A', 'Z' + 1}, {'_', '_' + 1}, {'a', 'z' + 1}}, nil
	case 'W':
		return charSet{{'0', '9' + 1}, {'A', 'Z' + 1}, {'_', '_' + 1}, {'a', 'z' + 1}}.negate(), nil
	case 'x':
		return p.hex(2)
	case 'u':
		return p.hex(4)
	case 'U':
		return p.hex(8)
	case 'p', 'P':
		name := ""
		if p.accept("{") {
			end := slices.Index(p.src[p.pos:], '}')
			if end < 0 {
				return nil, errors.New("unterminated \\p{")
			}
			name = string(p.src[p.pos : p.pos+end])
			p.pos += end + 1
		} else if p.more() {
			name = string(p.src[p.pos])
			p.pos++
		}
		set, err := property(name)
		if c == 'P' {
			set = set.negate()
		}
		return set, err
	}
	if c < 0x80 && (unicode.IsLetter(c) || unicode.IsDigit(c)) {
		return nil, fmt.Errorf("unsupported escape \\%c", c)
	}
	return oneChar(c), nil
}

func (p *regexParser) hex(digits int) (charSet, error) {
	var s string
	if p.accept("{") {
		end := slices.Index(p.src[p.pos:], '}')
		if end < 0 {
			return nil, errors.New("unterminated hex escape")
		}
		s = string(p.src[p.pos : p.pos+end])
		p.pos += end + 1
	} else {
		if p.pos+digits > len(p.src) {
			return nil, errors.New("short hex escape")
		}
		s = string(p.src[p.pos : p.pos+digits])
		p.pos += digits
	}
	n, err := strconv.ParseUint(s, 16, 32)
	if err != nil || n > unicode.MaxRune {
		return nil, fmt.Errorf("bad hex escape %q", s)
	}
	return oneChar(rune(n)), nil
}

func fromTables(tables ...*unicode.RangeTable) charSet {
	var spans []span
	add := func(lo, hi, stride uint32) {
		if stride == 1 {
			spans = append(spans, span{lo, hi + 1})
			return
		}
		for r := lo; r <= hi; r += stride {
			spans = append(spans, span{r, r + 1})
		}
	}
	for _, t := range tables {
		for _, r := range t.R16 {
			add(uint32(r.Lo), uint32(r.Hi), uint32(r.Stride))
		}
		for _, r := range t.R32 {
			add(r.Lo, r.Hi, r.Stride)
		}
	}
	return normalize(spans)
}

func (c charSet) minus(o charSet) charSet {
	left, _, _ := c.partition(o)
	return left
}

// The characters whose compatibility decompositions keep them out of the XID
// properties although they are in the ID ones (Unicode Annex 31, 5.1).
var (
	notXIDContinue = charSet{
		{0x37a, 0x37b}, {0x309b, 0x309d}, {0xfc5e, 0xfc64}, {0xfdfa, 0xfdfc}, {0xfe70, 0xfe71},
		{0xfe72, 0xfe73}, {0xfe74, 0xfe75}, {0xfe76, 0xfe77}, {0xfe78, 0xfe79}, {0xfe7a, 0xfe7b},
		{0xfe7c, 0xfe7d}, {0xfe7e, 0xfe7f},
	}
	notXIDStart = notXIDContinue.union(charSet{{0xe33, 0xe34}, {0xeb3, 0xeb4}, {0xff9e, 0xffa0}})
)

func property(name string) (charSet, error) {
	switch name {
	case "ID_Start", "XID_Start", "ID_Continue", "XID_Continue":
		set := fromTables(unicode.L, unicode.Nl, unicode.Other_ID_Start)
		if strings.HasSuffix(name, "Continue") {
			set = set.union(fromTables(unicode.Mn, unicode.Mc, unicode.Nd, unicode.Pc, unicode.Other_ID_Continue))
		}
		set = set.minus(fromTables(unicode.Pattern_Syntax, unicode.Pattern_White_Space))
		switch name {
		case "XID_Start":
			set = set.minus(notXIDStart)
		case "XID_Continue":
			set = set.minus(notXIDContinue)
		}
		return set, nil
	case "Alphabetic":
		return fromTables(unicode.L, unicode.Nl, unicode.Other_Alphabetic), nil
	case "Emoji":
		return emoji, nil
	case "Emoji_Modifier", "EMod":
		return emojiModifier, nil
	case "Space":
		name = "White_Space"
	case "Lowercase":
		return fromTables(unicode.Ll, unicode.Other_Lowercase), nil
	case "Uppercase":
		return fromTables(unicode.Lu, unicode.Other_Uppercase), nil
	}
	for _, group := range []map[string]*unicode.RangeTable{unicode.Categories, unicode.Scripts, unicode.Properties} {
		if t := group[name]; t != nil {
			return fromTables(t), nil
		}
	}
	if long, ok := unicode.CategoryAliases[name]; ok {
		return fromTables(unicode.Categories[long]), nil
	}
	return nil, fmt.Errorf("unknown property %q", name)
}

func classOf(set charSet) *regex {
	if len(set) == 1 && set[0].hi == set[0].lo+1 {
		return &regex{kind: reLiteral, text: []rune{rune(set[0].lo)}}
	}
	return &regex{kind: reClass, class: set}
}

func concat(parts []*regex) *regex {
	var out []*regex
	var add func(*regex)
	add = func(r *regex) {
		switch r.kind {
		case reEmpty:
		case reConcat:
			for _, s := range r.subs {
				add(s)
			}
		case reLiteral:
			if n := len(out); n > 0 && out[n-1].kind == reLiteral {
				out[n-1] = &regex{kind: reLiteral, text: slices.Concat(out[n-1].text, r.text)}
				return
			}
			out = append(out, r)
		default:
			out = append(out, r)
		}
	}
	for _, r := range parts {
		add(r)
	}
	switch len(out) {
	case 0:
		return &regex{kind: reEmpty}
	case 1:
		return out[0]
	}
	return &regex{kind: reConcat, subs: out}
}

// alternate builds an alternation. Single characters collapse into a class,
// and a prefix common to all branches is factored out; both keep the token
// automata small.
func alternate(options []*regex) *regex {
	var flat []*regex
	for _, r := range options {
		if r.kind == reAlternate {
			flat = append(flat, r.subs...)
		} else {
			flat = append(flat, r)
		}
	}
	if len(flat) == 1 {
		return flat[0]
	}
	var set charSet
	single := true
	for _, r := range flat {
		switch {
		case r.kind == reClass:
			set = set.union(r.class)
		case r.kind == reLiteral && len(r.text) == 1:
			set = set.union(oneChar(r.text[0]))
		default:
			single = false
		}
	}
	if single {
		return classOf(set)
	}
	n := 0
	for i, r := range flat {
		if r.kind != reConcat {
			n = 0
			break
		}
		if i == 0 {
			n = len(r.subs)
		}
		k := 0
		for k < n && k < len(r.subs) && r.subs[k].equal(flat[0].subs[k]) {
			k++
		}
		n = k
	}
	if n > 0 {
		rest := make([]*regex, len(flat))
		for i, r := range flat {
			rest[i] = concat(r.subs[n:])
		}
		return concat(append(slices.Clone(flat[0].subs[:n]), alternate(rest)))
	}
	return &regex{kind: reAlternate, subs: flat}
}
