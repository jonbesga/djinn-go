package orm

import (
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Cond is a filter condition: a Q, or a combination made with And, Or and Not.
type Cond interface {
	compile(c *compiler) (string, error)
}

// Q maps lookups to values, all of which must match:
//
//	orm.Q{"author__username": "ada", "pub_date__year": 2026}
type Q map[string]any

type group struct {
	op    string
	conds []Cond
}

type not struct{ cond Cond }

// And matches when every condition matches.
func And(conds ...Cond) Cond { return group{" AND ", conds} }

// Or matches when any condition matches.
func Or(conds ...Cond) Cond { return group{" OR ", conds} }

// Not matches when cond does not, including when it is unknown due to nulls.
func Not(cond Cond) Cond { return not{cond} }

func (q Q) compile(c *compiler) (string, error) {
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(q))
	for _, k := range keys {
		s, err := c.lookup(k, q[k])
		if err != nil {
			return "", err
		}
		parts = append(parts, s)
	}
	return joinConds(parts, " AND "), nil
}

func (g group) compile(c *compiler) (string, error) {
	parts := make([]string, 0, len(g.conds))
	for _, cond := range g.conds {
		s, err := cond.compile(c)
		if err != nil {
			return "", err
		}
		parts = append(parts, s)
	}
	if len(parts) == 0 && g.op == " OR " {
		return "1=0", nil
	}
	return joinConds(parts, g.op), nil
}

func (n not) compile(c *compiler) (string, error) {
	s, err := n.cond.compile(c)
	return "((" + s + ") IS NOT TRUE)", err
}

func joinConds(parts []string, op string) string {
	switch len(parts) {
	case 0:
		return "1=1"
	case 1:
		return parts[0]
	}
	return "(" + strings.Join(parts, op) + ")"
}

// Expr refers to a column's value inside the database.
type Expr struct {
	field string
	ops   []exprOp
}

type exprOp struct {
	op    string
	value any
}

// F refers to a field, so updates and filters can use its stored value:
//
//	qs.Update(ctx, orm.Values{"votes": orm.F("votes").Add(1)})
func F(field string) Expr { return Expr{field: field} }

func (e Expr) with(op string, v any) Expr {
	return Expr{e.field, append(e.ops[:len(e.ops):len(e.ops)], exprOp{op, v})}
}

func (e Expr) Add(v any) Expr { return e.with("+", v) }
func (e Expr) Sub(v any) Expr { return e.with("-", v) }
func (e Expr) Mul(v any) Expr { return e.with("*", v) }
func (e Expr) Div(v any) Expr { return e.with("/", v) }

func (e Expr) compile(c *compiler) (string, error) {
	r, err := c.resolve(e.field)
	if err != nil {
		return "", err
	}
	if len(r.rest) > 0 {
		return "", fmt.Errorf("orm: F(%q) must name a field", e.field)
	}
	out := r.col
	for _, op := range e.ops {
		var rhs string
		if x, ok := op.value.(Expr); ok {
			rhs, err = x.compile(c)
		} else {
			var v any
			v, err = r.field.encode(c.d, op.value)
			rhs = c.arg(v)
		}
		if err != nil {
			return "", err
		}
		out = "(" + out + " " + op.op + " " + rhs + ")"
	}
	return out, nil
}

// compiler accumulates arguments and joins while SQL text is generated.
// Arguments must be added in the order they appear in the final statement.
type compiler struct {
	d     Dialect
	meta  *Meta
	args  []any
	joins []*join
}

type join struct {
	path     string
	alias    string
	meta     *Meta
	sql      string
	nullable bool
}

const base = "t0"

func (c *compiler) arg(v any) string {
	c.args = append(c.args, v)
	return c.d.Placeholder(len(c.args))
}

func column(alias string, f *Field) string { return alias + "." + Quote(f.Col()) }

type resolved struct {
	col   string
	field *Field
	rest  []string // trailing path parts that are not fields: the lookup
}

// resolve follows a "relation__field__lookup" path, joining as needed.
func (c *compiler) resolve(path string) (resolved, error) {
	parts := strings.Split(path, "__")
	meta, alias, nullable := c.meta, base, false
	prefix := ""
	for i, part := range parts {
		f := meta.Field(part)
		if f == nil {
			return resolved{}, fmt.Errorf("orm: %s has no field %q (in %q); choices are %s",
				meta.Name, part, path, strings.Join(fieldNames(meta), ", "))
		}
		last := resolved{column(alias, f), f, parts[i+1:]}
		if f.Kind != ForeignKeyField || i == len(parts)-1 {
			return last, nil
		}
		rel, err := f.Related()
		if err != nil {
			return resolved{}, err
		}
		next := rel.Field(parts[i+1])
		if next == nil && isLookup(parts[i+1]) {
			return last, nil
		}
		if next != nil && next.Kind == AutoField {
			last.rest = parts[i+2:]
			return last, nil // the key is already on this table
		}
		prefix += part + "__"
		nullable = nullable || f.Null
		j := c.join(prefix, alias, f, rel, nullable)
		meta, alias = rel, j.alias
	}
	return resolved{}, fmt.Errorf("orm: bad field path %q", path)
}

func (c *compiler) join(path, from string, f *Field, rel *Meta, nullable bool) *join {
	for _, j := range c.joins {
		if j.path == path {
			return j
		}
	}
	kind := "INNER JOIN"
	if nullable {
		kind = "LEFT JOIN"
	}
	j := &join{path: path, alias: fmt.Sprintf("t%d", len(c.joins)+1), meta: rel, nullable: nullable}
	j.sql = fmt.Sprintf(` %s %s AS %s ON %s = %s."id"`, kind, Quote(rel.Table), j.alias, column(from, f), j.alias)
	c.joins = append(c.joins, j)
	return j
}

func (c *compiler) joinSQL() string {
	var b strings.Builder
	for _, j := range c.joins {
		b.WriteString(j.sql)
	}
	return b.String()
}

func fieldNames(m *Meta) []string {
	names := make([]string, len(m.Fields))
	for i, f := range m.Fields {
		names[i] = f.Name
	}
	return names
}

var comparisons = map[string]string{"gt": ">", "gte": ">=", "lt": "<", "lte": "<="}

func isLookup(s string) bool {
	switch s {
	case "exact", "iexact", "contains", "icontains", "startswith", "istartswith",
		"endswith", "iendswith", "in", "isnull", "range", "year", "month", "day":
		return true
	}
	return comparisons[s] != ""
}

func (c *compiler) lookup(path string, value any) (string, error) {
	r, err := c.resolve(path)
	if err != nil {
		return "", err
	}
	op := "exact"
	if len(r.rest) > 0 {
		op = r.rest[0]
	}
	if len(r.rest) > 1 || !isLookup(op) {
		return "", fmt.Errorf("orm: unsupported lookup %q in %q", strings.Join(r.rest, "__"), path)
	}
	fail := func(want string) (string, error) {
		return "", fmt.Errorf("orm: %q needs %s, got %#v", path, want, value)
	}

	switch op {
	case "isnull":
		b, ok := value.(bool)
		if !ok {
			return fail("a bool")
		}
		if b {
			return r.col + " IS NULL", nil
		}
		return r.col + " IS NOT NULL", nil

	case "in", "range":
		rv := reflect.ValueOf(value)
		if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
			return fail("a slice")
		}
		if op == "range" && rv.Len() != 2 {
			return fail("two values")
		}
		if rv.Len() == 0 {
			return "1=0", nil
		}
		marks := make([]string, rv.Len())
		for i := range rv.Len() {
			v, err := r.field.encode(c.d, rv.Index(i).Interface())
			if err != nil {
				return "", err
			}
			marks[i] = c.arg(v)
		}
		if op == "range" {
			return fmt.Sprintf("%s BETWEEN %s AND %s", r.col, marks[0], marks[1]), nil
		}
		return r.col + " IN (" + strings.Join(marks, ", ") + ")", nil

	case "year", "month", "day":
		if r.field.Kind != DateField && r.field.Kind != DateTimeField {
			return "", fmt.Errorf("orm: %q: %s is not a date", path, r.field.Name)
		}
		n, err := strconv.Atoi(fmt.Sprint(value))
		if err != nil {
			return fail("a number")
		}
		if op != "year" {
			return c.d.datePart(r.col, op, r.field.Kind) + " = " + c.arg(int64(n)), nil
		}
		// A range, unlike extracting the year, can use an index.
		from := c.arg(c.d.encodeTime(time.Date(n, 1, 1, 0, 0, 0, 0, time.UTC), r.field.Kind))
		to := c.arg(c.d.encodeTime(time.Date(n+1, 1, 1, 0, 0, 0, 0, time.UTC), r.field.Kind))
		return fmt.Sprintf("(%s >= %s AND %s < %s)", r.col, from, r.col, to), nil

	case "iexact", "contains", "icontains", "startswith", "istartswith", "endswith", "iendswith":
		if value == nil && op == "iexact" {
			return r.col + " IS NULL", nil
		}
		rv := reflect.ValueOf(value)
		if !rv.IsValid() || (rv.Kind() != reflect.String && !rv.CanInt()) {
			return fail("a string")
		}
		col := r.col
		if r.field.Kind != CharField && r.field.Kind != TextField {
			col = "CAST(" + col + " AS TEXT)"
		}
		sql, arg := c.d.like(col, op, fmt.Sprint(value))
		return strings.Replace(sql, "%s", c.arg(arg), 1), nil
	}

	cmp := comparisons[op]
	if cmp == "" {
		cmp = "="
	}
	if e, ok := value.(Expr); ok {
		rhs, err := e.compile(c)
		return r.col + " " + cmp + " " + rhs, err
	}
	v, err := r.field.encode(c.d, value)
	if err != nil {
		return "", err
	}
	if v == nil {
		if op != "exact" {
			return fail("a non-null value")
		}
		return r.col + " IS NULL", nil
	}
	return r.col + " " + cmp + " " + c.arg(v), nil
}
