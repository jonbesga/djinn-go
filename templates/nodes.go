package templates

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"
)

type node interface {
	render(b *strings.Builder, c *Context) error
}

func renderAll(b *strings.Builder, c *Context, nodes []node) error {
	for _, n := range nodes {
		if err := n.render(b, c); err != nil {
			return err
		}
	}
	return nil
}

// scoped renders nodes in a new variable scope.
func scoped(b *strings.Builder, c *Context, vars Vars, nodes []node) error {
	depth := len(c.scopes)
	c.push(vars)
	defer func() { c.scopes = c.scopes[:depth] }()
	return renderAll(b, c, nodes)
}

type textNode string

func (n textNode) render(b *strings.Builder, _ *Context) error { b.WriteString(string(n)); return nil }

type varNode struct {
	expr *expression
	pos  position
}

func (n *varNode) render(b *strings.Builder, c *Context) error {
	v, err := n.expr.eval(c)
	if err != nil {
		return n.pos.wrap(err)
	}
	b.WriteString(c.output(v))
	return nil
}

type blockNode struct {
	name  string
	nodes []node
}

func (n *blockNode) render(b *strings.Builder, c *Context) error {
	chain := c.blocks[n.name]
	if len(chain) == 0 {
		chain = []*blockNode{n}
	}
	return renderBlock(b, c, chain)
}

func renderBlock(b *strings.Builder, c *Context, chain []*blockNode) error {
	super := func() (Safe, error) {
		if len(chain) == 1 {
			return "", nil
		}
		var sb strings.Builder
		err := renderBlock(&sb, c, chain[1:])
		return Safe(sb.String()), err
	}
	return scoped(b, c, Vars{"block": map[string]any{"super": super}}, chain[0].nodes)
}

type includeNode struct {
	name *expression
	with map[string]*expression
	only bool
	pos  position
}

func evalAll(c *Context, exprs map[string]*expression) (Vars, error) {
	vars := Vars{}
	for k, e := range exprs {
		v, err := e.eval(c)
		if err != nil {
			return nil, err
		}
		vars[k] = v
	}
	return vars, nil
}

func (n *includeNode) render(b *strings.Builder, c *Context) error {
	if c.depth > 50 {
		return n.pos.wrap(fmt.Errorf("includes are nested too deeply"))
	}
	name, err := n.name.eval(c)
	if err != nil {
		return n.pos.wrap(err)
	}
	t, err := c.engine.Get(toString(name))
	if err != nil {
		return n.pos.wrap(err)
	}
	vars, err := evalAll(c, n.with)
	if err != nil {
		return n.pos.wrap(err)
	}
	inner := &Context{engine: c.engine, escape: c.escape, depth: c.depth + 1, scopes: []Vars{vars}}
	if !n.only {
		inner.scopes = append(slices.Clone(c.scopes), vars)
	}
	return t.render(b, inner)
}

type branch struct {
	cond  boolExpr // nil for else
	nodes []node
}

type ifNode struct {
	branches []branch
	pos      position
}

func (n *ifNode) render(b *strings.Builder, c *Context) error {
	for _, br := range n.branches {
		if br.cond != nil {
			v, err := br.cond(c)
			if err != nil {
				return n.pos.wrap(err)
			}
			if !Truthy(v) {
				continue
			}
		}
		return renderAll(b, c, br.nodes)
	}
	return nil
}

type forNode struct {
	names    []string
	items    *expression
	reversed bool
	body     []node
	empty    []node
	pos      position
}

func (n *forNode) render(b *strings.Builder, c *Context) error {
	v, err := n.items.eval(c)
	if err != nil {
		return n.pos.wrap(err)
	}
	items, err := toSlice(v)
	if err != nil {
		return n.pos.wrap(fmt.Errorf("cannot loop over %s: %w", n.items.src, err))
	}
	if len(items) == 0 {
		return renderAll(b, c, n.empty)
	}
	if n.reversed {
		slices.Reverse(items)
	}
	parent := c.Get("forloop")
	for i, item := range items {
		vars := Vars{"forloop": map[string]any{
			"counter": i + 1, "counter0": i,
			"revcounter": len(items) - i, "revcounter0": len(items) - i - 1,
			"first": i == 0, "last": i == len(items)-1, "parentloop": parent,
		}}
		if len(n.names) == 1 {
			vars[n.names[0]] = item
		} else {
			parts, err := toSlice(item)
			if err != nil || len(parts) != len(n.names) {
				return n.pos.wrap(fmt.Errorf("cannot unpack %T into %d variables", item, len(n.names)))
			}
			for j, name := range n.names {
				vars[name] = parts[j]
			}
		}
		if err := scoped(b, c, vars, n.body); err != nil {
			return err
		}
	}
	return nil
}

type withNode struct {
	vars  map[string]*expression
	nodes []node
	pos   position
}

func (n *withNode) render(b *strings.Builder, c *Context) error {
	vars, err := evalAll(c, n.vars)
	if err != nil {
		return n.pos.wrap(err)
	}
	return scoped(b, c, vars, n.nodes)
}

type escapeNode struct {
	on    bool
	nodes []node
}

func (n *escapeNode) render(b *strings.Builder, c *Context) error {
	old := c.escape
	c.escape = n.on
	defer func() { c.escape = old }()
	return renderAll(b, c, n.nodes)
}

type cycleNode struct {
	values []*expression
	pos    position
}

func (n *cycleNode) render(b *strings.Builder, c *Context) error {
	i := 0
	if loop, ok := c.Get("forloop").(map[string]any); ok {
		i, _ = loop["counter0"].(int)
	}
	v, err := n.values[i%len(n.values)].eval(c)
	if err != nil {
		return n.pos.wrap(err)
	}
	b.WriteString(c.output(v))
	return nil
}

type funcNode struct {
	fn     TagFunc
	name   string
	args   []*expression
	kwargs map[string]*expression
	as     string
	pos    position
}

func (n *funcNode) render(b *strings.Builder, c *Context) error {
	args := make([]any, len(n.args))
	for i, e := range n.args {
		var err error
		if args[i], err = e.eval(c); err != nil {
			return n.pos.wrap(err)
		}
	}
	kwargs, err := evalAll(c, n.kwargs)
	if err != nil {
		return n.pos.wrap(err)
	}
	v, err := n.fn(c, args, kwargs)
	if err != nil {
		return n.pos.wrap(fmt.Errorf("%s: %w", n.name, err))
	}
	if n.as != "" {
		c.set(n.as, v)
		return nil
	}
	b.WriteString(c.output(v))
	return nil
}

var builtinTags = map[string]TagFunc{
	"now": func(c *Context, args []any, _ map[string]any) (any, error) {
		format := "N j, Y, P"
		if len(args) > 0 {
			format = toString(args[0])
		}
		return FormatDate(time.Now().In(c.Location()), format), nil
	},
	"firstof": func(_ *Context, args []any, _ map[string]any) (any, error) {
		for _, a := range args {
			if Truthy(a) {
				return a, nil
			}
		}
		return "", nil
	},
}

// toSlice turns anything loopable into a slice. Maps become sorted pairs.
func toSlice(v any) ([]any, error) {
	if v == nil {
		return nil, nil
	}
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Pointer && !rv.IsNil() {
		rv = rv.Elem()
	}
	switch rv.Kind() {
	case reflect.Slice, reflect.Array:
		out := make([]any, rv.Len())
		for i := range out {
			out[i] = rv.Index(i).Interface()
		}
		return out, nil
	case reflect.Map:
		keys := rv.MapKeys()
		slices.SortFunc(keys, func(a, b reflect.Value) int {
			n, _ := compare(a.Interface(), b.Interface())
			return n
		})
		out := make([]any, len(keys))
		for i, k := range keys {
			out[i] = []any{k.Interface(), rv.MapIndex(k).Interface()}
		}
		return out, nil
	case reflect.String:
		var out []any
		for _, r := range rv.String() {
			out = append(out, string(r))
		}
		return out, nil
	}
	return nil, fmt.Errorf("%T is not a list", v)
}
