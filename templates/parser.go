package templates

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type tokenKind int

const (
	textToken tokenKind = iota
	varToken
	tagToken
)

type token struct {
	kind tokenKind
	text string
	raw  string
	line int
}

var tagPattern = regexp.MustCompile(`\{%.*?%\}|\{\{.*?\}\}|\{#.*?#\}`)

func lex(src string) []token {
	var out []token
	line, pos, verbatim := 1, 0, ""
	text := func(s string) {
		if s != "" {
			out = append(out, token{textToken, s, s, line})
			line += strings.Count(s, "\n")
		}
	}
	for _, m := range tagPattern.FindAllStringIndex(src, -1) {
		text(src[pos:m[0]])
		pos = m[1]
		raw := src[m[0]:m[1]]
		body := strings.TrimSpace(raw[2 : len(raw)-2])
		switch {
		case verbatim != "":
			if raw[1] == '%' && body == verbatim {
				verbatim = ""
			} else {
				text(raw)
			}
		case raw[1] == '#':
		case raw[1] == '%' && (body == "verbatim" || strings.HasPrefix(body, "verbatim ")):
			verbatim = "end" + body
		case raw[1] == '%':
			out = append(out, token{tagToken, body, raw, line})
		default:
			out = append(out, token{varToken, body, raw, line})
		}
	}
	text(src[pos:])
	return out
}

type parser struct {
	engine *Engine
	name   string
	tokens []token
	pos    int
	blocks map[string]*blockNode
	parent *expression
	open   []string // names of the enclosing block tags, for messages
}

func (p *parser) errorf(line int, format string, args ...any) error {
	return fmt.Errorf("%s:%d: %w", p.name, line, fmt.Errorf(format, args...))
}

// parse reads nodes until one of the until tags, returning that tag's words.
func (p *parser) parse(until ...string) ([]node, []string, error) {
	var nodes []node
	for p.pos < len(p.tokens) {
		t := p.tokens[p.pos]
		p.pos++
		switch t.kind {
		case textToken:
			nodes = append(nodes, textNode(t.text))
		case varToken:
			e, err := p.expression(t.text)
			if err != nil {
				return nil, nil, p.errorf(t.line, "%w", err)
			}
			nodes = append(nodes, &varNode{e, p.at(t)})
		case tagToken:
			words := split(t.text)
			if len(words) == 0 {
				return nil, nil, p.errorf(t.line, "empty tag")
			}
			if slices.Contains(until, words[0]) {
				return nodes, words, nil
			}
			n, err := p.tag(t, words)
			if err != nil {
				if strings.HasPrefix(err.Error(), p.name+":") {
					return nil, nil, err
				}
				return nil, nil, p.errorf(t.line, "%w", err)
			}
			if n != nil {
				nodes = append(nodes, n)
			}
		}
	}
	if len(until) > 0 {
		return nil, nil, fmt.Errorf("unclosed tag; expected {%% %s %%}", strings.Join(until, " %} or {% "))
	}
	return nodes, nil, nil
}

func (p *parser) at(t token) position { return position{p.name, t.line} }

type position struct {
	name string
	line int
}

func (p position) wrap(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := err.(*renderError); ok {
		return err // keep the innermost position
	}
	return &renderError{p, err}
}

type renderError struct {
	pos position
	err error
}

func (e *renderError) Error() string { return fmt.Sprintf("%s:%d: %v", e.pos.name, e.pos.line, e.err) }
func (e *renderError) Unwrap() error { return e.err }

// split breaks a tag into words, keeping quoted strings together.
func split(s string) []string {
	var out []string
	var cur strings.Builder
	quote := byte(0)
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case quote != 0:
			cur.WriteByte(ch)
			if ch == '\\' && i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
			} else if ch == quote {
				quote = 0
			}
		case ch == '"' || ch == '\'':
			quote = ch
			cur.WriteByte(ch)
		case ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r':
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteByte(ch)
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

// expression is a value with filters: post.title|lower|default:"none"
type expression struct {
	src     string
	operand operand
	filters []filterCall
}

type operand struct {
	literal any
	path    []string // set for variables
}

type filterCall struct {
	name string
	fn   FilterFunc
	arg  *operand
}

func (e *expression) eval(c *Context) (any, error) {
	v, err := e.operand.eval(c)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", e.src, err)
	}
	for _, f := range e.filters {
		var arg any
		if f.arg != nil {
			if arg, err = f.arg.eval(c); err != nil {
				return nil, fmt.Errorf("%s: %w", e.src, err)
			}
		}
		if f.name == "date" || f.name == "time" {
			v = inLocation(v, c.Location())
		}
		if v, err = f.fn(v, arg); err != nil {
			return nil, fmt.Errorf("filter %s: %w", f.name, err)
		}
	}
	return v, nil
}

func (o *operand) eval(c *Context) (any, error) {
	if o.path == nil {
		return o.literal, nil
	}
	v, err := call(c.Get(o.path[0]))
	for _, name := range o.path[1:] {
		if err != nil || v == nil {
			return nil, err
		}
		v, err = Lookup(v, name)
	}
	return v, err
}

var (
	pathPattern   = regexp.MustCompile(`^[A-Za-z_]\w*(\.\w+)*$`)
	numberPattern = regexp.MustCompile(`^-?\d+(\.\d+)?$`)
)

func parseOperand(s string) (*operand, error) {
	if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') && s[len(s)-1] == s[0] {
		// Literals are written by the template author, so they are trusted.
		return &operand{literal: Safe(strings.NewReplacer(`\\`, `\`, `\"`, `"`, `\'`, `'`).Replace(s[1 : len(s)-1]))}, nil
	}
	if numberPattern.MatchString(s) {
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return &operand{literal: n}, nil
		}
		f, err := strconv.ParseFloat(s, 64)
		return &operand{literal: f}, err
	}
	switch s {
	case "True":
		return &operand{literal: true}, nil
	case "False":
		return &operand{literal: false}, nil
	case "None":
		return &operand{}, nil
	}
	if !pathPattern.MatchString(s) {
		return nil, fmt.Errorf("cannot parse %q", s)
	}
	path := strings.Split(s, ".")
	for _, part := range path {
		if part[0] == '_' {
			return nil, fmt.Errorf("%q: names may not start with an underscore", s)
		}
	}
	return &operand{path: path}, nil
}

// cut splits s at the first sep outside quotes.
func cut(s string, sep byte) (before, after string, found bool) {
	quote := byte(0)
	for i := 0; i < len(s); i++ {
		switch {
		case quote != 0:
			if s[i] == '\\' {
				i++
			} else if s[i] == quote {
				quote = 0
			}
		case s[i] == '"' || s[i] == '\'':
			quote = s[i]
		case s[i] == sep:
			return s[:i], s[i+1:], true
		}
	}
	return s, "", false
}

func (p *parser) expression(s string) (*expression, error) {
	head, rest, more := cut(strings.TrimSpace(s), '|')
	op, err := parseOperand(strings.TrimSpace(head))
	if err != nil {
		return nil, err
	}
	e := &expression{src: s, operand: *op}
	for more {
		var part string
		part, rest, more = cut(rest, '|')
		name, arg, hasArg := cut(strings.TrimSpace(part), ':')
		f := filterCall{name: name, fn: p.engine.filters[name]}
		if f.fn == nil {
			return nil, fmt.Errorf("unknown filter %q", name)
		}
		if hasArg {
			if f.arg, err = parseOperand(arg); err != nil {
				return nil, err
			}
		}
		e.filters = append(e.filters, f)
	}
	return e, nil
}

func (p *parser) expressions(words []string) ([]*expression, error) {
	out := make([]*expression, len(words))
	for i, w := range words {
		var err error
		if out[i], err = p.expression(w); err != nil {
			return nil, err
		}
	}
	return out, nil
}

var kwargPattern = regexp.MustCompile(`^([A-Za-z]\w*)=(.+)$`)

func (p *parser) kwargs(words []string) (map[string]*expression, error) {
	out := map[string]*expression{}
	for _, w := range words {
		m := kwargPattern.FindStringSubmatch(w)
		if m == nil {
			return nil, fmt.Errorf("expected name=value, got %q", w)
		}
		e, err := p.expression(m[2])
		if err != nil {
			return nil, err
		}
		out[m[1]] = e
	}
	return out, nil
}

// body parses up to end and requires it to be there.
func (p *parser) body(end string) ([]node, error) {
	nodes, _, err := p.parse(end)
	return nodes, err
}

func (p *parser) tag(t token, words []string) (node, error) {
	args := words[1:]
	need := func(ok bool, usage string) error {
		if ok {
			return nil
		}
		return fmt.Errorf("usage: {%% %s %%}", usage)
	}
	switch words[0] {
	case "extends":
		if err := need(len(args) == 1, `extends "name.html"`); err != nil {
			return nil, err
		}
		for _, prev := range p.tokens[:p.pos-1] {
			if prev.kind != textToken || strings.TrimSpace(prev.text) != "" {
				return nil, fmt.Errorf("extends must come first in the template")
			}
		}
		var err error
		p.parent, err = p.expression(args[0])
		return nil, err

	case "block":
		if err := need(len(args) == 1, "block name"); err != nil {
			return nil, err
		}
		if p.blocks[args[0]] != nil {
			return nil, fmt.Errorf("block %q appears twice", args[0])
		}
		b := &blockNode{name: args[0]}
		p.blocks[b.name] = b
		var err error
		b.nodes, err = p.body("endblock")
		return b, err

	case "include":
		only := len(args) > 0 && args[len(args)-1] == "only"
		if only {
			args = args[:len(args)-1]
		}
		if err := need(len(args) == 1 || len(args) > 2 && args[1] == "with", `include "name.html" [with a=b] [only]`); err != nil {
			return nil, err
		}
		name, err := p.expression(args[0])
		if err != nil {
			return nil, err
		}
		n := &includeNode{name: name, only: only, pos: p.at(t)}
		if len(args) > 2 {
			n.with, err = p.kwargs(args[2:])
		}
		return n, err

	case "if":
		n := &ifNode{pos: p.at(t)}
		for {
			var cond boolExpr
			if words[0] != "else" {
				var err error
				if cond, err = p.condition(words[1:]); err != nil {
					return nil, err
				}
			}
			until := []string{"elif", "else", "endif"}
			if cond == nil {
				until = until[2:]
			}
			nodes, end, err := p.parse(until...)
			if err != nil {
				return nil, err
			}
			n.branches = append(n.branches, branch{cond, nodes})
			if words = end; end[0] == "endif" {
				return n, nil
			}
		}

	case "for":
		reversed := len(args) > 0 && args[len(args)-1] == "reversed"
		if reversed {
			args = args[:len(args)-1]
		}
		in := slices.Index(args, "in")
		if err := need(in > 0 && in == len(args)-2, "for x in items [reversed]"); err != nil {
			return nil, err
		}
		n := &forNode{reversed: reversed, pos: p.at(t)}
		for name := range strings.SplitSeq(strings.Join(args[:in], " "), ",") {
			if name = strings.TrimSpace(name); !pathPattern.MatchString(name) || strings.Contains(name, ".") {
				return nil, fmt.Errorf("bad loop variable %q", name)
			}
			n.names = append(n.names, name)
		}
		var err error
		if n.items, err = p.expression(args[len(args)-1]); err != nil {
			return nil, err
		}
		nodes, end, err := p.parse("empty", "endfor")
		if err != nil {
			return nil, err
		}
		n.body = nodes
		if end[0] == "empty" {
			n.empty, err = p.body("endfor")
		}
		return n, err

	case "with":
		vars, err := p.kwargs(args)
		if err != nil {
			return nil, err
		}
		nodes, err := p.body("endwith")
		return &withNode{vars, nodes, p.at(t)}, err

	case "autoescape":
		if err := need(len(args) == 1 && (args[0] == "on" || args[0] == "off"), "autoescape on|off"); err != nil {
			return nil, err
		}
		nodes, err := p.body("endautoescape")
		return &escapeNode{args[0] == "on", nodes}, err

	case "comment":
		// The contents may not even be valid, so skip rather than parse them.
		for p.pos < len(p.tokens) {
			next := p.tokens[p.pos]
			p.pos++
			if next.kind == tagToken && next.text == "endcomment" {
				return nil, nil
			}
		}
		return nil, fmt.Errorf("unclosed comment")

	case "cycle":
		if err := need(len(args) > 0, "cycle a b ..."); err != nil {
			return nil, err
		}
		exprs, err := p.expressions(args)
		return &cycleNode{exprs, p.at(t)}, err

	case "load": // accepted so Django templates can be reused; tags are global
		return nil, nil
	}

	fn := p.engine.tags[words[0]]
	if fn == nil {
		return nil, fmt.Errorf("unknown tag %q", words[0])
	}
	n := &funcNode{fn: fn, name: words[0], kwargs: map[string]*expression{}, pos: p.at(t)}
	if len(args) > 2 && args[len(args)-2] == "as" {
		n.as, args = args[len(args)-1], args[:len(args)-2]
	}
	for _, a := range args {
		src, key := a, ""
		if m := kwargPattern.FindStringSubmatch(a); m != nil {
			key, src = m[1], m[2]
		}
		e, err := p.expression(src)
		if err != nil {
			return nil, err
		}
		if key != "" {
			n.kwargs[key] = e
		} else {
			n.args = append(n.args, e)
		}
	}
	return n, nil
}

// Conditions, in Django's order of precedence: or, and, not, comparisons.

type boolExpr func(c *Context) (any, error)

type condParser struct {
	p     *parser
	words []string
	pos   int
}

func (p *parser) condition(words []string) (boolExpr, error) {
	cp := &condParser{p: p, words: words}
	e, err := cp.or()
	if err != nil {
		return nil, err
	}
	if cp.pos < len(words) {
		return nil, fmt.Errorf("unexpected %q in if", words[cp.pos])
	}
	return e, nil
}

func (cp *condParser) accept(words ...string) bool {
	if cp.pos+len(words) > len(cp.words) || !slices.Equal(cp.words[cp.pos:cp.pos+len(words)], words) {
		return false
	}
	cp.pos += len(words)
	return true
}

func (cp *condParser) or() (boolExpr, error) {
	left, err := cp.and()
	for err == nil && cp.accept("or") {
		l := left
		var r boolExpr
		r, err = cp.and()
		left = func(c *Context) (any, error) {
			if v, err := l(c); err != nil || Truthy(v) {
				return v, err
			}
			return r(c)
		}
	}
	return left, err
}

func (cp *condParser) and() (boolExpr, error) {
	left, err := cp.not()
	for err == nil && cp.accept("and") {
		l := left
		var r boolExpr
		r, err = cp.not()
		left = func(c *Context) (any, error) {
			if v, err := l(c); err != nil || !Truthy(v) {
				return v, err
			}
			return r(c)
		}
	}
	return left, err
}

func (cp *condParser) not() (boolExpr, error) {
	if cp.accept("not") {
		e, err := cp.not()
		return func(c *Context) (any, error) {
			v, err := e(c)
			return !Truthy(v), err
		}, err
	}
	return cp.comparison()
}

func (cp *condParser) comparison() (boolExpr, error) {
	left, err := cp.value()
	if err != nil {
		return nil, err
	}
	type op struct {
		words []string
		fn    func(a, b any) (bool, error)
	}
	negate := func(f func(a, b any) (bool, error)) func(a, b any) (bool, error) {
		return func(a, b any) (bool, error) { ok, err := f(a, b); return !ok, err }
	}
	eq := func(a, b any) (bool, error) { return equal(a, b), nil }
	order := func(test func(int) bool) func(a, b any) (bool, error) {
		return func(a, b any) (bool, error) {
			n, ok := compare(a, b)
			return ok && test(n), nil
		}
	}
	for _, o := range []op{
		{[]string{"=="}, eq}, {[]string{"!="}, negate(eq)},
		{[]string{"is", "not"}, negate(eq)}, {[]string{"is"}, eq},
		{[]string{"not", "in"}, negate(contains)}, {[]string{"in"}, contains},
		{[]string{"<="}, order(func(n int) bool { return n <= 0 })}, {[]string{"<"}, order(func(n int) bool { return n < 0 })},
		{[]string{">="}, order(func(n int) bool { return n >= 0 })}, {[]string{">"}, order(func(n int) bool { return n > 0 })},
	} {
		if !cp.accept(o.words...) {
			continue
		}
		right, err := cp.value()
		if err != nil {
			return nil, err
		}
		return func(c *Context) (any, error) {
			a, err := left(c)
			if err != nil {
				return nil, err
			}
			b, err := right(c)
			if err != nil {
				return nil, err
			}
			return o.fn(a, b)
		}, nil
	}
	return left, nil
}

func (cp *condParser) value() (boolExpr, error) {
	if cp.pos >= len(cp.words) {
		return nil, fmt.Errorf("incomplete condition in if")
	}
	e, err := cp.p.expression(cp.words[cp.pos])
	cp.pos++
	if err != nil {
		return nil, err
	}
	return e.eval, nil
}
