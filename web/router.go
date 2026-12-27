package web

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// View handles a request. Returning an *HTTPError produces that status; any
// other error produces a 500.
type View func(*Request) (*Response, error)

// Middleware wraps a view with extra behaviour.
type Middleware func(View) View

// Route is a URL pattern, or a group of them made with Include.
type Route struct {
	pattern   string
	view      View
	name      string
	namespace string
	children  []Route
	noCSRF    bool
}

// Path maps a pattern to a view. Patterns contain converters such as
// <int:id>, <slug:slug>, <uuid:key>, <path:rest> or <name>, which matches
// anything but a slash. The name is used to build URLs and may be empty.
func Path(pattern string, view View, name string) Route {
	return Route{pattern: pattern, view: view, name: name}
}

// Include mounts routes under a prefix. With a namespace, their names become
// "namespace:name".
func Include(prefix, namespace string, routes ...Route) Route {
	return Route{pattern: prefix, namespace: namespace, children: routes}
}

// CSRFExempt turns off CSRF protection, for endpoints such as webhooks that
// authenticate callers some other way.
func (r Route) CSRFExempt() Route { r.noCSRF = true; return r }

type converter struct {
	pattern string
	check   func(string) bool
}

var converters = map[string]converter{
	"str":  {pattern: `[^/]+`},
	"int":  {pattern: `[0-9]+`, check: func(s string) bool { _, err := strconv.ParseInt(s, 10, 64); return err == nil }},
	"slug": {pattern: `[-a-zA-Z0-9_]+`},
	"uuid": {pattern: `[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`},
	"path": {pattern: `.+`},
}

type param struct {
	name string
	conv converter
	re   *regexp.Regexp
}

type entry struct {
	Pattern string
	Name    string
	view    View
	re      *regexp.Regexp
	params  []param
	pieces  []string // literal text around params; len(params)+1 long
	noCSRF  bool
}

// Match is the outcome of routing a request.
type Match struct {
	Name    string // including the namespace
	Pattern string
	Params  map[string]string
	entry   *entry
}

// Router matches paths to views and builds paths from names.
type Router struct{ entries []*entry }

// NewRouter flattens and compiles routes. The first match wins.
func NewRouter(routes ...Route) (*Router, error) {
	r := &Router{}
	return r, r.add(routes, "", "", false)
}

var paramPattern = regexp.MustCompile(`<(?:([a-z]+):)?([A-Za-z_]\w*)>`)

func (r *Router) add(routes []Route, prefix, namespace string, noCSRF bool) error {
	for _, rt := range routes {
		pattern := prefix + rt.pattern
		if strings.HasPrefix(pattern, "/") {
			return fmt.Errorf("route %q must not start with a slash", pattern)
		}
		if rt.view == nil {
			if rt.children == nil {
				return fmt.Errorf("route %q has no view", pattern)
			}
			ns := namespace
			if rt.namespace != "" {
				ns += rt.namespace + ":"
			}
			if err := r.add(rt.children, pattern, ns, noCSRF || rt.noCSRF); err != nil {
				return err
			}
			continue
		}
		e := &entry{Pattern: pattern, view: rt.view, noCSRF: noCSRF || rt.noCSRF}
		if rt.name != "" {
			e.Name = namespace + rt.name
		}
		re, pos := "^", 0
		for _, m := range paramPattern.FindAllStringSubmatchIndex(pattern, -1) {
			kind, name := "str", pattern[m[4]:m[5]]
			if m[2] >= 0 {
				kind = pattern[m[2]:m[3]]
			}
			conv, ok := converters[kind]
			if !ok {
				return fmt.Errorf("route %q: unknown converter %q", pattern, kind)
			}
			if slices.ContainsFunc(e.params, func(p param) bool { return p.name == name }) {
				return fmt.Errorf("route %q: parameter %q appears twice", pattern, name)
			}
			e.pieces = append(e.pieces, pattern[pos:m[0]])
			re += regexp.QuoteMeta(pattern[pos:m[0]]) + "(" + conv.pattern + ")"
			e.params = append(e.params, param{name, conv, regexp.MustCompile("^(?:" + conv.pattern + ")$")})
			pos = m[1]
		}
		e.pieces = append(e.pieces, pattern[pos:])
		if strings.ContainsAny(strings.Join(e.pieces, ""), "<>") {
			return fmt.Errorf("route %q: malformed parameter", pattern)
		}
		e.re = regexp.MustCompile(re + regexp.QuoteMeta(pattern[pos:]) + "$")
		r.entries = append(r.entries, e)
	}
	return nil
}

// Resolve finds the route for a path, or nil.
func (r *Router) Resolve(path string) *Match {
	path = strings.TrimPrefix(path, "/")
next:
	for _, e := range r.entries {
		m := e.re.FindStringSubmatch(path)
		if m == nil {
			continue
		}
		params := make(map[string]string, len(e.params))
		for i, p := range e.params {
			if p.conv.check != nil && !p.conv.check(m[i+1]) {
				continue next
			}
			params[p.name] = m[i+1]
		}
		return &Match{e.Name, e.Pattern, params, e}
	}
	return nil
}

// Params passes route parameters to Reverse by name.
type Params map[string]any

// Reverse builds the path of a named route from positional arguments or a
// single Params.
func (r *Router) Reverse(name string, args ...any) (string, error) {
	named, byName := Params(nil), false
	if len(args) == 1 {
		named, byName = args[0].(Params)
	}
	found := false
	for _, e := range r.entries {
		if e.Name != name {
			continue
		}
		found = true
		if path, ok := e.build(args, named, byName); ok {
			return path, nil
		}
	}
	if !found {
		return "", fmt.Errorf("no route is named %q", name)
	}
	return "", fmt.Errorf("route %q does not accept the arguments %v", name, args)
}

func (e *entry) build(args []any, named Params, byName bool) (string, bool) {
	if (byName && len(named) != len(e.params)) || (!byName && len(args) != len(e.params)) {
		return "", false
	}
	var b strings.Builder
	b.WriteString("/" + e.pieces[0])
	for i, p := range e.params {
		var v any
		if byName {
			var ok bool
			if v, ok = named[p.name]; !ok {
				return "", false
			}
		} else {
			v = args[i]
		}
		if v == nil {
			return "", false
		}
		s := fmt.Sprint(v)
		if !p.re.MatchString(s) {
			return "", false
		}
		if p.conv.pattern == `.+` {
			s = (&url.URL{Path: "/" + s}).EscapedPath()[1:]
		} else {
			s = url.PathEscape(s)
		}
		b.WriteString(s + e.pieces[i+1])
	}
	return b.String(), true
}

// Patterns lists every route as pattern and name, in matching order.
func (r *Router) Patterns() [][2]string {
	out := make([][2]string, len(r.entries))
	for i, e := range r.entries {
		out[i] = [2]string{e.Pattern, e.Name}
	}
	return out
}

// Methods restricts a view to certain HTTP methods. GET implies HEAD.
func Methods(view View, methods ...string) View {
	if slices.Contains(methods, "GET") {
		methods = append(slices.Clip(methods), "HEAD")
	}
	return func(r *Request) (*Response, error) {
		if !slices.Contains(methods, r.Method) {
			res := Text("Method not allowed.\n").WithStatus(405)
			res.Header.Set("Allow", strings.Join(methods, ", "))
			return res, nil
		}
		return view(r)
	}
}
