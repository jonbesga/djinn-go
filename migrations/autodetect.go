package migrations

import (
	"cmp"
	"fmt"
	"go/format"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"djinn/orm"
)

// Changes compares the registered models with the migration history and returns
// the migrations needed to catch up. With name empty, names are derived from
// the operations. Only the listed apps are considered, or all if none are.
func (g *Graph) Changes(name string, apps ...string) ([]Migration, error) {
	from, err := g.state()
	if err != nil {
		return nil, err
	}
	to, err := currentState()
	if err != nil {
		return nil, err
	}
	ops := diff(from, to)

	names := map[string]string{}
	for app, list := range ops {
		if len(apps) > 0 && !slices.Contains(apps, app) {
			delete(ops, app)
			continue
		}
		names[app] = g.nextName(app, name, list)
	}
	var out []Migration
	for app, list := range ops {
		m := Migration{App: app, Name: names[app], Operations: list}
		if leaves := g.leaves(app); len(leaves) > 0 {
			m.Dependencies = append(m.Dependencies, leaves[0])
		}
		for _, other := range referencedApps(app, list) {
			dep := Key{other, names[other]}
			if dep.Name == "" || !creates(ops[other], list) {
				leaves := g.leaves(other)
				if len(leaves) == 0 {
					return nil, fmt.Errorf("%s references app %q, which has no migrations; run makemigrations for it too", app, other)
				}
				dep = leaves[0]
			}
			m.Dependencies = append(m.Dependencies, dep)
		}
		out = append(out, m)
	}
	slices.SortFunc(out, func(a, b Migration) int { return cmp.Compare(a.App, b.App) })
	return out, nil
}

func references(op Operation) []orm.FieldSpec {
	var fields []orm.FieldSpec
	switch o := op.(type) {
	case CreateModel:
		fields = o.Fields
	case AddField:
		fields = []orm.FieldSpec{o.Field}
	case AlterField:
		fields = []orm.FieldSpec{o.Field}
	}
	return slices.DeleteFunc(slices.Clone(fields), func(f orm.FieldSpec) bool { return f.References == "" })
}

func referencedApps(app string, ops []Operation) []string {
	var out []string
	for _, op := range ops {
		for _, f := range references(op) {
			if other, _, _ := strings.Cut(f.References, "."); other != app && !slices.Contains(out, other) {
				out = append(out, other)
			}
		}
	}
	slices.Sort(out)
	return out
}

// creates reports whether others creates a model that ops refer to.
func creates(others, ops []Operation) bool {
	made := map[string]bool{}
	for _, op := range others {
		if c, ok := op.(CreateModel); ok {
			made[c.Name] = true
		}
	}
	for _, op := range ops {
		for _, f := range references(op) {
			if _, model, _ := strings.Cut(f.References, "."); made[model] {
				return true
			}
		}
	}
	return false
}

func diff(from, to *State) map[string][]Operation {
	ops := map[string][]Operation{}
	add := func(app string, op Operation) { ops[app] = append(ops[app], op) }

	var created []*ModelState
	for _, m := range to.sorted() {
		if from.models[m.label()] == nil {
			created = append(created, m)
		}
	}
	// Create referenced models first. A cycle within an app is broken by adding
	// the offending foreign key afterwards.
	pending := map[string]bool{}
	for _, m := range created {
		pending[m.label()] = true
	}
	type late struct {
		model *ModelState
		field orm.FieldSpec
	}
	var deferred []late
	var regrouped []*ModelState // constraints that wait for a deferred field
	for len(created) > 0 {
		blocked := func(m *ModelState, f orm.FieldSpec) bool {
			return f.References != m.label() && pending[f.References] && strings.HasPrefix(f.References, m.App+".")
		}
		next := slices.IndexFunc(created, func(m *ModelState) bool {
			return !slices.ContainsFunc(m.Fields, func(f orm.FieldSpec) bool { return blocked(m, f) })
		})
		op := CreateModel{}
		m := created[max(next, 0)]
		op.Name, op.Table = m.Name, m.Table
		inGroup := map[string]bool{}
		for _, f := range m.Fields {
			if blocked(m, f) {
				deferred = append(deferred, late{m, f})
				inGroup[f.Name] = true
			} else {
				op.Fields = append(op.Fields, f)
			}
		}
		op.UniqueTogether, op.Indexes = m.UniqueTogether, m.Indexes
		usesLate := func(g []string) bool {
			return slices.ContainsFunc(g, func(n string) bool { return inGroup[n] })
		}
		if slices.ContainsFunc(m.UniqueTogether, usesLate) || slices.ContainsFunc(m.Indexes, usesLate) {
			op.UniqueTogether, op.Indexes = nil, nil
			regrouped = append(regrouped, m)
		}
		add(m.App, op)
		delete(pending, m.label())
		created = slices.DeleteFunc(created, func(x *ModelState) bool { return x == m })
	}
	for _, d := range deferred {
		add(d.model.App, AddField{d.model.Name, d.field})
	}
	for _, m := range regrouped {
		add(m.App, AlterConstraints{m.Name, m.UniqueTogether, m.Indexes})
	}

	for _, m := range to.sorted() {
		old := from.models[m.label()]
		if old == nil {
			continue
		}
		regroup := !sameGroups(old.UniqueTogether, m.UniqueTogether) || !sameGroups(old.Indexes, m.Indexes)
		removes := slices.ContainsFunc(old.Fields, func(f orm.FieldSpec) bool { return m.fieldIndex(f.Name) < 0 })
		if regroup && removes { // so that dropped columns are no longer constrained
			keep := func(groups [][]string) (out [][]string) {
				for _, g := range groups {
					if !slices.ContainsFunc(g, func(n string) bool { return m.fieldIndex(n) < 0 }) {
						out = append(out, g)
					}
				}
				return out
			}
			add(m.App, AlterConstraints{m.Name, keep(old.UniqueTogether), keep(old.Indexes)})
		}
		for _, f := range old.Fields {
			if m.fieldIndex(f.Name) < 0 {
				add(m.App, RemoveField{m.Name, f.Name})
			}
		}
		for _, f := range m.Fields {
			if prev, ok := old.field(f.Name); !ok {
				add(m.App, AddField{m.Name, f})
			} else if prev != f {
				add(m.App, AlterField{m.Name, f})
			}
		}
		if regroup {
			add(m.App, AlterConstraints{m.Name, m.UniqueTogether, m.Indexes})
		}
	}

	// Delete models, those holding references first.
	var gone []*ModelState
	for _, m := range from.sorted() {
		if to.models[m.label()] == nil {
			gone = append(gone, m)
		}
	}
	for len(gone) > 0 {
		next := slices.IndexFunc(gone, func(m *ModelState) bool {
			return !slices.ContainsFunc(gone, func(o *ModelState) bool {
				return o != m && slices.ContainsFunc(o.Fields, func(f orm.FieldSpec) bool { return f.References == m.label() })
			})
		})
		m := gone[max(next, 0)]
		add(m.App, DeleteModel{m.Name})
		gone = slices.DeleteFunc(gone, func(x *ModelState) bool { return x == m })
	}
	return ops
}

var unsafeName = regexp.MustCompile(`[^a-z0-9_]+`)

func (g *Graph) nextName(app, name string, ops []Operation) string {
	n := 0
	for k := range g.nodes {
		if k.App == app {
			prefix, _, _ := strings.Cut(k.Name, "_")
			if v, err := strconv.Atoi(prefix); err == nil {
				n = max(n, v)
			}
		}
	}
	if name == "" {
		name = "auto"
		if n == 0 {
			name = "initial"
		} else if len(ops) > 0 {
			var parts []string
			for _, op := range ops {
				switch o := op.(type) {
				case CreateModel:
					parts = append(parts, o.Name)
				case DeleteModel:
					parts = append(parts, "delete_"+o.Name)
				case AddField:
					parts = append(parts, o.Model+"_"+o.Field.Name)
				case RemoveField:
					parts = append(parts, "remove_"+o.Model+"_"+o.Name)
				case AlterField:
					parts = append(parts, "alter_"+o.Model+"_"+o.Field.Name)
				case AlterConstraints:
					parts = append(parts, o.Model+"_constraints")
				}
			}
			if name = strings.Join(parts, "_"); len(name) > 50 {
				name = parts[0] + "_and_more"
			}
		}
	}
	name = unsafeName.ReplaceAllString(strings.ToLower(name), "_")
	return fmt.Sprintf("%04d_%s", n+1, name)
}

// Empty returns a migration with no operations, to be filled in by hand.
func (g *Graph) Empty(app, name string) Migration {
	m := Migration{App: app, Name: g.nextName(app, name, nil)}
	if leaves := g.leaves(app); len(leaves) > 0 {
		m.Dependencies = leaves[:1]
	}
	return m
}

// Write saves m as a Go file in dir and returns its path. The file belongs to
// the app's own package, so it is compiled in automatically.
func Write(m Migration, dir, pkg string) (string, error) {
	src, err := format.Source([]byte(source(m, pkg)))
	if err != nil {
		return "", fmt.Errorf("generating %s: %w", m.key(), err)
	}
	// The suffix keeps names ending in _test or _windows from being special.
	path := filepath.Join(dir, m.Name+"_migration.go")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return "", err
	}
	if _, err := f.Write(src); err != nil {
		f.Close()
		return "", err
	}
	return path, f.Close()
}

func source(m Migration, pkg string) string {
	var ops strings.Builder
	for _, op := range m.Operations {
		ops.WriteString("migrations." + operationSource(op) + ",\n")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "package %s\n\nimport (\n\"djinn/migrations\"\n", pkg)
	if strings.Contains(ops.String(), "orm.") {
		b.WriteString("\"djinn/orm\"\n")
	}
	fmt.Fprintf(&b, ")\n\nfunc init() {\nmigrations.Register(migrations.Migration{\nApp: %q,\nName: %q,\n", m.App, m.Name)
	if len(m.Dependencies) > 0 {
		b.WriteString("Dependencies: []migrations.Key{\n")
		for _, d := range m.Dependencies {
			fmt.Fprintf(&b, "{App: %q, Name: %q},\n", d.App, d.Name)
		}
		b.WriteString("},\n")
	}
	b.WriteString("Operations: []migrations.Operation{\n" + ops.String() + "},\n})\n}\n")
	return b.String()
}

func operationSource(op Operation) string {
	switch o := op.(type) {
	case CreateModel:
		s := fmt.Sprintf("CreateModel{\nName: %q,\nTable: %q,\nFields: []orm.FieldSpec{\n", o.Name, o.Table)
		for _, f := range o.Fields {
			s += fieldSource(f) + ",\n"
		}
		return s + "},\n" + groupSource("UniqueTogether", o.UniqueTogether) + groupSource("Indexes", o.Indexes) + "}"
	case DeleteModel:
		return fmt.Sprintf("DeleteModel{Name: %q}", o.Name)
	case AddField:
		return fmt.Sprintf("AddField{Model: %q, Field: orm.FieldSpec%s}", o.Model, fieldSource(o.Field))
	case AlterField:
		return fmt.Sprintf("AlterField{Model: %q, Field: orm.FieldSpec%s}", o.Model, fieldSource(o.Field))
	case RemoveField:
		return fmt.Sprintf("RemoveField{Model: %q, Name: %q}", o.Model, o.Name)
	case AlterConstraints:
		return fmt.Sprintf("AlterConstraints{\nModel: %q,\n%s%s}", o.Model,
			groupSource("UniqueTogether", o.UniqueTogether), groupSource("Indexes", o.Indexes))
	}
	panic(fmt.Sprintf("migrations: %T is not generated", op))
}

func groupSource(name string, groups [][]string) string {
	if len(groups) == 0 {
		return ""
	}
	return fmt.Sprintf("%s: %#v,\n", name, groups)
}

func fieldSource(f orm.FieldSpec) string {
	parts := []string{fmt.Sprintf("Name: %q", f.Name)}
	add := func(ok bool, format string, v any) {
		if ok {
			parts = append(parts, fmt.Sprintf(format, v))
		}
	}
	kinds := map[orm.Kind]string{
		orm.AutoField: "AutoField", orm.CharField: "CharField", orm.TextField: "TextField",
		orm.IntegerField: "IntegerField", orm.BigIntegerField: "BigIntegerField", orm.BooleanField: "BooleanField",
		orm.FloatField: "FloatField", orm.DateTimeField: "DateTimeField", orm.DateField: "DateField",
		orm.BinaryField: "BinaryField", orm.JSONField: "JSONField", orm.ForeignKeyField: "ForeignKeyField",
	}
	rules := map[orm.OnDelete]string{orm.Cascade: "Cascade", orm.Restrict: "Restrict", orm.SetNull: "SetNull"}
	add(f.Column != "", "Column: %q", f.Column)
	add(true, "Kind: orm.%s", kinds[f.Kind])
	add(f.MaxLength > 0, "MaxLength: %d", f.MaxLength)
	add(f.Null, "Null: %t", f.Null)
	add(f.Unique, "Unique: %t", f.Unique)
	add(f.Index, "Index: %t", f.Index)
	add(f.Default != "", "Default: %q", f.Default)
	add(f.References != "", "References: %q", f.References)
	add(f.OnDelete != "", "OnDelete: orm.%s", rules[f.OnDelete])
	return "{" + strings.Join(parts, ", ") + "}"
}
