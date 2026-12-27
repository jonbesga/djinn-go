package migrations

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"djinn/orm"
)

// Key identifies a migration.
type Key struct{ App, Name string }

func (k Key) String() string { return k.App + "." + k.Name }

// Migration is an ordered set of operations applied in one transaction.
type Migration struct {
	App          string
	Name         string
	Dependencies []Key
	Operations   []Operation
}

func (m *Migration) key() Key { return Key{m.App, m.Name} }

var registered = map[Key]*Migration{}

// Register adds a migration. Generated files call it from init.
func Register(m Migration) {
	if registered[m.key()] != nil {
		panic(fmt.Sprintf("migrations: %s is registered twice", m.key()))
	}
	registered[m.key()] = &m
}

// Graph is a set of migrations in dependency order.
type Graph struct {
	nodes map[Key]*Migration
	order []*Migration
}

// Load builds the graph of registered migrations for the given apps.
func Load(apps []string) (*Graph, error) {
	nodes := map[Key]*Migration{}
	for k, m := range registered {
		if slices.Contains(apps, k.App) {
			nodes[k] = m
		}
	}
	return newGraph(nodes)
}

func newGraph(nodes map[Key]*Migration) (*Graph, error) {
	g := &Graph{nodes: nodes}
	keys := slices.SortedFunc(maps.Keys(nodes), func(a, b Key) int { return strings.Compare(a.String(), b.String()) })
	done, active := map[Key]bool{}, map[Key]bool{}
	var visit func(k Key, from string) error
	visit = func(k Key, from string) error {
		m := nodes[k]
		if m == nil {
			return fmt.Errorf("migration %s depends on %s, which does not exist (is app %q installed?)", from, k, k.App)
		}
		if done[k] {
			return nil
		}
		if active[k] {
			return fmt.Errorf("migrations %s and %s depend on each other", from, k)
		}
		active[k] = true
		for _, d := range m.Dependencies {
			if err := visit(d, k.String()); err != nil {
				return err
			}
		}
		done[k] = true
		g.order = append(g.order, m)
		return nil
	}
	for _, k := range keys {
		if err := visit(k, ""); err != nil {
			return nil, err
		}
	}
	for _, k := range keys {
		if leaves := g.leaves(k.App); len(leaves) > 1 {
			return nil, fmt.Errorf("app %q has conflicting migrations %s and %s: make one depend on the other",
				k.App, leaves[0].Name, leaves[1].Name)
		}
	}
	return g, nil
}

// leaves returns an app's migrations that no other migration in it follows.
func (g *Graph) leaves(app string) []Key {
	followed := map[Key]bool{}
	for _, m := range g.nodes {
		for _, d := range m.Dependencies {
			if d.App == m.App {
				followed[d] = true
			}
		}
	}
	var out []Key
	for _, m := range g.order {
		if m.App == app && !followed[m.key()] {
			out = append(out, m.key())
		}
	}
	return out
}

func (g *Graph) state() (*State, error) {
	s := newState()
	for _, m := range g.order {
		if err := m.apply(s); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (m *Migration) apply(s *State) error {
	for _, op := range m.Operations {
		if err := op.apply(m.App, s); err != nil {
			return fmt.Errorf("migration %s: %s: %w", m.key(), op.Describe(), err)
		}
	}
	return nil
}

// find resolves a full migration name or unique prefix such as "0002".
func (g *Graph) find(app, name string) (Key, error) {
	var matches []Key
	for _, m := range g.order {
		if m.App == app && m.Name == name {
			return m.key(), nil
		}
		if m.App == app && strings.HasPrefix(m.Name, name) {
			matches = append(matches, m.key())
		}
	}
	switch len(matches) {
	case 0:
		return Key{}, fmt.Errorf("app %q has no migration %q", app, name)
	case 1:
		return matches[0], nil
	}
	return Key{}, fmt.Errorf("%q matches more than one migration of %q", name, app)
}

const table = "djinn_migrations"

func ensureTable(ctx context.Context, db *orm.DB) error {
	_, err := db.Exec(ctx, `CREATE TABLE IF NOT EXISTS `+table+
		` (app varchar(255) NOT NULL, name varchar(255) NOT NULL, applied varchar(40) NOT NULL, PRIMARY KEY (app, name))`)
	return err
}

func tableExists(ctx context.Context, db *orm.DB) (bool, error) {
	q := `SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = '` + table + `'`
	if db.Dialect() == orm.Postgres {
		q = `SELECT 1 WHERE to_regclass('` + table + `') IS NOT NULL`
	}
	rows, err := db.Query(ctx, q)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	return rows.Next(), rows.Err()
}

// Applied returns the migrations recorded in the database.
func Applied(ctx context.Context, db *orm.DB) (map[Key]bool, error) {
	out := map[Key]bool{}
	if ok, err := tableExists(ctx, db); err != nil || !ok {
		return out, err
	}
	rows, err := db.Query(ctx, "SELECT app, name FROM "+table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k Key
		if err := rows.Scan(&k.App, &k.Name); err != nil {
			return nil, err
		}
		out[k] = true
	}
	return out, rows.Err()
}

// Status is a migration and whether it has been applied.
type Status struct {
	Key
	Applied bool
}

// Status lists all migrations in dependency order.
func (g *Graph) Status(ctx context.Context, db *orm.DB) ([]Status, error) {
	applied, err := Applied(ctx, db)
	if err != nil {
		return nil, err
	}
	var out []Status
	for _, m := range g.order {
		out = append(out, Status{m.key(), applied[m.key()]})
	}
	return out, nil
}

// Target selects how far to migrate. The zero value means everything; Name
// may be empty for an app's latest migration or "zero" to undo all of them.
type Target struct{ App, Name string }

// Migrate moves the database to the target, forwards or backwards. progress is
// told about each migration as it finishes.
func (g *Graph) Migrate(ctx context.Context, db *orm.DB, target Target, progress func(k Key, backwards bool)) error {
	return db.Pinned(ctx, func(db *orm.DB) error {
		if db.Dialect() == orm.Postgres {
			// Several processes may start at once; let one migrate at a time.
			if _, err := db.Exec(ctx, "SELECT pg_advisory_lock(4849502)"); err != nil {
				return err
			}
			defer db.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock(4849502)")
		}
		if err := ensureTable(ctx, db); err != nil {
			return err
		}
		applied, err := Applied(ctx, db)
		if err != nil {
			return err
		}
		plan, backwards, err := g.plan(target, applied)
		if err != nil {
			return err
		}
		for _, k := range plan {
			if err := g.run(ctx, db, k, backwards); err != nil {
				return fmt.Errorf("migration %s: %w", k, err)
			}
			if applied[k] = !backwards; progress != nil {
				progress(k, backwards)
			}
		}
		return nil
	})
}

func (g *Graph) plan(t Target, applied map[Key]bool) (plan []Key, backwards bool, err error) {
	want := map[Key]bool{}
	var need func(Key)
	need = func(k Key) {
		if !want[k] {
			want[k] = true
			for _, d := range g.nodes[k].Dependencies {
				need(d)
			}
		}
	}
	switch {
	case t.App == "":
		for k := range g.nodes {
			want[k] = true
		}
	case t.Name == "":
		leaves := g.leaves(t.App)
		if len(leaves) == 0 {
			return nil, false, fmt.Errorf("app %q has no migrations", t.App)
		}
		need(leaves[0])
	default:
		var key Key
		if t.Name != "zero" {
			if key, err = g.find(t.App, t.Name); err != nil {
				return nil, false, err
			}
			need(key)
		}
		if t.Name == "zero" || applied[key] {
			// Undo the app's later migrations and everything relying on them.
			undo := map[Key]bool{}
			for _, m := range g.order {
				k := m.key()
				hit := m.App == t.App && !want[k]
				for _, d := range m.Dependencies {
					hit = hit || undo[d]
				}
				if hit {
					undo[k] = true
				}
			}
			for _, m := range slices.Backward(g.order) {
				if undo[m.key()] && applied[m.key()] {
					plan = append(plan, m.key())
				}
			}
			return plan, true, nil
		}
	}
	for _, m := range g.order {
		if want[m.key()] && !applied[m.key()] {
			plan = append(plan, m.key())
		}
	}
	return plan, false, nil
}

// stateBefore replays history up to k.
func (g *Graph) stateBefore(k Key) (*State, error) {
	s := newState()
	for _, m := range g.order {
		if m.key() == k {
			return s, nil
		}
		if err := m.apply(s); err != nil {
			return nil, err
		}
	}
	return nil, fmt.Errorf("unknown migration %s", k)
}

func (m *Migration) steps(ctx context.Context, e *editor, before *State, backwards bool) error {
	states := []*State{before}
	for _, op := range m.Operations {
		next := states[len(states)-1].clone()
		if err := op.apply(m.App, next); err != nil {
			return fmt.Errorf("%s: %w", op.Describe(), err)
		}
		states = append(states, next)
	}
	if !backwards {
		for i, op := range m.Operations {
			if err := op.forward(ctx, e, m.App, states[i], states[i+1]); err != nil {
				return fmt.Errorf("%s: %w", op.Describe(), err)
			}
		}
		return nil
	}
	for i, op := range slices.Backward(m.Operations) {
		if err := op.backward(ctx, e, m.App, states[i+1], states[i]); err != nil {
			return fmt.Errorf("%s: %w", op.Describe(), err)
		}
	}
	return nil
}

func (g *Graph) run(ctx context.Context, db *orm.DB, k Key, backwards bool) (err error) {
	before, err := g.stateBefore(k)
	if err != nil {
		return err
	}
	if db.Dialect() == orm.SQLite {
		// Dropping a table during a rebuild would otherwise cascade into the
		// tables that reference it. The PRAGMA is ignored inside a transaction.
		if _, err := db.Exec(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
			return err
		}
		defer func() {
			_, on := db.Exec(context.WithoutCancel(ctx), "PRAGMA foreign_keys = ON")
			err = errors.Join(err, on)
		}()
	}
	return db.Atomic(ctx, func(tx *orm.DB) error {
		e := &editor{db: tx, dialect: tx.Dialect()}
		if err := g.nodes[k].steps(ctx, e, before, backwards); err != nil {
			return err
		}
		if tx.Dialect() == orm.SQLite {
			if err := checkForeignKeys(ctx, tx); err != nil {
				return err
			}
		}
		p := tx.Dialect().Placeholder
		if backwards {
			_, err := tx.Exec(ctx, fmt.Sprintf("DELETE FROM %s WHERE app = %s AND name = %s", table, p(1), p(2)), k.App, k.Name)
			return err
		}
		_, err := tx.Exec(ctx, fmt.Sprintf("INSERT INTO %s (app, name, applied) VALUES (%s, %s, %s)", table, p(1), p(2), p(3)),
			k.App, k.Name, time.Now().UTC().Format(time.RFC3339))
		return err
	})
}

func checkForeignKeys(ctx context.Context, db *orm.DB) error {
	rows, err := db.Query(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return err
	}
	defer rows.Close()
	if rows.Next() {
		var tbl, parent string
		var rowid, fk any
		if err := rows.Scan(&tbl, &rowid, &parent, &fk); err != nil {
			return err
		}
		return fmt.Errorf("row %v of %s would reference a missing row of %s", rowid, tbl, parent)
	}
	return rows.Err()
}

// SQL returns the statements a migration would run, without running them.
func (g *Graph) SQL(ctx context.Context, d orm.Dialect, app, name string, backwards bool) ([]string, error) {
	k, err := g.find(app, name)
	if err != nil {
		return nil, err
	}
	before, err := g.stateBefore(k)
	if err != nil {
		return nil, err
	}
	e := &editor{dialect: d}
	err = g.nodes[k].steps(ctx, e, before, backwards)
	return e.log, err
}
