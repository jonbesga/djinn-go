// Command example is the polls site from Django's tutorial, built with djinn.
package main

import (
	"log"
	"os"

	"djinn"
	"djinn/contrib/admin"
	"djinn/contrib/auth"
	"djinn/contrib/messages"
	"djinn/contrib/sessions"
	"djinn/example/polls"
	"djinn/orm"
	"djinn/orm/postgres"
	"djinn/orm/sqlite"
)

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func open() (*orm.DB, error) {
	if url := os.Getenv("DATABASE_URL"); url != "" {
		return postgres.Open(url)
	}
	return sqlite.Open(env("SQLITE_PATH", "db.sqlite3"))
}

func project(db *orm.DB) *djinn.Project {
	site := admin.New("Polls admin")
	polls.RegisterAdmin(site)
	return &djinn.Project{
		Settings: djinn.Settings{
			SecretKey: env("SECRET_KEY", "insecure-key-for-local-development-only"),
			Debug:     true,
			DB:        db,
		},
		Apps: []djinn.App{sessions.App, auth.App, messages.App, admin.App, polls.App},
		Routes: []djinn.Route{
			djinn.Path("", func(r *djinn.Request) (*djinn.Response, error) { return djinn.Redirect(r, "polls:index") }, "home"),
			djinn.Include("polls/", "polls", polls.Routes...),
			djinn.Include("accounts/", "", auth.Routes...),
			djinn.Include("admin/", "admin", site.Routes()...),
		},
	}
}

func main() {
	db, err := open()
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	project(db).Main()
}
