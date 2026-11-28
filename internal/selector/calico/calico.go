// Package calico parses Calico's selector expression language into a
// model.Matcher.
//
// Grammar (precedence: ! binds tighter than &&, which binds tighter than ||):
//
//	expr    := and ( "||" and )*
//	and     := unary ( "&&" unary )*
//	unary   := "!" unary | primary
//	primary := "(" expr ")" | "all()" | "global()" | "has(" label ")"
//	         | label "==" string | label "!=" string
//	         | label "in" set | label "not" "in" set | label "notin" set
//	         | label "contains" string
//	         | label "starts" "with" string | label "ends" "with" string
//	         | label "startswith" string | label "endswith" string
//	set     := "{" [ string ( "," string )* ] "}"
//
// Strings use single or double quotes. An empty expression matches everything.
package calico

import (
	"fmt"
	"sort"
	"strings"

	"github.com/mrthankyou/kubectl-dangling/internal/model"
)

// Parse converts a Calico selector expression into a matcher.
func Parse(expr string) (model.Matcher, error) {
	toks, err := lex(expr)
	if err != nil {
		return nil, err
	}
	if len(toks) == 1 { // only EOF
		return &sel{root: allNode{}, src: ""}, nil
	}
	p := &parser{toks: toks}
	n, err := p.parseOr()
	if err != nil {
		return nil, err
	}
	if t := p.peek(); t.kind != tEOF {
		return nil, fmt.Errorf("unexpected %s at position %d", t, t.pos)
	}
	return &sel{root: n, src: strings.TrimSpace(expr)}, nil
}

type sel struct {
	root node
	src  string
}

func (s *sel) Matches(l map[string]string) bool { return s.root.eval(l) }
func (s *sel) String() string {
	if s.src == "" {
		return "all()"
	}
	return s.src
}
func (s *sel) RequiredKeys() []string {
	keys := s.root.required()
	sort.Strings(keys)
	return keys
}
func (s *sel) RequiredPairs() [][2]string { return s.root.pairs() }
func (s *sel) Empty() bool {
	_, ok := s.root.(allNode)
	return ok
}

// ---- AST ----

type node interface {
	eval(map[string]string) bool
	required() []string
	pairs() [][2]string
}

type allNode struct{}

func (allNode) eval(map[string]string) bool { return true }
func (allNode) required() []string          { return nil }
func (allNode) pairs() [][2]string          { return nil }

type hasNode struct{ key string }

func (n hasNode) eval(l map[string]string) bool { _, ok := l[n.key]; return ok }
func (n hasNode) required() []string            { return []string{n.key} }
func (n hasNode) pairs() [][2]string            { return nil }

type cmpNode struct {
	key, op, val string // op: == != contains startswith endswith
}

func (n cmpNode) eval(l map[string]string) bool {
	v, ok := l[n.key]
	switch n.op {
	case "==":
		return ok && v == n.val
	case "!=":
		return !ok || v != n.val
	case "contains":
		return ok && strings.Contains(v, n.val)
	case "startswith":
		return ok && strings.HasPrefix(v, n.val)
	default:
		return ok && strings.HasSuffix(v, n.val)
	}
}
func (n cmpNode) required() []string {
	if n.op == "!=" {
		return nil
	}
	return []string{n.key}
}
func (n cmpNode) pairs() [][2]string {
	if n.op == "==" {
		return [][2]string{{n.key, n.val}}
	}
	return nil
}

type inNode struct {
	key    string
	vals   map[string]bool
	negate bool
}

func (n inNode) eval(l map[string]string) bool {
	v, ok := l[n.key]
	if n.negate {
		return !ok || !n.vals[v]
	}
	return ok && n.vals[v]
}
func (n inNode) required() []string {
	if n.negate {
		return nil
	}
	return []string{n.key}
}
func (n inNode) pairs() [][2]string {
	if !n.negate && len(n.vals) == 1 {
		for v := range n.vals {
			return [][2]string{{n.key, v}}
		}
	}
	return nil
}

type notNode struct{ x node }

func (n notNode) eval(l map[string]string) bool { return !n.x.eval(l) }
func (n notNode) required() []string            { return nil }
func (n notNode) pairs() [][2]string            { return nil }

type andNode struct{ l, r node }

func (n andNode) eval(l map[string]string) bool { return n.l.eval(l) && n.r.eval(l) }
func (n andNode) required() []string            { return union(n.l.required(), n.r.required()) }
func (n andNode) pairs() [][2]string            { return append(n.l.pairs(), n.r.pairs()...) }

type orNode struct{ l, r node }

func (n orNode) eval(l map[string]string) bool { return n.l.eval(l) || n.r.eval(l) }
func (n orNode) required() []string            { return intersect(n.l.required(), n.r.required()) }
func (n orNode) pairs() [][2]string            { return nil }

func union(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, k := range append(append([]string{}, a...), b...) {
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out
}

func intersect(a, b []string) []string {
	in := map[string]bool{}
	for _, k := range a {
		in[k] = true
	}
	var out []string
	for _, k := range b {
		if in[k] {
			in[k] = false
			out = append(out, k)
		}
	}
	return out
}

// ---- lexer ----

type tokKind int

const (
	tEOF tokKind = iota
	tIdent
	tString
	tLParen
	tRParen
	tLBrace
	tRBrace
	tComma
	tEq
	tNe
	tNot
	tAnd
	tOr
)

type token struct {
	kind tokKind
	text string
	pos  int
}

func (t token) String() string {
	switch t.kind {
	case tEOF:
		return "end of selector"
	case tString:
		return fmt.Sprintf("string %q", t.text)
	default:
		return fmt.Sprintf("%q", t.text)
	}
}

func isIdentChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
		c == '_' || c == '-' || c == '.' || c == '/'
}

func lex(s string) ([]token, error) {
	var toks []token
	i := 0
	for i < len(s) {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == '(':
			toks = append(toks, token{tLParen, "(", i})
			i++
		case c == ')':
			toks = append(toks, token{tRParen, ")", i})
			i++
		case c == '{':
			toks = append(toks, token{tLBrace, "{", i})
			i++
		case c == '}':
			toks = append(toks, token{tRBrace, "}", i})
			i++
		case c == ',':
			toks = append(toks, token{tComma, ",", i})
			i++
		case c == '=':
			if i+1 >= len(s) || s[i+1] != '=' {
				return nil, fmt.Errorf("expected \"==\" at position %d", i)
			}
			toks = append(toks, token{tEq, "==", i})
			i += 2
		case c == '!':
			if i+1 < len(s) && s[i+1] == '=' {
				toks = append(toks, token{tNe, "!=", i})
				i += 2
			} else {
				toks = append(toks, token{tNot, "!", i})
				i++
			}
		case c == '&':
			if i+1 >= len(s) || s[i+1] != '&' {
				return nil, fmt.Errorf("expected \"&&\" at position %d", i)
			}
			toks = append(toks, token{tAnd, "&&", i})
			i += 2
		case c == '|':
			if i+1 >= len(s) || s[i+1] != '|' {
				return nil, fmt.Errorf("expected \"||\" at position %d", i)
			}
			toks = append(toks, token{tOr, "||", i})
			i += 2
		case c == '\'' || c == '"':
			end := strings.IndexByte(s[i+1:], c)
			if end < 0 {
				return nil, fmt.Errorf("unterminated string starting at position %d", i)
			}
			toks = append(toks, token{tString, s[i+1 : i+1+end], i})
			i += end + 2
		case isIdentChar(c):
			j := i
			for j < len(s) && isIdentChar(s[j]) {
				j++
			}
			toks = append(toks, token{tIdent, s[i:j], i})
			i = j
		default:
			return nil, fmt.Errorf("unexpected character %q at position %d", c, i)
		}
	}
	return append(toks, token{tEOF, "", len(s)}), nil
}

// ---- parser ----

type parser struct {
	toks []token
	i    int
}

func (p *parser) peek() token { return p.toks[p.i] }
func (p *parser) next() token {
	t := p.toks[p.i]
	if t.kind != tEOF {
		p.i++
	}
	return t
}

func (p *parser) expect(k tokKind, what string) (token, error) {
	t := p.next()
	if t.kind != k {
		return t, fmt.Errorf("expected %s but found %s at position %d", what, t, t.pos)
	}
	return t, nil
}

func (p *parser) expectWord(w string) error {
	t := p.next()
	if t.kind != tIdent || t.text != w {
		return fmt.Errorf("expected %q but found %s at position %d", w, t, t.pos)
	}
	return nil
}

func (p *parser) parseOr() (node, error) {
	l, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	for p.peek().kind == tOr {
		p.next()
		r, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		l = orNode{l, r}
	}
	return l, nil
}

func (p *parser) parseAnd() (node, error) {
	l, err := p.parseUnary()
	if err != nil {
		return nil, err
	}
	for p.peek().kind == tAnd {
		p.next()
		r, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		l = andNode{l, r}
	}
	return l, nil
}

func (p *parser) parseUnary() (node, error) {
	if p.peek().kind == tNot {
		p.next()
		x, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return notNode{x}, nil
	}
	return p.parsePrimary()
}

func (p *parser) parsePrimary() (node, error) {
	t := p.next()
	switch t.kind {
	case tLParen:
		n, err := p.parseOr()
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(tRParen, "\")\""); err != nil {
			return nil, err
		}
		return n, nil
	case tIdent:
		// Function forms: all(), global(), has(label).
		if p.peek().kind == tLParen {
			switch t.text {
			case "all", "global":
				p.next()
				if _, err := p.expect(tRParen, "\")\""); err != nil {
					return nil, err
				}
				return allNode{}, nil
			case "has":
				p.next()
				k, err := p.expect(tIdent, "a label name")
				if err != nil {
					return nil, err
				}
				if _, err := p.expect(tRParen, "\")\""); err != nil {
					return nil, err
				}
				return hasNode{k.text}, nil
			default:
				return nil, fmt.Errorf("unknown function %q at position %d", t.text, t.pos)
			}
		}
		return p.parseComparison(t)
	default:
		return nil, fmt.Errorf("unexpected %s at position %d", t, t.pos)
	}
}

func (p *parser) parseComparison(label token) (node, error) {
	opTok := p.next()
	switch opTok.kind {
	case tEq, tNe:
		v, err := p.expect(tString, "a quoted string")
		if err != nil {
			return nil, err
		}
		return cmpNode{label.text, opTok.text, v.text}, nil
	case tIdent:
		switch opTok.text {
		case "in":
			vals, err := p.parseSet()
			if err != nil {
				return nil, err
			}
			return inNode{label.text, vals, false}, nil
		case "not", "notin": // Calico accepts "notin", "startswith" and "endswith" too
			if opTok.text == "not" {
				if err := p.expectWord("in"); err != nil {
					return nil, err
				}
			}
			vals, err := p.parseSet()
			if err != nil {
				return nil, err
			}
			return inNode{label.text, vals, true}, nil
		case "contains":
			v, err := p.expect(tString, "a quoted string")
			if err != nil {
				return nil, err
			}
			return cmpNode{label.text, "contains", v.text}, nil
		case "starts", "ends", "startswith", "endswith":
			op := opTok.text
			if !strings.HasSuffix(op, "with") {
				if err := p.expectWord("with"); err != nil {
					return nil, err
				}
				op += "with"
			}
			v, err := p.expect(tString, "a quoted string")
			if err != nil {
				return nil, err
			}
			return cmpNode{label.text, op, v.text}, nil
		}
	}
	return nil, fmt.Errorf("expected an operator after label %q but found %s at position %d", label.text, opTok, opTok.pos)
}

func (p *parser) parseSet() (map[string]bool, error) {
	if _, err := p.expect(tLBrace, "\"{\""); err != nil {
		return nil, err
	}
	vals := map[string]bool{}
	if p.peek().kind == tRBrace {
		p.next()
		return vals, nil
	}
	for {
		v, err := p.expect(tString, "a quoted string")
		if err != nil {
			return nil, err
		}
		vals[v.text] = true
		t := p.next()
		if t.kind == tRBrace {
			return vals, nil
		}
		if t.kind != tComma {
			return nil, fmt.Errorf("expected \",\" or \"}\" but found %s at position %d", t, t.pos)
		}
	}
}

// UsesKeyPrefix reports whether a parsed Calico selector names a label key
// starting with prefix anywhere (values do not count).
func UsesKeyPrefix(m model.Matcher, prefix string) bool {
	s, ok := m.(*sel)
	return ok && keyPrefix(s.root, prefix)
}

func keyPrefix(n node, prefix string) bool {
	switch n := n.(type) {
	case hasNode:
		return strings.HasPrefix(n.key, prefix)
	case cmpNode:
		return strings.HasPrefix(n.key, prefix)
	case inNode:
		return strings.HasPrefix(n.key, prefix)
	case notNode:
		return keyPrefix(n.x, prefix)
	case andNode:
		return keyPrefix(n.l, prefix) || keyPrefix(n.r, prefix)
	case orNode:
		return keyPrefix(n.l, prefix) || keyPrefix(n.r, prefix)
	}
	return false
}

// MatchesNothingOnPurpose reports whether expr is a deliberate "match
// nothing" selector: "!all()" (or "!global()"), with any spacing or
// parentheses. Calico's docs use it to disable an IPPool or a peering.
func MatchesNothingOnPurpose(expr string) bool {
	s := strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '(' || r == ')' {
			return -1
		}
		return r
	}, expr)
	return s == "!all" || s == "!global"
}
