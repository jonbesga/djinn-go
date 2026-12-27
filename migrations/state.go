// Package migrations detects model changes, writes them as Go source files and
// applies them to the database.
package migrations

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"

	"djinn/orm"
)

// ModelState is a model as migrations see it: schema only.
type ModelState struct {
	App, Name      string
	Table          string
	Fields         []orm.FieldSpec
	UniqueTogether [][]string
	Indexes        [][]string
}

func (m *ModelState) label() string { return m.App + "." + m.Name }

func (m *ModelState) clone() *ModelState {
	c := *m
	c.Fields = slices.Clone(m.Fields)
	return &c
}

func (m *ModelState) field(name string) (orm.FieldSpec, bool) {
	i := m.fieldIndex(name)
	if i < 0 {
		return orm.FieldSpec{}, false
	}
	return m.Fields[i], true
}

func (m *ModelState) fieldIndex(name string) int {
	return slices.IndexFunc(m.Fields, func(f orm.FieldSpec) bool { return f.Name == name })
}

// State is every model at one point in the migration history.
type State struct{ models map[string]*ModelState }

func newState() *State { return &State{map[string]*ModelState{}} }

func (s *State) clone() *State {
	c := newState()
	for k, m := range s.models {
		c.models[k] = m.clone()
	}
	return c
}

func (s *State) get(app, name string) (*ModelState, error) {
	if m := s.models[app+"."+name]; m != nil {
		return m, nil
	}
	return nil, fmt.Errorf("model %s.%s does not exist at this point in the migrations", app, name)
}

func (s *State) sorted() []*ModelState {
	return slices.SortedFunc(maps.Values(s.models), func(a, b *ModelState) int { return cmp.Compare(a.label(), b.label()) })
}

// currentState reads the registered models.
func currentState() (*State, error) {
	s := newState()
	for _, meta := range orm.Models() {
		m := &ModelState{App: meta.App, Name: meta.Name, Table: meta.Table,
			UniqueTogether: meta.UniqueTogether, Indexes: meta.Indexes}
		for _, f := range meta.Fields {
			spec, err := f.Spec()
			if err != nil {
				return nil, fmt.Errorf("%s.%s: %w", m.label(), f.Name, err)
			}
			m.Fields = append(m.Fields, spec)
		}
		s.models[m.label()] = m
	}
	return s, nil
}

// Operation is one step of a migration.
type Operation interface {
	// Describe summarises the operation for people.
	Describe() string

	apply(app string, s *State) error
	forward(ctx context.Context, e *editor, app string, from, to *State) error
	// backward undoes the operation; from is the state after it, to before it.
	backward(ctx context.Context, e *editor, app string, from, to *State) error
}

// CreateModel creates a table.
type CreateModel struct {
	Name           string
	Table          string
	Fields         []orm.FieldSpec
	UniqueTogether [][]string
	Indexes        [][]string
}

func (o CreateModel) Describe() string { return "Create model " + o.Name }
func (o CreateModel) apply(app string, s *State) error {
	m := &ModelState{app, o.Name, o.Table, slices.Clone(o.Fields), o.UniqueTogether, o.Indexes}
	if s.models[m.label()] != nil {
		return fmt.Errorf("model %s already exists", m.label())
	}
	s.models[m.label()] = m
	return nil
}
func (o CreateModel) forward(ctx context.Context, e *editor, app string, _, to *State) error {
	m, err := to.get(app, o.Name)
	if err != nil {
		return err
	}
	return e.createTable(ctx, to, m, m.Table)
}
func (o CreateModel) backward(ctx context.Context, e *editor, _ string, _, _ *State) error {
	return e.exec(ctx, "DROP TABLE "+orm.Quote(o.Table))
}

// DeleteModel drops a table.
type DeleteModel struct{ Name string }

func (o DeleteModel) Describe() string { return "Delete model " + o.Name }
func (o DeleteModel) apply(app string, s *State) error {
	if _, err := s.get(app, o.Name); err != nil {
		return err
	}
	delete(s.models, app+"."+o.Name)
	return nil
}
func (o DeleteModel) forward(ctx context.Context, e *editor, app string, from, _ *State) error {
	m, err := from.get(app, o.Name)
	if err != nil {
		return err
	}
	return e.exec(ctx, "DROP TABLE "+orm.Quote(m.Table))
}
func (o DeleteModel) backward(ctx context.Context, e *editor, app string, _, to *State) error {
	m, err := to.get(app, o.Name)
	if err != nil {
		return err
	}
	return e.createTable(ctx, to, m, m.Table)
}

// alter runs a change that keeps the table but alters its definition.
func alter(ctx context.Context, e *editor, app, model string, from, to *State, renames map[string]string) error {
	a, err := from.get(app, model)
	if err != nil {
		return err
	}
	b, err := to.get(app, model)
	if err != nil {
		return err
	}
	return e.alterTable(ctx, to, a, b, renames)
}

// AddField adds a column. Existing rows get the field's Default, or the zero
// value of its type when it is not nullable.
type AddField struct {
	Model string
	Field orm.FieldSpec
}

func (o AddField) Describe() string { return fmt.Sprintf("Add field %s to %s", o.Field.Name, o.Model) }
func (o AddField) apply(app string, s *State) error {
	m, err := s.get(app, o.Model)
	if err != nil {
		return err
	}
	if m.fieldIndex(o.Field.Name) >= 0 {
		return fmt.Errorf("%s already has a field %s", m.label(), o.Field.Name)
	}
	m.Fields = append(m.Fields, o.Field)
	return nil
}
func (o AddField) forward(ctx context.Context, e *editor, app string, from, to *State) error {
	return alter(ctx, e, app, o.Model, from, to, nil)
}
func (o AddField) backward(ctx context.Context, e *editor, app string, from, to *State) error {
	return alter(ctx, e, app, o.Model, from, to, nil)
}

// RemoveField drops a column.
type RemoveField struct{ Model, Name string }

func (o RemoveField) Describe() string {
	return fmt.Sprintf("Remove field %s from %s", o.Name, o.Model)
}
func (o RemoveField) apply(app string, s *State) error {
	m, err := s.get(app, o.Model)
	if err != nil {
		return err
	}
	i := m.fieldIndex(o.Name)
	if i < 0 {
		return fmt.Errorf("%s has no field %s", m.label(), o.Name)
	}
	m.Fields = slices.Delete(m.Fields, i, i+1)
	return nil
}
func (o RemoveField) forward(ctx context.Context, e *editor, app string, from, to *State) error {
	return alter(ctx, e, app, o.Model, from, to, nil)
}
func (o RemoveField) backward(ctx context.Context, e *editor, app string, from, to *State) error {
	return alter(ctx, e, app, o.Model, from, to, nil)
}

// AlterField changes a column's type or constraints.
type AlterField struct {
	Model string
	Field orm.FieldSpec
}

func (o AlterField) Describe() string {
	return fmt.Sprintf("Alter field %s on %s", o.Field.Name, o.Model)
}
func (o AlterField) apply(app string, s *State) error {
	m, err := s.get(app, o.Model)
	if err != nil {
		return err
	}
	i := m.fieldIndex(o.Field.Name)
	if i < 0 {
		return fmt.Errorf("%s has no field %s", m.label(), o.Field.Name)
	}
	m.Fields[i] = o.Field
	return nil
}
func (o AlterField) forward(ctx context.Context, e *editor, app string, from, to *State) error {
	return alter(ctx, e, app, o.Model, from, to, nil)
}
func (o AlterField) backward(ctx context.Context, e *editor, app string, from, to *State) error {
	return alter(ctx, e, app, o.Model, from, to, nil)
}

// RenameField renames a column, keeping its data. It is never generated:
// makemigrations sees a rename as a removal plus an addition, so replace those
// two operations with this one by hand.
type RenameField struct{ Model, Old, New string }

func (o RenameField) Describe() string {
	return fmt.Sprintf("Rename field %s on %s to %s", o.Old, o.Model, o.New)
}
func (o RenameField) apply(app string, s *State) error {
	m, err := s.get(app, o.Model)
	if err != nil {
		return err
	}
	i := m.fieldIndex(o.Old)
	if i < 0 || m.fieldIndex(o.New) >= 0 {
		return fmt.Errorf("cannot rename %s.%s to %s", m.label(), o.Old, o.New)
	}
	m.Fields[i].Name = o.New
	rename := func(groups [][]string) [][]string {
		out := make([][]string, len(groups))
		for i, g := range groups {
			out[i] = slices.Clone(g)
			if j := slices.Index(g, o.Old); j >= 0 {
				out[i][j] = o.New
			}
		}
		return out
	}
	m.UniqueTogether, m.Indexes = rename(m.UniqueTogether), rename(m.Indexes)
	return nil
}
func (o RenameField) forward(ctx context.Context, e *editor, app string, from, to *State) error {
	return alter(ctx, e, app, o.Model, from, to, map[string]string{o.New: o.Old})
}
func (o RenameField) backward(ctx context.Context, e *editor, app string, from, to *State) error {
	return alter(ctx, e, app, o.Model, from, to, map[string]string{o.Old: o.New})
}

// AlterConstraints replaces a model's multi-column constraints and indexes.
type AlterConstraints struct {
	Model          string
	UniqueTogether [][]string
	Indexes        [][]string
}

func (o AlterConstraints) Describe() string { return "Alter constraints on " + o.Model }
func (o AlterConstraints) apply(app string, s *State) error {
	m, err := s.get(app, o.Model)
	if err != nil {
		return err
	}
	m.UniqueTogether, m.Indexes = o.UniqueTogether, o.Indexes
	return nil
}
func (o AlterConstraints) forward(ctx context.Context, e *editor, app string, from, to *State) error {
	return alter(ctx, e, app, o.Model, from, to, nil)
}
func (o AlterConstraints) backward(ctx context.Context, e *editor, app string, from, to *State) error {
	return alter(ctx, e, app, o.Model, from, to, nil)
}

// RunSQL executes raw SQL. Without Reverse the migration cannot be undone.
type RunSQL struct{ SQL, Reverse string }

func (o RunSQL) Describe() string           { return "Run SQL" }
func (o RunSQL) apply(string, *State) error { return nil }
func (o RunSQL) forward(ctx context.Context, e *editor, _ string, _, _ *State) error {
	return e.exec(ctx, o.SQL)
}
func (o RunSQL) backward(ctx context.Context, e *editor, _ string, _, _ *State) error {
	if o.Reverse == "" {
		return errIrreversible
	}
	return e.exec(ctx, o.Reverse)
}

// RunGo runs a function inside the migration's transaction, for data
// migrations. Prefer raw SQL through tx: model structs describe the latest
// schema, not the schema at this point in history.
type RunGo struct {
	Forward, Backward func(ctx context.Context, tx *orm.DB) error
}

func (o RunGo) Describe() string           { return "Run Go function" }
func (o RunGo) apply(string, *State) error { return nil }
func (o RunGo) forward(ctx context.Context, e *editor, _ string, _, _ *State) error {
	return e.run(ctx, o.Forward)
}
func (o RunGo) backward(ctx context.Context, e *editor, _ string, _, _ *State) error {
	if o.Backward == nil {
		return errIrreversible
	}
	return e.run(ctx, o.Backward)
}
