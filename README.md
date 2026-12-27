# djinn

Django's ideas, rebuilt in Go: an ORM with generated migrations, the Django
template language, forms, sessions, authentication and an admin site. A project
compiles to one binary with its templates and static files inside.

It is an early version. It is not wire- or API-compatible with Django, and it
has not been used in production.

## Start

Needs Go 1.27. From this directory:

```sh
go install ./cmd/djinn
cd ~/somewhere
djinn startproject mysite && cd mysite
go run . migrate
go run . createsuperuser
go run . runserver          # then open http://127.0.0.1:8000/admin/
```

`example/` is the polls site from Django's tutorial. Run the same commands there.

## Models and queries

```go
type Post struct {
	orm.Model
	Title   string            `orm:"max_length=200"`
	Status  string            `orm:"max_length=10;default=draft;choices=draft:Draft|live:Live"`
	Author  orm.FK[auth.User] `orm:"on_delete=restrict"`
	Summary *string           // a pointer allows null
	Created time.Time         `orm:"auto_now_add"`
}

posts := orm.Objects[Post](r.DB)
live, err := posts.
	Filter(orm.Q{"status": "live", "author__username__startswith": "a"}).
	SelectRelated("author").OrderBy("-created").Limit(10).All(ctx)

posts.Filter(orm.Or(orm.Q{"id": 1}, orm.Q{"title__icontains": "go"})).Exists(ctx)
counters.Filter(orm.Q{"id": 1}).Update(ctx, orm.Values{"hits": orm.F("hits").Add(1)})
err = db.Atomic(ctx, func(tx *orm.DB) error { return tx.Save(ctx, &post) })
```

Tag options: `max_length`, `default`, `choices`, `unique`, `index`, `null` (foreign
keys), `on_delete`, `blank`, `email`, `url`, `slug`, `json`, `auto_now`,
`auto_now_add`, `readonly`, `verbose`, `help`, `column`. SQLite and PostgreSQL
are supported.

After changing a model, run `go run . makemigrations` and `go run . migrate`.
Migrations are Go files in the app's own package.

## Views

```go
var Routes = []djinn.Route{
	djinn.Path("<int:id>/", detail, "detail"),
}

func detail(r *djinn.Request) (*djinn.Response, error) {
	post, err := web.Get404(orm.Objects[Post](r.DB).Get(r.Ctx(), orm.Q{"id": r.ParamInt("id")}))
	if err != nil {
		return nil, err
	}
	return djinn.Render(r, "blog/detail.html", djinn.Vars{"post": post})
}
```

Templates use Django's syntax: `{% extends %}`, `{% url 'blog:detail' post.id %}`,
`{{ post.created|date:"j M Y" }}`.

## Different from Django on purpose

- The database handle is passed explicitly, so a transaction is visible in the code.
- Reading an unloaded relation in a template is an error, not a hidden query.
- Defaults apply through `orm.New[T]()`, since Go cannot tell an unset field from a zero one.
- The database enforces `on_delete`. There are no delete signals.
- Renamed fields are not detected. Edit the generated migration to use `RenameField`.
- Staff who are not superusers can only view in the admin, unless `admin.Options.Can` says otherwise.

## Not built yet

Many-to-many fields, reverse relation lookups, `annotate`, groups and per-model
permissions, file fields, inline and bulk admin editing, password reset by
email, caching, signals, translations, class-based views, async, and reloading
the server when Go code changes (templates do reload in debug mode).

## Tests

```sh
go test ./...
DJINN_TEST_POSTGRES='postgres://user@localhost/db?sslmode=disable' go test ./...
```

Without the variable, only SQLite is tested. `djinntest` has a client for testing
your own projects.
