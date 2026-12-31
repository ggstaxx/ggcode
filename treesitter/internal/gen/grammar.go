package gen

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

type variableKind uint8

const (
	varHidden variableKind = iota
	varAuxiliary
	varAnonymous
	varNamed
)

func (k variableKind) visible() bool { return k == varNamed || k == varAnonymous }

type variable struct {
	name string
	kind variableKind
	rule *rule
}

type precedenceEntry struct {
	symbol bool // names a rule rather than a precedence
	name   string
}

type wordSet struct {
	name  string
	words []*rule
}

// inputGrammar is grammar.json after its rules are parsed.
type inputGrammar struct {
	name       string
	variables  []variable
	extras     []*rule
	conflicts  [][]string
	orderings  [][]precedenceEntry
	externals  []*rule
	inline     []string
	supertypes []string
	word       string
	reserved   []wordSet
}

// ordered decodes a JSON object keeping its key order: rule order decides
// symbol numbering and tie-breaks between tokens.
type ordered []struct {
	Key   string
	Value json.RawMessage
}

func (o *ordered) UnmarshalJSON(b []byte) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	if t, err := dec.Token(); err != nil {
		return err
	} else if t != json.Delim('{') {
		return fmt.Errorf("expected an object, got %v", t)
	}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return err
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return err
		}
		*o = append(*o, struct {
			Key   string
			Value json.RawMessage
		}{t.(string), v})
	}
	return nil
}

type jsonRule struct {
	Type    string          `json:"type"`
	Name    string          `json:"name"`
	Named   bool            `json:"named"`
	Value   json.RawMessage `json:"value"`
	Flags   string          `json:"flags"`
	Content *jsonRule       `json:"content"`
	Members []*jsonRule     `json:"members"`
	Context string          `json:"context_name"`
}

type jsonGrammar struct {
	Name        string        `json:"name"`
	Word        string        `json:"word"`
	Rules       ordered       `json:"rules"`
	Precedences [][]*jsonRule `json:"precedences"`
	Conflicts   [][]string    `json:"conflicts"`
	Externals   []*jsonRule   `json:"externals"`
	Extras      []*jsonRule   `json:"extras"`
	Inline      []string      `json:"inline"`
	Supertypes  []string      `json:"supertypes"`
	Reserved    ordered       `json:"reserved"`
}

func parseGrammar(data []byte) (*inputGrammar, error) {
	var j jsonGrammar
	if err := json.Unmarshal(data, &j); err != nil {
		return nil, err
	}
	g := &inputGrammar{
		name: j.Name, word: j.Word, conflicts: j.Conflicts,
		inline: j.Inline, supertypes: j.Supertypes,
	}
	for _, e := range j.Extras {
		r, err := e.rule(false)
		if err != nil {
			return nil, fmt.Errorf("extras: %w", err)
		}
		if r.kind == ruleString && r.text == "" {
			return nil, errors.New("extras must not contain empty strings")
		}
		g.extras = append(g.extras, r)
	}
	for _, e := range j.Externals {
		r, err := e.rule(false)
		if err != nil {
			return nil, fmt.Errorf("externals: %w", err)
		}
		g.externals = append(g.externals, r)
	}
	for _, list := range j.Precedences {
		var ordering []precedenceEntry
		for _, e := range list {
			switch e.Type {
			case "STRING":
				s, err := e.text()
				if err != nil {
					return nil, err
				}
				ordering = append(ordering, precedenceEntry{name: s})
			case "SYMBOL":
				ordering = append(ordering, precedenceEntry{symbol: true, name: e.Name})
			default:
				return nil, fmt.Errorf("precedences: unexpected %s", e.Type)
			}
		}
		g.orderings = append(g.orderings, ordering)
	}
	for _, kv := range j.Rules {
		var jr jsonRule
		if err := json.Unmarshal(kv.Value, &jr); err != nil {
			return nil, fmt.Errorf("rule %s: %w", kv.Key, err)
		}
		r, err := jr.rule(false)
		if err != nil {
			return nil, fmt.Errorf("rule %s: %w", kv.Key, err)
		}
		g.variables = append(g.variables, variable{kv.Key, varNamed, r})
	}
	for _, kv := range j.Reserved {
		var words []*jsonRule
		if err := json.Unmarshal(kv.Value, &words); err != nil {
			return nil, fmt.Errorf("reserved %s: %w", kv.Key, err)
		}
		set := wordSet{name: kv.Key}
		for _, w := range words {
			r, err := w.rule(false)
			if err != nil {
				return nil, fmt.Errorf("reserved %s: %w", kv.Key, err)
			}
			set.words = append(set.words, r)
		}
		g.reserved = append(g.reserved, set)
	}
	if len(g.variables) == 0 {
		return nil, errors.New("grammar has no rules")
	}
	g.dropUnused()
	return g, nil
}

func (j *jsonRule) text() (string, error) {
	var s string
	err := json.Unmarshal(j.Value, &s)
	return s, err
}

func (j *jsonRule) precedence() (precedence, error) {
	var n int
	if json.Unmarshal(j.Value, &n) == nil {
		return precedence{kind: precInteger, value: n}, nil
	}
	s, err := j.text()
	return precedence{kind: precName, name: s}, err
}

func (j *jsonRule) rule(inToken bool) (*rule, error) {
	if j == nil {
		return nil, errors.New("missing rule content")
	}
	switch j.Type {
	case "BLANK":
		return blank, nil
	case "STRING":
		s, err := j.text()
		return &rule{kind: ruleString, text: s}, err
	case "PATTERN":
		s, err := j.text()
		r := &rule{kind: rulePattern, text: s}
		if strings.Contains(j.Flags, "i") {
			r.flags = "i"
		}
		return r, err
	case "SYMBOL":
		if inToken {
			return nil, fmt.Errorf("unexpected rule %q in token()", j.Name)
		}
		return &rule{kind: ruleNamed, text: j.Name}, nil
	case "CHOICE", "SEQ":
		subs := make([]*rule, len(j.Members))
		for i, m := range j.Members {
			r, err := m.rule(inToken)
			if err != nil {
				return nil, err
			}
			subs[i] = r
		}
		if j.Type == "SEQ" {
			return seq(subs...), nil
		}
		return choice(subs...), nil
	}
	isToken := j.Type == "TOKEN" || j.Type == "IMMEDIATE_TOKEN"
	r, err := j.Content.rule(inToken || isToken)
	if err != nil {
		return nil, err
	}
	switch j.Type {
	case "REPEAT1":
		return repeat(r), nil
	case "REPEAT":
		return choice(repeat(r), blank), nil
	case "FIELD":
		return annotate(r, func(m *metadata) { m.field = j.Name }), nil
	case "ALIAS":
		s, err := j.text()
		return annotate(r, func(m *metadata) { m.alias = alias{true, s, j.Named} }), err
	case "TOKEN":
		return annotate(r, func(m *metadata) { m.token = true }), nil
	case "IMMEDIATE_TOKEN":
		return annotate(r, func(m *metadata) { m.token, m.main = true, true }), nil
	case "RESERVED":
		return &rule{kind: ruleReserved, text: j.Context, subs: []*rule{r}}, nil
	case "PREC_DYNAMIC":
		var n int
		err := json.Unmarshal(j.Value, &n)
		return annotate(r, func(m *metadata) { m.dynamic = n }), err
	case "PREC", "PREC_LEFT", "PREC_RIGHT":
		p, err := j.precedence()
		return annotate(r, func(m *metadata) {
			m.prec = p
			switch j.Type {
			case "PREC_LEFT":
				m.assoc = assocLeft
			case "PREC_RIGHT":
				m.assoc = assocRight
			}
		}), err
	}
	return nil, fmt.Errorf("unknown rule type %q", j.Type)
}

// references reports the names r refers to. A rule in externals names itself,
// so its top level does not count as a reference.
func (r *rule) references(skipTop bool, f func(string)) {
	switch r.kind {
	case ruleNamed:
		if !skipTop {
			f(r.text)
		}
	case ruleMetadata, ruleReserved:
		r.sub().references(skipTop, f)
	default:
		for _, s := range r.subs {
			s.references(false, f)
		}
	}
}

func (r *rule) refersTo(name string, isExternal bool) bool {
	found := false
	r.references(isExternal, func(n string) { found = found || n == name })
	return found
}

// dropUnused removes rules that cannot be reached from the start rule, the
// word token, extras, externals or reserved words, and every mention of them.
func (g *inputGrammar) dropUnused() {
	byName := map[string]*rule{}
	for _, v := range g.variables {
		byName[v.name] = v.rule
	}
	stack := []string{g.variables[0].name}
	push := func(n string) { stack = append(stack, n) }
	if g.word != "" {
		push(g.word)
	}
	for _, r := range g.extras {
		r.references(false, push)
	}
	for _, r := range g.externals {
		r.references(true, push)
	}
	for _, set := range g.reserved {
		for _, r := range set.words {
			r.references(false, push)
		}
	}
	used := map[string]bool{}
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if used[n] {
			continue
		}
		used[n] = true
		if r := byName[n]; r != nil {
			r.references(false, push)
		}
	}
	for _, v := range g.variables {
		if used[v.name] {
			continue
		}
		n := v.name
		is := func(s string) bool { return s == n }
		g.conflicts = slices.DeleteFunc(g.conflicts, func(c []string) bool { return slices.Contains(c, n) })
		g.supertypes = slices.DeleteFunc(g.supertypes, is)
		g.inline = slices.DeleteFunc(g.inline, is)
		g.extras = slices.DeleteFunc(g.extras, func(r *rule) bool { return r.refersTo(n, true) })
		g.externals = slices.DeleteFunc(g.externals, func(r *rule) bool { return r.refersTo(n, true) })
		g.orderings = slices.DeleteFunc(g.orderings, func(l []precedenceEntry) bool {
			return slices.Contains(l, precedenceEntry{true, n})
		})
		for i := range g.reserved {
			g.reserved[i].words = slices.DeleteFunc(g.reserved[i].words, func(r *rule) bool { return r.refersTo(n, false) })
		}
	}
	g.variables = slices.DeleteFunc(g.variables, func(v variable) bool { return !used[v.name] })
}

// validate rejects undeclared or contradictory named precedences, and rules
// that can derive themselves without consuming anything.
func (g *inputGrammar) validate() error {
	declared := map[string]bool{}
	type pair struct{ a, b precedenceEntry }
	before := map[pair]bool{}
	for _, list := range g.orderings {
		for i, a := range list {
			if !a.symbol {
				declared[a.name] = true
			}
			for _, b := range list[i+1:] {
				if a != b {
					before[pair{a, b}] = true
				}
			}
		}
	}
	for p := range before {
		if before[pair{p.b, p.a}] {
			return fmt.Errorf("conflicting orderings for precedences %s and %s", p.a.name, p.b.name)
		}
	}
	var check func(name string, r *rule) error
	check = func(name string, r *rule) error {
		if r.kind == ruleMetadata && r.meta.prec.kind == precName && !declared[r.meta.prec.name] {
			return fmt.Errorf("undeclared precedence %q in rule %q", r.meta.prec.name, name)
		}
		for _, s := range r.subs {
			if err := check(name, s); err != nil {
				return err
			}
		}
		return nil
	}
	unit := map[string][]string{}
	var units func(owner string, r *rule)
	units = func(owner string, r *rule) {
		switch r.kind {
		case ruleNamed:
			if r.text != owner {
				unit[owner] = append(unit[owner], r.text)
			}
		case ruleChoice, ruleMetadata:
			for _, s := range r.subs {
				units(owner, s)
			}
		}
	}
	for _, v := range g.variables {
		if err := check(v.name, v.rule); err != nil {
			return err
		}
		units(v.name, v.rule)
	}
	state := map[string]int{} // 1 = on the current path, 2 = finished
	var path []string
	var visit func(string) error
	visit = func(n string) error {
		path = append(path, n)
		defer func() { path = path[:len(path)-1] }()
		if state[n] == 1 {
			return fmt.Errorf("indirectly recursive rule: %s", strings.Join(path[slices.Index(path, n):], " -> "))
		}
		if state[n] == 2 {
			return nil
		}
		state[n] = 1
		for _, m := range unit[n] {
			if err := visit(m); err != nil {
				return err
			}
		}
		state[n] = 2
		return nil
	}
	for _, v := range g.variables {
		if err := visit(v.name); err != nil {
			return err
		}
	}
	return nil
}
