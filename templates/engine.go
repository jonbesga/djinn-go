// Package templates implements the Django template language: variables,
// filters, tags, inheritance and HTML autoescaping.
package templates

import (
	"errors"
	"fmt"
	"html"
	"io/fs"
	"maps"
	"reflect"
	"strings"
	"sync"
	"time"
)

// Safe is HTML that must not be escaped again. Never convert untrusted input.
type Safe string

// Vars are the variables a template is rendered with.
type Vars map[string]any

// FilterFunc transforms a value. arg is nil when the filter has no argument.
type FilterFunc func(value, arg any) (any, error)

// TagFunc implements a simple tag such as {% url 'name' arg key=value %}.
type TagFunc func(c *Context, args []any, kwargs map[string]any) (any, error)

// ErrNotFound is returned (wrapped) when no loader has a template.
var ErrNotFound = errors.New("template not found")

// Engine loads, caches and renders templates. Configure it before use.
type Engine struct {
	// Location is the time zone dates are displayed in; nil means UTC.
	Location *time.Location
	// Reload re-reads templates on every render, for development.
	Reload bool

	loaders []fs.FS
	filters map[string]FilterFunc
	tags    map[string]TagFunc

	mu    sync.RWMutex
	cache map[string]*Template
}

// New returns an engine that searches the file systems in order, so earlier
// ones can override templates of later ones.
func New(loaders ...fs.FS) *Engine {
	return &Engine{
		loaders: loaders,
		filters: maps.Clone(builtinFilters),
		tags:    maps.Clone(builtinTags),
		cache:   map[string]*Template{},
	}
}

func (e *Engine) Filter(name string, f FilterFunc) { e.filters[name] = f }
func (e *Engine) Tag(name string, f TagFunc)       { e.tags[name] = f }

// Template is a parsed template, safe for concurrent use.
type Template struct {
	name   string
	engine *Engine
	nodes  []node
	blocks map[string]*blockNode
	parent *expression // from {% extends %}
}

// Get returns a parsed template by name.
func (e *Engine) Get(name string) (*Template, error) {
	if !e.Reload {
		e.mu.RLock()
		t := e.cache[name]
		e.mu.RUnlock()
		if t != nil {
			return t, nil
		}
	}
	for _, l := range e.loaders {
		src, err := fs.ReadFile(l, name)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrInvalid) {
			continue
		}
		if err != nil {
			return nil, err
		}
		t, err := e.Parse(name, string(src))
		if err != nil {
			return nil, err
		}
		e.mu.Lock()
		e.cache[name] = t
		e.mu.Unlock()
		return t, nil
	}
	return nil, fmt.Errorf("%w: %s", ErrNotFound, name)
}

// Parse compiles template source without caching it.
func (e *Engine) Parse(name, src string) (*Template, error) {
	p := &parser{engine: e, name: name, tokens: lex(src), blocks: map[string]*blockNode{}}
	nodes, _, err := p.parse()
	if err != nil {
		return nil, err
	}
	return &Template{name, e, nodes, p.blocks, p.parent}, nil
}

// Render renders a template by name.
func (e *Engine) Render(name string, vars Vars) (string, error) {
	t, err := e.Get(name)
	if err != nil {
		return "", err
	}
	return t.Render(vars)
}

// Render executes the template.
func (t *Template) Render(vars Vars) (string, error) {
	c := &Context{engine: t.engine, scopes: []Vars{vars}, escape: true}
	var b strings.Builder
	if err := t.render(&b, c); err != nil {
		return "", err
	}
	return b.String(), nil
}

func (t *Template) render(b *strings.Builder, c *Context) error {
	for depth := 0; ; depth++ {
		if depth > 50 {
			return fmt.Errorf("%s: templates extend each other in a loop", t.name)
		}
		if t.parent == nil {
			break
		}
		for name, block := range t.blocks {
			c.blocks = setdefault(c.blocks)
			c.blocks[name] = append(c.blocks[name], block)
		}
		v, err := t.parent.eval(c)
		if err != nil {
			return err
		}
		if t, err = t.engine.Get(toString(v)); err != nil {
			return err
		}
	}
	if c.blocks != nil {
		for name, block := range t.blocks {
			c.blocks[name] = append(c.blocks[name], block)
		}
	}
	return renderAll(b, c, t.nodes)
}

func setdefault(m map[string][]*blockNode) map[string][]*blockNode {
	if m == nil {
		return map[string][]*blockNode{}
	}
	return m
}

// Context is the state of one rendering.
type Context struct {
	engine *Engine
	scopes []Vars
	blocks map[string][]*blockNode // overrides, most derived first
	escape bool
	depth  int
}

// Get finds a variable, innermost scope first. It returns nil if undefined.
func (c *Context) Get(name string) any {
	for i := len(c.scopes) - 1; i >= 0; i-- {
		if v, ok := c.scopes[i][name]; ok {
			return v
		}
	}
	return nil
}

// Location is the time zone to display dates in.
func (c *Context) Location() *time.Location {
	if c.engine.Location != nil {
		return c.engine.Location
	}
	return time.UTC
}

func (c *Context) push(v Vars) { c.scopes = append(c.scopes, v) }
func (c *Context) pop()        { c.scopes = c.scopes[:len(c.scopes)-1] }

func (c *Context) set(name string, v any) {
	top := c.scopes[len(c.scopes)-1]
	if len(c.scopes) == 1 || top == nil { // never write to the caller's map
		c.push(Vars{name: v})
		return
	}
	top[name] = v
}

// output converts a value to the text to emit, escaping it if needed.
func (c *Context) output(v any) string {
	if h, ok := v.(interface{ HTML() Safe }); ok {
		return string(h.HTML())
	}
	if s, ok := v.(Safe); ok {
		return string(s)
	}
	s := c.display(v)
	if c.escape {
		return html.EscapeString(s)
	}
	return s
}

func (c *Context) display(v any) string {
	switch t := v.(type) {
	case dateOnly:
		if rv := reflect.ValueOf(v); rv.Kind() == reflect.Pointer && rv.IsNil() {
			return "None"
		}
		return FormatDate(t.DateOnly(), "N j, Y")
	case time.Time:
		return FormatDate(t.In(c.Location()), "N j, Y, P")
	case *time.Time:
		if t == nil {
			return "None"
		}
		return c.display(*t)
	}
	return toString(v)
}
