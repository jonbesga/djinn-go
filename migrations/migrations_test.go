package migrations

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"djinn/internal/testdb"
	"djinn/orm"
)

func model(app, name string, fields ...orm.FieldSpec) *ModelState {
	return &ModelState{App: app, Name: name, Table: app + "_" + strings.ToLower(name),
		Fields: append([]orm.FieldSpec{{Name: "id", Kind: orm.AutoField}}, fields...)}
}

func stateOf(models ...*ModelState) *State {
	s := newState()
	for _, m := range models {
		s.models[m.label()] = m
	}
	return s
}

func text(name string) orm.FieldSpec { return orm.FieldSpec{Name: name, Kind: orm.TextField} }
func fk(name, ref string) orm.FieldSpec {
	return orm.FieldSpec{Name: name, Kind: orm.ForeignKeyField, References: ref, OnDelete: orm.Cascade, Index: true}
}

// history turns successive states into a chain of migrations for app "a".
func history(t *testing.T, states ...*State) *Graph {
	t.Helper()
	nodes, prev := map[Key]*Migration{}, newState()
	var deps []Key
	for i, s := range states {
		name := string(rune('1'+i)) + "_step"
		nodes[Key{"a", name}] = &Migration{App: "a", Name: name, Dependencies: deps, Operations: diff(prev, s)["a"]}
		deps, prev = []Key{{"a", name}}, s
	}
	g, err := newGraph(nodes)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func mustExec(t *testing.T, db *orm.DB, sql string) {
	t.Helper()
	if _, err := db.Exec(context.Background(), sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func scalar(t *testing.T, db *orm.DB, sql string) string {
	t.Helper()
	rows, err := db.Query(context.Background(), sql)
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	defer rows.Close()
	var out string
	if rows.Next() {
		if err := rows.Scan(&out); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func TestAlterKeepsDataAndReverses(t *testing.T) {
	author := model("a", "Author", text("name"))
	post := func(fields ...orm.FieldSpec) *ModelState { return model("a", "Post", fields...) }
	first := stateOf(author, post(fk("author", "a.Author"), text("title")))

	// Alter the *referenced* table too: a careless rebuild would cascade.
	bio := orm.FieldSpec{Name: "bio", Kind: orm.CharField, MaxLength: 20, Default: "it's new", Unique: false}
	author2 := model("a", "Author", text("name"), bio)
	nullTitle := text("title")
	nullTitle.Null, nullTitle.Unique = true, true
	score := orm.FieldSpec{Name: "score", Kind: orm.IntegerField, Default: "7"}
	post2 := post(fk("author", "a.Author"), nullTitle, score, orm.FieldSpec{Name: "ok", Kind: orm.BooleanField, Default: "true"})
	post2.UniqueTogether = [][]string{{"author", "score"}}
	second := stateOf(author2, post2)

	testdb.Each(t, func(t *testing.T, db *orm.DB) {
		ctx := context.Background()
		g := history(t, first, second)
		if err := g.Migrate(ctx, db, Target{"a", "1"}, nil); err != nil {
			t.Fatal(err)
		}
		mustExec(t, db, `INSERT INTO a_author (name) VALUES ('ada')`)
		mustExec(t, db, `INSERT INTO a_post (author_id, title) VALUES (1, 'hello')`)
		if err := g.Migrate(ctx, db, Target{}, nil); err != nil {
			t.Fatal(err)
		}
		if got := scalar(t, db, `SELECT title FROM a_post WHERE score = 7 AND ok`); got != "hello" {
			t.Errorf("post after migrating = %q", got)
		}
		if got := scalar(t, db, `SELECT bio FROM a_author`); got != "it's new" {
			t.Errorf("bio = %q", got)
		}
		if _, err := db.Exec(ctx, `INSERT INTO a_post (author_id, title, score, ok) VALUES (1, 'x', 7, true)`); !orm.IsUniqueViolation(err) {
			t.Errorf("unique_together not enforced: %v", err)
		}
		if _, err := db.Exec(ctx, `INSERT INTO a_post (author_id, title, score, ok) VALUES (99, 'x', 1, true)`); !orm.IsForeignKeyViolation(err) {
			t.Errorf("foreign key not enforced: %v", err)
		}

		if err := g.Migrate(ctx, db, Target{"a", "1"}, nil); err != nil {
			t.Fatal(err)
		}
		if got := scalar(t, db, `SELECT title FROM a_post`); got != "hello" {
			t.Errorf("post after reversing = %q", got)
		}
		if _, err := db.Query(ctx, `SELECT score FROM a_post`); err == nil {
			t.Error("score still exists after reversing")
		}
		mustExec(t, db, `DELETE FROM a_author`)
		if got := scalar(t, db, `SELECT count(*) FROM a_post`); got != "0" {
			t.Errorf("cascade left %s posts", got)
		}
		if err := g.Migrate(ctx, db, Target{"a", "zero"}, nil); err != nil {
			t.Fatal(err)
		}
		if applied, _ := Applied(ctx, db); len(applied) != 0 {
			t.Errorf("still applied: %v", applied)
		}
	})
}

func TestCyclesAndDeletes(t *testing.T) {
	left := model("a", "Left", fk("right", "a.Right"))
	left.UniqueTogether = [][]string{{"right", "id"}}
	optional := fk("parent", "a.Right")
	optional.Null = true
	cyclic := stateOf(left, model("a", "Right", fk("left", "a.Left"), optional))
	testdb.Each(t, func(t *testing.T, db *orm.DB) {
		g := history(t, cyclic, stateOf(model("a", "Other", text("x"))))
		if err := g.Migrate(context.Background(), db, Target{"a", "1"}, nil); err != nil {
			t.Fatal(err)
		}
		if g.nodes[Key{"a", "1_step"}].Operations == nil {
			t.Fatal("no operations")
		}
	})
	s, err := history(t, cyclic).state()
	if err != nil {
		t.Fatal(err)
	}
	if left := diff(s, cyclic); len(left) != 0 {
		t.Errorf("history does not reproduce the models: %v", left)
	}
}

func TestRenameField(t *testing.T) {
	first := stateOf(model("a", "Author"), model("a", "Post", fk("author", "a.Author"), text("title")))
	testdb.Each(t, func(t *testing.T, db *orm.DB) {
		ctx := context.Background()
		g := history(t, first)
		k := Key{"a", "2_rename"}
		g.nodes[k] = &Migration{App: "a", Name: k.Name, Dependencies: []Key{{"a", "1_step"}},
			Operations: []Operation{RenameField{"Post", "title", "headline"}, RenameField{"Post", "author", "writer"}}}
		g, err := newGraph(g.nodes)
		if err != nil {
			t.Fatal(err)
		}
		if err := g.Migrate(ctx, db, Target{"a", "1"}, nil); err != nil {
			t.Fatal(err)
		}
		if db.Dialect() == orm.Postgres {
			mustExec(t, db, `INSERT INTO a_author DEFAULT VALUES`)
		} else {
			mustExec(t, db, `INSERT INTO a_author (id) VALUES (1)`)
		}
		mustExec(t, db, `INSERT INTO a_post (author_id, title) VALUES (1, 'kept')`)
		if err := g.Migrate(ctx, db, Target{}, nil); err != nil {
			t.Fatal(err)
		}
		if got := scalar(t, db, `SELECT headline FROM a_post WHERE writer_id = 1`); got != "kept" {
			t.Errorf("headline = %q", got)
		}
		if err := g.Migrate(ctx, db, Target{"a", "1"}, nil); err != nil {
			t.Fatal(err)
		}
		if got := scalar(t, db, `SELECT title FROM a_post WHERE author_id = 1`); got != "kept" {
			t.Errorf("title = %q", got)
		}
	})
}

func TestFailedMigrationRollsBack(t *testing.T) {
	testdb.Each(t, func(t *testing.T, db *orm.DB) {
		g, err := newGraph(map[Key]*Migration{{"a", "1"}: {App: "a", Name: "1", Operations: []Operation{
			CreateModel{Name: "X", Table: "a_x", Fields: []orm.FieldSpec{{Name: "id", Kind: orm.AutoField}}},
			RunSQL{SQL: "THIS IS NOT SQL"},
		}}})
		if err != nil {
			t.Fatal(err)
		}
		if err := g.Migrate(context.Background(), db, Target{}, nil); err == nil {
			t.Fatal("expected an error")
		}
		if _, err := db.Query(context.Background(), "SELECT * FROM a_x"); err == nil {
			t.Error("table survived the rollback")
		}
	})
}

func TestGeneratedSourceCompiles(t *testing.T) {
	m := model("a", "Post", fk("author", "a.Post"), text("title"),
		orm.FieldSpec{Name: "n", Kind: orm.CharField, MaxLength: 5, Default: `quo"te`, Unique: true})
	m.Indexes = [][]string{{"title", "n"}}
	mig := Migration{App: "a", Name: "0001_initial_test", Dependencies: []Key{{"b", "0001_initial"}},
		Operations: append(diff(newState(), stateOf(m))["a"], RemoveField{"Post", "n"}, DeleteModel{"Post"},
			AlterField{"Post", text("title")}, AddField{"Post", text("z")}, AlterConstraints{Model: "Post"})}
	dir, err := os.MkdirTemp(".", "gen")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path, err := Write(mig, dir, "gen")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("go", "vet", "./"+dir).CombinedOutput(); err != nil {
		src, _ := os.ReadFile(path)
		t.Fatalf("%s\n%s", out, src)
	}
	if _, err := Write(mig, dir, "gen"); err == nil {
		t.Error("an existing migration was overwritten")
	}
	if filepath.Base(path) != "0001_initial_test_migration.go" {
		t.Error(path)
	}
}

func TestGraphErrors(t *testing.T) {
	for want, nodes := range map[string]map[Key]*Migration{
		"does not exist": {{"a", "1"}: {App: "a", Name: "1", Dependencies: []Key{{"b", "1"}}}},
		"conflicting":    {{"a", "1"}: {App: "a", Name: "1"}, {"a", "2"}: {App: "a", Name: "2"}},
		"each other": {{"a", "1"}: {App: "a", Name: "1", Dependencies: []Key{{"a", "2"}}},
			{"a", "2"}: {App: "a", Name: "2", Dependencies: []Key{{"a", "1"}}}},
	} {
		if _, err := newGraph(nodes); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
}
