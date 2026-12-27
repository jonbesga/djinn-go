// Package djinn is a web framework for Go modelled on Django: an ORM with
// migrations, a template language, forms, authentication and an admin site.
//
// A project is a set of settings, a list of apps and some routes:
//
//	func main() {
//		djinn.Project{
//			Settings: djinn.Settings{SecretKey: key, DB: db, Debug: true},
//			Apps:     []djinn.App{sessions.App, auth.App, blog.App},
//			Routes:   []djinn.Route{djinn.Include("blog/", "blog", blog.Routes...)},
//		}.Main()
//	}
package djinn

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"djinn/orm"
	"djinn/templates"
	"djinn/web"
)

// The most used names from the other packages, for convenience.
type (
	Settings   = web.Settings
	Request    = web.Request
	Response   = web.Response
	Route      = web.Route
	View       = web.View
	Middleware = web.Middleware
	Vars       = templates.Vars
)

var (
	Path       = web.Path
	Include    = web.Include
	Methods    = web.Methods
	Render     = web.Render
	Redirect   = web.Redirect
	RedirectTo = web.RedirectTo
	JSON       = web.JSON
	NotFound   = web.NotFound
	Forbidden  = web.Forbidden
)

// App is a reusable unit of models, templates and behaviour.
type App struct {
	Label      string // prefixes table names; must be unique
	Models     []any  // zero values of the model structs
	Templates  fs.FS
	Static     fs.FS
	Middleware []Middleware
	// Processors add variables to every rendered template.
	Processors []func(*Request) Vars
	Commands   []Command
	// Dir is the app's source directory, where makemigrations writes. It is
	// found from the models' package if empty.
	Dir string
}

// Project ties everything together.
type Project struct {
	Settings Settings
	Apps     []App
	Routes   []Route
	// Templates and Static take precedence over those of the apps.
	Templates fs.FS
	Static    fs.FS
	// Middleware runs inside that of the apps, closest to the view.
	Middleware []Middleware
	Commands   []Command
	// Configure, if set, can add template filters and tags.
	Configure func(*templates.Engine)
}

var labelPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

func (p *Project) labels() []string {
	out := make([]string, len(p.Apps))
	for i, a := range p.Apps {
		out[i] = a.Label
	}
	return out
}

// setup validates the settings and registers every app's models.
func (p *Project) setup() error {
	s := &p.Settings
	if s.DB == nil {
		return errors.New("Settings.DB is not set")
	}
	if len(s.SecretKey) < 32 {
		return errors.New("Settings.SecretKey must be at least 32 characters of random text")
	}
	if !s.Debug && len(s.AllowedHosts) == 0 {
		return errors.New("Settings.AllowedHosts must not be empty when Debug is off")
	}
	if s.StaticURL == "" {
		s.StaticURL = "/static/"
	}
	if !strings.HasPrefix(s.StaticURL, "/") || !strings.HasSuffix(s.StaticURL, "/") {
		return errors.New("Settings.StaticURL must start and end with a slash")
	}
	if s.LoginURL == "" {
		s.LoginURL = "/accounts/login/"
	}
	if s.MaxBodySize == 0 {
		s.MaxBodySize = 10 << 20
	}
	if s.TimeZone == nil {
		s.TimeZone = time.UTC
	}
	if s.Logger == nil {
		s.Logger = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	seen := map[string]bool{}
	for _, a := range p.Apps {
		if !labelPattern.MatchString(a.Label) {
			return fmt.Errorf("app label %q must be lower-case letters, digits and underscores", a.Label)
		}
		if seen[a.Label] {
			return fmt.Errorf("two apps are labelled %q", a.Label)
		}
		seen[a.Label] = true
		if err := orm.Register(a.Label, a.Models...); err != nil {
			return err
		}
	}
	return orm.CheckRelations()
}

// Env prepares the project for use without serving it, for scripts and tests.
func (p *Project) Env() (*web.Env, error) {
	env, _, err := p.build()
	return env, err
}

// Handler returns the project as a standard HTTP handler.
func (p *Project) Handler() (http.Handler, error) {
	_, h, err := p.build()
	return h, err
}

func (p *Project) build() (*web.Env, http.Handler, error) {
	if err := p.setup(); err != nil {
		return nil, nil, fmt.Errorf("djinn: %w", err)
	}
	router, err := web.NewRouter(p.Routes...)
	if err != nil {
		return nil, nil, fmt.Errorf("djinn: %w", err)
	}
	var tpl, static []fs.FS
	if p.Templates != nil {
		tpl = append(tpl, p.Templates)
	}
	if p.Static != nil {
		static = append(static, p.Static)
	}
	env := &web.Env{Settings: &p.Settings, DB: p.Settings.DB, Router: router}
	middleware := []Middleware{web.Security, web.Common}
	for _, a := range p.Apps {
		if a.Templates != nil {
			tpl = append(tpl, a.Templates)
		}
		if a.Static != nil {
			static = append(static, a.Static)
		}
		middleware = append(middleware, a.Middleware...)
		env.Processors = append(env.Processors, a.Processors...)
	}
	middleware = append(append(middleware, web.CSRF), p.Middleware...)
	env.Templates = templates.New(tpl...)
	env.Templates.Reload = p.Settings.Debug
	env.Templates.Location = p.Settings.TimeZone
	h := web.NewHandler(env, middleware, static...)
	if p.Configure != nil {
		p.Configure(env.Templates)
	}
	return env, h, nil
}

// Sub returns a subdirectory of an embedded file system, for use with
// go:embed. It panics if dir is not a valid path.
func Sub(fsys fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(fsys, dir)
	if err != nil {
		panic(err)
	}
	return sub
}
