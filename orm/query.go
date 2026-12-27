package orm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"
)

// Values maps field names to new values, for Update.
type Values map[string]any

// Query is the untyped query builder behind QuerySet, for code such as the
// admin that works with models it does not know at compile time. Builder
// methods return a modified copy; mistakes surface when the query runs.
type Query struct {
	db       *DB
	meta     *Meta
	where    []Cond
	order    []string
	related  []string
	limit    int // -1 means no limit
	offset   int
	distinct bool
	err      error
}

// NewQuery starts a query for all rows of a model.
func NewQuery(db *DB, meta *Meta) Query { return Query{db: db, meta: meta, limit: -1} }

func (q Query) Filter(conds ...Cond) Query {
	q.where = append(slices.Clip(q.where), conds...)
	return q
}

func (q Query) Exclude(conds ...Cond) Query { return q.Filter(Not(And(conds...))) }

// OrderBy replaces the ordering. Prefix a field with "-" to reverse it; "?"
// orders randomly.
func (q Query) OrderBy(fields ...string) Query { q.order = append([]string{}, fields...); return q }

func (q Query) Limit(n int) Query {
	if n < 0 {
		q.err = fmt.Errorf("orm: negative limit %d", n)
	}
	q.limit = n
	return q
}

func (q Query) Offset(n int) Query {
	if n < 0 {
		q.err = fmt.Errorf("orm: negative offset %d", n)
	}
	q.offset = n
	return q
}

func (q Query) Distinct() Query { q.distinct = true; return q }

// SelectRelated loads foreign keys in the same query, by path: "question" or
// "question__author".
func (q Query) SelectRelated(paths ...string) Query {
	q.related = append(slices.Clip(q.related), paths...)
	return q
}

// selection is one model's worth of columns in a SELECT.
type selection struct {
	alias  string
	meta   *Meta
	parent int    // index of the selection holding the foreign key
	field  *Field // the foreign key
}

func (q Query) selections(c *compiler) ([]selection, error) {
	sels := []selection{{alias: base, meta: q.meta, parent: -1}}
	index := map[string]int{"": 0}
	for _, path := range q.related {
		prefix, parent, nullable := "", 0, false
		for part := range strings.SplitSeq(path, "__") {
			from := sels[parent]
			f := from.meta.Field(part)
			if f == nil || f.Kind != ForeignKeyField {
				return nil, fmt.Errorf("orm: SelectRelated(%q): %s has no foreign key %q", path, from.meta.Name, part)
			}
			prefix += f.Name + "__"
			nullable = nullable || f.Null
			i, seen := index[prefix]
			if !seen {
				rel, err := f.Related()
				if err != nil {
					return nil, err
				}
				j := c.join(prefix, from.alias, f, rel, nullable)
				i = len(sels)
				index[prefix] = i
				sels = append(sels, selection{j.alias, rel, parent, f})
			}
			parent = i
		}
	}
	return sels, nil
}

func (q Query) compiler() *compiler { return &compiler{d: q.db.dialect, meta: q.meta} }

func (q Query) whereSQL(c *compiler) (string, error) {
	if q.err != nil {
		return "", q.err
	}
	if len(q.where) == 0 {
		return "", nil
	}
	s, err := And(q.where...).compile(c)
	return " WHERE " + s, err
}

func (q Query) orderSQL(c *compiler) (string, error) {
	order := q.order
	if order == nil {
		order = q.meta.Ordering
	}
	parts := make([]string, 0, len(order))
	for _, name := range order {
		if name == "?" {
			parts = append(parts, "RANDOM()")
			continue
		}
		path, desc := strings.CutPrefix(name, "-")
		r, err := c.resolve(path)
		if err != nil {
			return "", err
		}
		if len(r.rest) > 0 {
			return "", fmt.Errorf("orm: cannot order by %q", name)
		}
		if desc {
			r.col += " DESC"
		}
		parts = append(parts, r.col)
	}
	if len(parts) == 0 {
		return "", nil
	}
	return " ORDER BY " + strings.Join(parts, ", "), nil
}

func (q Query) limitSQL() string {
	s := ""
	if q.limit >= 0 {
		s = fmt.Sprintf(" LIMIT %d", q.limit)
	} else if q.offset > 0 && q.db.dialect == SQLite {
		s = " LIMIT -1"
	}
	if q.offset > 0 {
		s += fmt.Sprintf(" OFFSET %d", q.offset)
	}
	return s
}

// selectSQL builds a SELECT of cols, which must not contain arguments.
func (q Query) selectSQL(c *compiler, cols string) (string, error) {
	where, err := q.whereSQL(c)
	if err != nil {
		return "", err
	}
	order, err := q.orderSQL(c)
	if err != nil {
		return "", err
	}
	distinct := ""
	if q.distinct {
		distinct = "DISTINCT "
	}
	return fmt.Sprintf("SELECT %s%s FROM %s AS %s%s%s%s%s", distinct, cols,
		Quote(q.meta.Table), base, c.joinSQL(), where, order, q.limitSQL()), nil
}

func (q Query) build() (string, []any, []selection, error) {
	c := q.compiler()
	sels, err := q.selections(c)
	if err != nil {
		return "", nil, nil, err
	}
	var cols []string
	for _, s := range sels {
		for _, f := range s.meta.Fields {
			cols = append(cols, column(s.alias, f))
		}
	}
	query, err := q.selectSQL(c, strings.Join(cols, ", "))
	return query, c.args, sels, err
}

// SQL returns the SELECT statement and arguments, for debugging.
func (q Query) SQL() (string, []any, error) {
	query, args, _, err := q.build()
	return query, args, err
}

// Iter streams results without holding them all in memory.
func (q Query) Iter(ctx context.Context) iter.Seq2[any, error] {
	return func(yield func(any, error) bool) {
		query, args, sels, err := q.build()
		if err != nil {
			yield(nil, err)
			return
		}
		rows, err := q.db.Query(ctx, query, args...)
		if err != nil {
			yield(nil, err)
			return
		}
		defer rows.Close()
		for rows.Next() {
			obj, err := scanRow(rows, sels)
			if !yield(obj, err) || err != nil {
				return
			}
		}
		if err := rows.Err(); err != nil {
			yield(nil, err)
		}
	}
}

func scanValues(rows *sql.Rows, n int) ([]any, error) {
	vals, ptrs := make([]any, n), make([]any, n)
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	return vals, rows.Scan(ptrs...)
}

func scanRow(rows *sql.Rows, sels []selection) (any, error) {
	n := 0
	for _, s := range sels {
		n += len(s.meta.Fields)
	}
	vals, err := scanValues(rows, n)
	if err != nil {
		return nil, err
	}
	objs := make([]Record, len(sels))
	starts := make([]int, len(sels))
	pos := 0
	for i, s := range sels {
		starts[i] = pos
		pos += len(s.meta.Fields)
	}
	// Children come after their parents and are attached by pointer, so going
	// through in order builds the whole tree.
	for i, s := range sels {
		row := vals[starts[i] : starts[i]+len(s.meta.Fields)]
		if row[0] == nil || (i > 0 && objs[s.parent] == nil) {
			continue
		}
		obj := newRecord(s.meta)
		for k, f := range s.meta.Fields {
			if err := f.Set(obj, row[k]); err != nil {
				return nil, fmt.Errorf("orm: reading %s: %w", s.meta.Name, err)
			}
		}
		objs[i] = obj
		if i > 0 {
			if err := s.field.Set(objs[s.parent], obj); err != nil {
				return nil, err
			}
		}
	}
	return objs[0], nil
}

// All runs the query and returns pointers to model instances.
func (q Query) All(ctx context.Context) ([]any, error) {
	out := []any{}
	for obj, err := range q.Iter(ctx) {
		if err != nil {
			return nil, err
		}
		out = append(out, obj)
	}
	return out, nil
}

// Get returns the single match, ErrDoesNotExist or ErrMultipleObjects.
func (q Query) Get(ctx context.Context, conds ...Cond) (any, error) {
	objs, err := q.Filter(conds...).Limit(2).All(ctx)
	switch {
	case err != nil:
		return nil, err
	case len(objs) == 0:
		return nil, fmt.Errorf("%s: %w", q.meta.Name, ErrDoesNotExist)
	case len(objs) > 1:
		return nil, fmt.Errorf("%s: %w", q.meta.Name, ErrMultipleObjects)
	}
	return objs[0], nil
}

// First returns the first match, ordering by primary key if the query has no
// ordering of its own, or ErrDoesNotExist.
func (q Query) First(ctx context.Context) (any, error) {
	if len(q.order) == 0 && len(q.meta.Ordering) == 0 {
		q = q.OrderBy("id")
	}
	objs, err := q.Limit(1).All(ctx)
	if err != nil {
		return nil, err
	}
	if len(objs) == 0 {
		return nil, fmt.Errorf("%s: %w", q.meta.Name, ErrDoesNotExist)
	}
	return objs[0], nil
}

// Last is First with the ordering reversed.
func (q Query) Last(ctx context.Context) (any, error) {
	order := q.order
	if len(order) == 0 {
		order = q.meta.Ordering
	}
	if len(order) == 0 {
		order = []string{"id"}
	}
	reversed := make([]string, len(order))
	for i, name := range order {
		if rest, ok := strings.CutPrefix(name, "-"); ok {
			reversed[i] = rest
		} else {
			reversed[i] = "-" + name
		}
	}
	return q.OrderBy(reversed...).First(ctx)
}

// sliced reports whether the query selects a subset beyond its conditions.
func (q Query) sliced() bool { return q.limit >= 0 || q.offset > 0 }

// Count returns the number of matching rows.
func (q Query) Count(ctx context.Context) (int, error) {
	c := q.compiler()
	cols := "COUNT(*)"
	wrap := q.sliced() || q.distinct
	if wrap {
		cols = base + `."id"`
	}
	if !q.sliced() {
		q = q.OrderBy()
	}
	query, err := q.selectSQL(c, cols)
	if err != nil {
		return 0, err
	}
	if wrap {
		query = "SELECT COUNT(*) FROM (" + query + ") AS sub"
	}
	var n int
	err = q.db.scanOne(ctx, query, c.args, &n)
	return n, err
}

// Exists reports whether any row matches.
func (q Query) Exists(ctx context.Context) (bool, error) {
	c := q.compiler()
	if !q.sliced() {
		q = q.OrderBy().Limit(1)
	}
	q.distinct = false
	query, err := q.selectSQL(c, "1")
	if err != nil {
		return false, err
	}
	var one int
	err = q.db.scanOne(ctx, query, c.args, &one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// target builds the WHERE clause of an UPDATE or DELETE. Plain conditions are
// used directly, so the database rechecks them under its row lock; joins and
// slices need a subquery.
func (q Query) target(c *compiler) (string, error) {
	if q.err != nil {
		return "", q.err
	}
	probe := q.compiler()
	if _, err := q.whereSQL(probe); err != nil {
		return "", err
	}
	if len(probe.joins) == 0 && !q.sliced() {
		return q.whereSQL(c)
	}
	if !q.sliced() {
		q = q.OrderBy()
	}
	q.distinct = false
	sub, err := q.selectSQL(c, base+`."id"`)
	return fmt.Sprintf(` WHERE %s."id" IN (%s)`, base, sub), err
}

// Update changes matching rows in one statement and returns how many. It does
// not touch auto_now fields.
func (q Query) Update(ctx context.Context, values Values) (int64, error) {
	if len(values) == 0 {
		return 0, fmt.Errorf("orm: Update needs at least one value")
	}
	c := q.compiler()
	var sets []string
	for _, f := range q.meta.Fields { // in field order, for stable SQL
		v, ok := values[f.Name]
		if !ok {
			continue
		}
		var rhs string
		var err error
		if e, isExpr := v.(Expr); isExpr {
			rhs, err = e.compile(c)
		} else {
			if v, err = f.encode(q.db.dialect, v); err == nil && v == nil && !f.Null {
				err = fmt.Errorf("orm: field %q cannot be null", f.Name)
			}
			rhs = c.arg(v)
		}
		if err != nil {
			return 0, err
		}
		sets = append(sets, Quote(f.Col())+" = "+rhs)
	}
	if len(sets) != len(values) {
		return 0, fmt.Errorf("orm: Update got an unknown field; choices are %s", strings.Join(fieldNames(q.meta), ", "))
	}
	if len(c.joins) > 0 {
		return 0, fmt.Errorf("orm: F expressions in Update cannot follow relations")
	}
	where, err := q.target(c)
	if err != nil {
		return 0, err
	}
	res, err := q.db.Exec(ctx, fmt.Sprintf("UPDATE %s AS %s SET %s%s",
		Quote(q.meta.Table), base, strings.Join(sets, ", "), where), c.args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Delete removes matching rows in one statement and returns how many matched,
// not counting cascades.
func (q Query) Delete(ctx context.Context) (int64, error) {
	c := q.compiler()
	where, err := q.target(c)
	if err != nil {
		return 0, err
	}
	res, err := q.db.Exec(ctx, fmt.Sprintf("DELETE FROM %s AS %s%s", Quote(q.meta.Table), base, where), c.args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Values returns only the named fields, which may follow relations, as maps.
func (q Query) Values(ctx context.Context, fields ...string) ([]map[string]any, error) {
	if len(fields) == 0 {
		fields = fieldNames(q.meta)
	}
	c := q.compiler()
	cols, res := make([]string, len(fields)), make([]resolved, len(fields))
	for i, name := range fields {
		r, err := c.resolve(name)
		if err != nil {
			return nil, err
		}
		if len(r.rest) > 0 {
			return nil, fmt.Errorf("orm: Values(%q) must name a field", name)
		}
		cols[i], res[i] = r.col, r
	}
	query, err := q.selectSQL(c, strings.Join(cols, ", "))
	if err != nil {
		return nil, err
	}
	rows, err := q.db.Query(ctx, query, c.args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		vals, err := scanValues(rows, len(fields))
		if err != nil {
			return nil, err
		}
		m := make(map[string]any, len(fields))
		for i, name := range fields {
			if m[name], err = res[i].field.native(vals[i]); err != nil {
				return nil, err
			}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// Aggregate is a summary computed by the database.
type Aggregate struct{ fn, field string }

func Sum(field string) Aggregate { return Aggregate{"sum", field} }
func Avg(field string) Aggregate { return Aggregate{"avg", field} }
func Min(field string) Aggregate { return Aggregate{"min", field} }
func Max(field string) Aggregate { return Aggregate{"max", field} }

// Aggregate computes summaries over the matching rows. Results are keyed like
// "votes__sum" and are nil when no rows match.
func (q Query) Aggregate(ctx context.Context, aggs ...Aggregate) (map[string]any, error) {
	if q.sliced() || q.distinct {
		return nil, fmt.Errorf("orm: Aggregate does not support Limit, Offset or Distinct")
	}
	if len(aggs) == 0 {
		return nil, fmt.Errorf("orm: Aggregate needs at least one aggregate")
	}
	c := q.compiler()
	cols, res := make([]string, len(aggs)), make([]resolved, len(aggs))
	for i, a := range aggs {
		r, err := c.resolve(a.field)
		if err != nil {
			return nil, err
		}
		if len(r.rest) > 0 {
			return nil, fmt.Errorf("orm: cannot aggregate %q", a.field)
		}
		col := strings.ToUpper(a.fn) + "(" + r.col + ")"
		switch {
		case a.fn == "avg":
			col = "CAST(" + col + " AS DOUBLE PRECISION)"
		case a.fn == "sum" && r.field.Kind != FloatField:
			col = "CAST(" + col + " AS BIGINT)"
		}
		cols[i], res[i] = col, r
	}
	query, err := q.OrderBy().selectSQL(c, strings.Join(cols, ", "))
	if err != nil {
		return nil, err
	}
	rows, err := q.db.Query(ctx, query, c.args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]any{}
	if rows.Next() {
		vals, err := scanValues(rows, len(aggs))
		if err != nil {
			return nil, err
		}
		for i, a := range aggs {
			v := vals[i]
			if a.fn == "min" || a.fn == "max" {
				if v, err = res[i].field.native(v); err != nil {
					return nil, err
				}
			}
			out[a.field+"__"+a.fn] = v
		}
	}
	return out, rows.Err()
}
