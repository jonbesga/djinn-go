// Package admin is a generated site for managing a project's data. It needs
// sessions.App, auth.App and messages.App.
package admin

import (
	"context"
	"embed"
	"reflect"
	"slices"
	"strings"
	"time"

	"djinn"
	"djinn/contrib/auth"
	"djinn/forms"
	"djinn/orm"
)

//go:embed templates static
var files embed.FS

// App adds the admin's templates, styles and history table to a project.
var App = djinn.App{
	Label:     "admin",
	Models:    []any{LogEntry{}},
	Templates: djinn.Sub(files, "templates"),
	Static:    djinn.Sub(files, "static"),
}

// LogEntry records a change made through the admin.
type LogEntry struct {
	orm.Model
	User     orm.FK[auth.User] `orm:"null;on_delete=set_null"`
	Action   Action            `orm:"max_length=10"`
	Label    string            `orm:"max_length=200;help=The model, as app.Model"`
	ObjectID int64
	Object   string    `orm:"max_length=200"`
	Time     time.Time `orm:"auto_now_add;index"`
}

func (LogEntry) Meta() orm.Options {
	return orm.Options{Ordering: []string{"-time", "-id"}, VerboseNamePlural: "log entries"}
}

// Action is something a user can do to a model's objects.
type Action string

const (
	View   Action = "view"
	Add    Action = "add"
	Change Action = "change"
	Delete Action = "delete"
)

// Options controls how a model appears in the admin. The zero value works.
type Options struct {
	ListDisplay  []string // fields, or methods without arguments
	ListFilter   []string // boolean, choice and foreign key fields
	SearchFields []string // text fields; may follow relations
	Ordering     []string
	PageSize     int // defaults to 50

	Fields  []string // form fields; defaults to every editable field
	Exclude []string
	// Extra adds form fields that are not on the model, for BeforeSave to
	// use. obj has a zero ID when adding.
	Extra func(obj any) []*forms.Field

	// Can decides what a staff member may do. By default superusers may do
	// everything and others may only view.
	Can func(u *auth.User, action Action) bool

	// BeforeSave can change obj after validation. Add errors to the form to
	// refuse the change; return an error only for failures.
	BeforeSave func(r *djinn.Request, obj any, form *forms.ModelForm) error
}

type registration struct {
	Options
	model any // zero value
}

// Site is a set of models to manage. Create one with New.
type Site struct {
	title  string
	models []*registration
}

// New returns a site that already manages user accounts.
func New(title string) *Site {
	s := &Site{title: title}
	Register[auth.User](s, Options{
		ListDisplay:  []string{"username", "email", "full_name", "is_staff", "is_active", "last_login"},
		ListFilter:   []string{"is_staff", "is_superuser", "is_active"},
		SearchFields: []string{"username", "email", "first_name", "last_name"},
		Extra: func(obj any) []*forms.Field {
			opts := []forms.Option{forms.Attr("autocomplete", "new-password")}
			if obj.(*auth.User).ID != 0 {
				opts = append(opts, forms.Optional(), forms.Label("New password"), forms.Help("Leave empty to keep the current one"))
			}
			return []*forms.Field{forms.Password("password", opts...)}
		},
		BeforeSave: func(r *djinn.Request, obj any, form *forms.ModelForm) error {
			u, password := obj.(*auth.User), form.Text("password")
			if password == "" {
				return nil
			}
			if err := auth.ValidatePassword(password, u.Username); err != nil {
				form.AddError("password", err.Error())
				return nil
			}
			u.SetPassword(password)
			if me := auth.CurrentUser(r); me.ID == u.ID {
				return auth.KeepSession(r, u)
			}
			return nil
		},
	})
	return s
}

// Register adds model T to the site, replacing any earlier registration.
func Register[T any](s *Site, opts Options) {
	reg := &registration{Options: opts, model: *new(T)}
	if reg.PageSize <= 0 {
		reg.PageSize = 50
	}
	s.models = slices.DeleteFunc(s.models, func(r *registration) bool {
		return reflect.TypeOf(r.model) == reflect.TypeOf(reg.model)
	})
	s.models = append(s.models, reg)
}

func (g *registration) can(u *auth.User, a Action) bool {
	if g.Can != nil {
		return g.Can(u, a)
	}
	return u.IsSuperuser || a == View
}

func (g *registration) meta() *orm.Meta {
	m, err := orm.MetaFor(g.model)
	if err != nil {
		panic(err)
	}
	return m
}

func (s *Site) find(app, name string) *registration {
	for _, g := range s.models {
		if m := g.meta(); m.App == app && strings.ToLower(m.Name) == name {
			return g
		}
	}
	return nil
}

// Routes returns the site's views. Mount them under the namespace "admin":
// djinn.Include("admin/", "admin", site.Routes()...).
func (s *Site) Routes() []djinn.Route {
	return []djinn.Route{
		djinn.Path("", s.staff(s.index), "index"),
		djinn.Path("login/", s.login, "login"),
		djinn.Path("logout/", djinn.Methods(s.logout, "POST"), "logout"),
		djinn.Path("<slug:app>/<slug:model>/", s.staff(s.model(s.list, View)), "list"),
		djinn.Path("<slug:app>/<slug:model>/add/", s.staff(s.model(s.edit, Add)), "add"),
		djinn.Path("<slug:app>/<slug:model>/<int:id>/", s.staff(s.model(s.edit, View)), "change"),
		djinn.Path("<slug:app>/<slug:model>/<int:id>/delete/", s.staff(s.model(s.delete, Delete)), "delete"),
	}
}

func (s *Site) staff(view djinn.View) djinn.View {
	return func(r *djinn.Request) (*djinn.Response, error) {
		u := auth.CurrentUser(r)
		if u == nil {
			login, err := r.Reverse("admin:login")
			if err != nil {
				return nil, err
			}
			return djinn.RedirectTo(auth.LoginURL(r, login)), nil
		}
		if !u.IsStaff {
			return nil, djinn.Forbidden("Your account does not have access to the admin.")
		}
		return view(r)
	}
}

func (s *Site) login(r *djinn.Request) (*djinn.Response, error) {
	home, err := r.Reverse("admin:index")
	if err != nil {
		return nil, err
	}
	return djinn.Methods(auth.Login("admin/login.html", home), "GET", "POST")(r)
}

func (s *Site) logout(r *djinn.Request) (*djinn.Response, error) {
	auth.LogOut(r)
	return djinn.Redirect(r, "admin:login")
}

type modelView func(r *djinn.Request, g *registration, meta *orm.Meta) (*djinn.Response, error)

func (s *Site) model(view modelView, need Action) djinn.View {
	return func(r *djinn.Request) (*djinn.Response, error) {
		g := s.find(r.Param("app"), r.Param("model"))
		if g == nil {
			return nil, djinn.NotFound("The admin does not manage this model.")
		}
		if !g.can(auth.CurrentUser(r), need) {
			return nil, djinn.Forbidden("You do not have permission to do this.")
		}
		return view(r, g, g.meta())
	}
}

type navItem struct {
	Name, URL string
	Active    bool
	AddURL    string
	Count     int
}

type navApp struct {
	Name  string
	Items []navItem
}

func path(r *djinn.Request, route string, m *orm.Meta, args ...any) string {
	u, err := r.Reverse("admin:"+route, append([]any{m.App, strings.ToLower(m.Name)}, args...)...)
	if err != nil {
		panic(err) // the site is mounted under another namespace
	}
	return u
}

func capital(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func (s *Site) nav(r *djinn.Request, current *orm.Meta) []navApp {
	u := auth.CurrentUser(r)
	var apps []navApp
	for _, g := range s.models {
		m := g.meta()
		if !g.can(u, View) {
			continue
		}
		item := navItem{Name: capital(m.VerboseNamePlural), URL: path(r, "list", m), Active: m == current}
		if g.can(u, Add) {
			item.AddURL = path(r, "add", m)
		}
		i := slices.IndexFunc(apps, func(a navApp) bool { return a.Name == capital(m.App) })
		if i < 0 {
			i, apps = len(apps), append(apps, navApp{Name: capital(m.App)})
		}
		apps[i].Items = append(apps[i].Items, item)
	}
	slices.SortStableFunc(apps, func(a, b navApp) int { return strings.Compare(a.Name, b.Name) })
	return apps
}

func (s *Site) render(r *djinn.Request, template string, meta *orm.Meta, vars djinn.Vars) (*djinn.Response, error) {
	vars["site_title"] = s.title
	vars["nav"] = s.nav(r, meta)
	if meta != nil {
		vars["name"], vars["name_plural"] = meta.VerboseName, meta.VerboseNamePlural
		vars["list_url"] = path(r, "list", meta)
	}
	return djinn.Render(r, "admin/"+template, vars)
}

func (s *Site) index(r *djinn.Request) (*djinn.Response, error) {
	apps := s.nav(r, nil)
	for i, a := range apps {
		for j, item := range a.Items {
			for _, g := range s.models {
				if m := g.meta(); path(r, "list", m) == item.URL {
					n, err := orm.NewQuery(r.DB, m).Count(r.Ctx())
					if err != nil {
						return nil, err
					}
					apps[i].Items[j].Count = n
				}
			}
		}
	}
	// Only show history of models this user can see.
	var labels []string
	for _, g := range s.models {
		if g.can(auth.CurrentUser(r), View) {
			labels = append(labels, g.meta().Label())
		}
	}
	log, err := orm.Objects[LogEntry](r.DB).Filter(orm.Q{"label__in": labels}).SelectRelated("user").Limit(10).All(r.Ctx())
	if err != nil {
		return nil, err
	}
	return s.render(r, "index.html", nil, djinn.Vars{"apps": apps, "log": log})
}

func record(ctx context.Context, tx *orm.DB, u *auth.User, a Action, meta *orm.Meta, id int64, name string) error {
	if r := []rune(name); len(r) > 200 {
		name = string(r[:199]) + "…"
	}
	return tx.Save(ctx, &LogEntry{User: orm.Ref(u), Action: a, Label: meta.Label(), ObjectID: id, Object: name})
}

func (s *Site) object(r *djinn.Request, meta *orm.Meta) (any, error) {
	return orm.NewQuery(r.DB, meta).Get(r.Ctx(), orm.Q{"id": r.ParamInt("id")})
}
