package ctogo

import (
	"fmt"
	"strconv"
	"strings"
)

type kind uint8

const (
	void kind = iota // or not known yet
	boolean
	integer
	pointer
	array
	structure
	function
)

// ctype is a C type. Each declaration has its own, and those of values that
// are assigned to each other are unified: C does not say whether a pointer
// points to one object or into an array, which are *T and []T in Go, nor
// what a void pointer points to. An array pointer that moves back is a
// crt.Ptr, since a slice forgets what is before it.
type ctype struct {
	same *ctype // the type this one was unified with

	kind   kind
	bits   int
	signed bool
	char   bool // plain char: a byte that is signed when widened
	elem   *ctype
	n      int
	slice  bool // a pointer into an array
	cursor bool // ... that also moves back
	rec    *record
	params []*ctype
	result *ctype
}

type record struct {
	name   string // empty if anonymous
	fields []*field
	array  bool // Array(T)
	embeds bool // begins with the fields of an Array(T)
	global bool // needs a declaration
}

type field struct {
	name string
	t    *ctype
}

func (t *ctype) root() *ctype {
	for t.same != nil {
		t = t.same
	}
	return t
}

var (
	boolType = &ctype{kind: boolean, bits: 8}
	charType = &ctype{kind: integer, bits: 8, signed: true, char: true}
	i32      = &ctype{kind: integer, bits: 32, signed: true}
	u32      = &ctype{kind: integer, bits: 32}
	u64      = &ctype{kind: integer, bits: 64}
)

var scalars = map[string]*ctype{
	"_Bool": boolType, "bool": boolType, "char": charType,
	"signed char": {kind: integer, bits: 8, signed: true}, "unsigned char": {kind: integer, bits: 8},
	"short": {kind: integer, bits: 16, signed: true}, "unsigned short": {kind: integer, bits: 16},
	"int": i32, "unsigned int": u32,
	"long": {kind: integer, bits: 64, signed: true}, "unsigned long": u64,
	// Newer versions of Clang have names for these.
	"__size_t": u64, "__signed_size_t": {kind: integer, bits: 64, signed: true}, "__ptrdiff_t": {kind: integer, bits: 64, signed: true},
	"long long": {kind: integer, bits: 64, signed: true}, "unsigned long long": u64,
}

// unify makes a and b one type.
func unify(a, b *ctype) {
	a, b = a.root(), b.root()
	switch {
	case a == b:
	case a.kind == void && a != b:
		a.same = b
	case b.kind == void:
		b.same = a
	case a.kind != b.kind:
		fail("cannot unify %s and %s", a, b)
	case a.kind == pointer:
		b.slice = b.slice || a.slice
		b.cursor = b.cursor || a.cursor
		a.same = b
		unify(a.elem, b.elem)
	case a.kind == array:
		unify(a.elem, b.elem)
	case a.kind == structure && a.rec != b.rec, a.kind == integer && (a.bits != b.bits || a.signed != b.signed):
		fail("cannot unify %s and %s", a, b)
	}
}

// size is the size of t in C.
func (t *ctype) size() (size, align int) {
	t = t.root()
	switch t.kind {
	case boolean, integer:
		return t.bits / 8, t.bits / 8
	case pointer:
		return 8, 8
	case array:
		size, align = t.elem.size()
		return size * t.n, align
	case structure:
		align = 1
		for _, f := range t.rec.fields {
			s, a := f.t.size()
			size = (size+a-1)/a*a + s
			align = max(align, a)
		}
		return (size + align - 1) / align * align, align
	}
	fail("size of %s", t)
	return
}

// String returns t in Go.
func (t *ctype) String() string {
	t = t.root()
	switch t.kind {
	case void:
		return "struct{}"
	case boolean:
		return "bool"
	case integer:
		switch {
		case t.char:
			return "byte"
		case t.signed:
			return "int" + strconv.Itoa(t.bits)
		}
		return "uint" + strconv.Itoa(t.bits)
	case pointer:
		if t.cursor {
			return "crt.Ptr[" + t.elem.String() + "]"
		}
		if t.slice {
			return "[]" + t.elem.String()
		}
		if t.elem.root().kind == function {
			return t.elem.String()
		}
		return "*" + t.elem.String()
	case array:
		return fmt.Sprintf("[%d]%s", t.n, t.elem)
	case structure:
		switch {
		case t.rec.array:
			return "crt.Array[" + t.rec.fields[0].t.root().elem.String() + "]"
		case t.rec.name != "":
			return t.rec.name
		}
		return t.rec.body()
	}
	params := make([]string, len(t.params))
	for i, p := range t.params {
		params[i] = p.String()
	}
	s := "func(" + strings.Join(params, ", ") + ")"
	if t.result.root().kind != void {
		s += " " + t.result.String()
	}
	return s
}

func (r *record) body() string {
	var b strings.Builder
	b.WriteString("struct {\n")
	fields := r.fields
	if r.embeds {
		fmt.Fprintf(&b, "crt.Array[%s]\n", fields[0].t.root().elem)
		fields = fields[3:]
	}
	for _, f := range fields {
		fmt.Fprintf(&b, "%s %s\n", f.name, f.t)
	}
	b.WriteString("}")
	return b.String()
}

// parseType makes a new type from its spelling.
func (g *gen) parseType(s string) *ctype {
	s, _, _ = strings.Cut(s, " __attribute__")
	s = strings.TrimSpace(s)
	for _, q := range []string{"const", "volatile", "restrict"} {
		if r, ok := strings.CutSuffix(s, q); ok && r != "" && (r[len(r)-1] == ' ' || r[len(r)-1] == '*') {
			return g.parseType(r)
		}
		if r, ok := strings.CutPrefix(s, q+" "); ok {
			return g.parseType(r)
		}
	}
	if t := scalars[s]; t != nil {
		return t
	}
	if s == "void" {
		return new(ctype)
	}
	if i := strings.IndexByte(s, '('); i > 0 && strings.HasPrefix(s[i:], "(*") {
		j := i + strings.IndexByte(s[i:], ')')
		return &ctype{kind: pointer, elem: g.parseType(s[:i] + s[j+1:])}
	}
	if strings.HasSuffix(s, "*") {
		return &ctype{kind: pointer, elem: g.parseType(s[:len(s)-1])}
	}
	if strings.HasSuffix(s, "]") {
		// The first bound is the outermost.
		i := strings.LastIndexByte(s, '[')
		for i > 0 && s[i-1] == ']' {
			i = strings.LastIndexByte(s[:i], '[')
		}
		j := i + strings.IndexByte(s[i:], ']')
		n, err := strconv.Atoi(s[i+1 : j])
		if err != nil {
			fail("array type %s", s)
		}
		return &ctype{kind: array, n: n, elem: g.parseType(s[:i] + s[j+1:])}
	}
	if strings.HasSuffix(s, ")") && !strings.Contains(s, "(unnamed") {
		i := strings.IndexByte(s, '(')
		t := &ctype{kind: function, result: g.parseType(s[:i])}
		if args := s[i+1 : len(s)-1]; args != "void" && args != "" {
			for a := range strings.SplitSeq(args, ",") {
				if strings.TrimSpace(a) != "..." {
					t.params = append(t.params, g.parseType(a))
				}
			}
		}
		return t
	}
	if d := g.typedefs[s]; d != nil {
		return d()
	}
	fail("unknown type %s", s)
	return nil
}
