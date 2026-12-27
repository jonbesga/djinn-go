package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"djinn"
	"djinn/contrib/admin"
	"djinn/contrib/auth"
	"djinn/contrib/sessions"
	"djinn/djinntest"
	"djinn/example/polls"
	"djinn/internal/testdb"
	"djinn/orm"
)

var ctx = context.Background()

type site struct {
	*djinntest.Client
	db       *orm.DB
	project  *djinn.Project
	question *polls.Question
	choices  []*polls.Choice
}

func each(t *testing.T, fn func(t *testing.T, s *site)) {
	auth.Iterations = 1000
	testdb.Each(t, func(t *testing.T, db *orm.DB) {
		p := project(db)
		p.Settings.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
		djinntest.Migrate(t, p)
		s := &site{Client: djinntest.New(t, p), db: db, project: p}
		boss, err := auth.CreateUser(ctx, db, "boss", "", "correct horse", func(u *auth.User) { u.IsStaff, u.IsSuperuser = true, true })
		must(t, err)
		_, err = auth.CreateUser(ctx, db, "helper", "", "correct horse", func(u *auth.User) { u.IsStaff = true })
		must(t, err)
		_, err = auth.CreateUser(ctx, db, "visitor", "", "correct horse")
		must(t, err)
		s.question = &polls.Question{Text: "Tabs <or> spaces?", Status: "open", Author: orm.Ref(boss), PubDate: time.Now().Add(-time.Hour)}
		must(t, db.Save(ctx, s.question))
		s.choices = []*polls.Choice{{Question: orm.Ref(s.question), Text: "Tabs"}, {Question: orm.Ref(s.question), Text: "Spaces"}}
		must(t, orm.Objects[polls.Choice](db).Create(ctx, s.choices...))
		fn(t, s)
	})
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func expect(t *testing.T, r *djinntest.Response, status int, parts ...string) {
	t.Helper()
	if r.Status != status {
		t.Fatalf("status %d (to %q), want %d\n%.1500s", r.Status, r.Location, status, r.Body)
	}
	for _, p := range parts {
		if !strings.Contains(r.Body+r.Location, p) {
			t.Errorf("response lacks %q\n%.3000s", p, r.Body)
		}
	}
}

func login(t *testing.T, c *djinntest.Client, name string) {
	t.Helper()
	expect(t, c.Post("/accounts/login/", "username", name, "password", "correct horse", "next", "/polls/"), 302, "/polls/")
}

func TestVoting(t *testing.T) {
	each(t, func(t *testing.T, s *site) {
		page := fmt.Sprintf("/polls/%d/", s.question.ID)
		expect(t, s.Get("/"), 302, "/polls/")
		expect(t, s.Get("/polls"), 301, "/polls/")
		expect(t, s.Get("/polls/"), 200, "Tabs &lt;or&gt; spaces?", "by boss", "1 hour")
		expect(t, s.Get("/static/polls/polls.css"), 200, "body")
		expect(t, s.Get("/static/polls/"), 404)
		expect(t, s.Get(page), 200, `value="`+fmt.Sprint(s.choices[0].ID)+`"`)
		expect(t, s.Post(page), 200, "Pick one of the choices")
		expect(t, s.Post(page, "choice", "99999"), 200, "Pick one of the choices")
		expect(t, s.Post(page, "choice", "x'"), 200, "Pick one of the choices")
		expect(t, s.Post(page, "choice", fmt.Sprint(s.choices[1].ID)), 302, page+"results/")
		expect(t, s.Get(page+"results/"), 200, "Your vote was counted", "1 vote", "100%")
		if r := s.Get(page + "results/"); strings.Contains(r.Body, "Your vote was counted") {
			t.Error("message shown twice")
		}

		// Simultaneous votes must all count.
		var wg sync.WaitGroup
		for range 20 {
			wg.Go(func() {
				if r := s.Fork().Post(page, "choice", fmt.Sprint(s.choices[1].ID)); r.Status != 302 {
					t.Errorf("concurrent vote: %d", r.Status)
				}
			})
		}
		wg.Wait()
		must(t, s.db.Refresh(ctx, s.choices[1]))
		if s.choices[1].Votes != 21 {
			t.Errorf("votes = %d, want 21", s.choices[1].Votes)
		}

		s.question.Status = "draft"
		must(t, s.db.Save(ctx, s.question, "status"))
		expect(t, s.Get(page), 404)
	})
}

func TestCSRF(t *testing.T) {
	each(t, func(t *testing.T, s *site) {
		s.Get("/accounts/login/")
		s.SkipCSRF = true
		expect(t, s.Post("/accounts/login/", "username", "boss"), 403, "missing or malformed")
		expect(t, s.Fork().Get("/polls/"), 200)
		s.SkipCSRF = false
		req := httptest.NewRequest("POST", "/accounts/login/", nil)
		req.Header.Set("Origin", "https://evil.example")
		expect(t, s.Do(req), 403, "another site")

		// A token belonging to one visitor is no use with another's cookie.
		other := s.Fork()
		other.Get("/accounts/login/")
		req = httptest.NewRequest("POST", "/accounts/login/", nil)
		_, rest, _ := strings.Cut(other.Get("/accounts/login/").Body, `middlewaretoken" value="`)
		req.Header.Set("X-CSRFToken", rest[:strings.Index(rest, `"`)])
		expect(t, s.Do(req), 403, "not valid")
	})
}

func TestLogin(t *testing.T) {
	each(t, func(t *testing.T, s *site) {
		for _, bad := range [][2]string{{"boss", "wrong"}, {"nobody", "correct horse"}, {"BOSS", "correct horse"}} {
			expect(t, s.Post("/accounts/login/", "username", bad[0], "password", bad[1]), 422, "not correct")
		}
		for _, evil := range []string{"https://evil.example/", "//evil.example", `/\evil.example`, "/\t/evil.example", "javascript:alert(1)"} {
			r := s.Fork().Post("/accounts/login/", "username", "visitor", "password", "correct horse", "next", evil)
			if r.Location != "/" {
				t.Errorf("next=%q redirected to %q", evil, r.Location)
			}
		}

		s.SetCookie("sessionid", "planted-by-attacker")
		s.Post("/accounts/login/", "username", "boss", "password", "wrong")
		login(t, s.Client, "boss")
		first := s.Cookie("sessionid")
		if first == "" || first == "planted-by-attacker" {
			t.Fatalf("session key %q was not replaced", first)
		}
		if ok, _ := orm.Objects[sessions.Session](s.db).Filter(orm.Q{"key_hash": first}).Exists(ctx); ok {
			t.Error("the session key is stored in the clear")
		}
		expect(t, s.Get("/polls/"), 200, "/admin/")

		// Changing the password logs out other sessions.
		u, err := orm.Objects[auth.User](s.db).Get(ctx, orm.Q{"username": "boss"})
		must(t, err)
		if u.LastLogin == nil {
			t.Error("last_login was not set")
		}
		u.SetPassword("another password")
		must(t, s.db.Save(ctx, u, "password"))
		expect(t, s.Get("/admin/"), 302, "/admin/login/?next=%2Fadmin%2F")

		login(t, s.Client, "visitor")
		expect(t, s.Get("/admin/"), 403)
		old := s.Cookie("sessionid")
		expect(t, s.Post("/accounts/logout/"), 302)
		s.SetCookie("sessionid", old)
		expect(t, s.Get("/admin/"), 302, "login")

		must2 := func(q orm.Q, v orm.Values) {
			_, err := orm.Objects[auth.User](s.db).Filter(q).Update(ctx, v)
			must(t, err)
		}
		login(t, s.Client, "visitor")
		must2(orm.Q{"username": "visitor"}, orm.Values{"is_active": false})
		expect(t, s.Get("/admin/"), 302, "login")
		expect(t, s.Post("/accounts/login/", "username", "visitor", "password", "correct horse"), 422)
	})
}

func TestAdmin(t *testing.T) {
	each(t, func(t *testing.T, s *site) {
		login(t, s.Client, "boss")
		expect(t, s.Get("/admin/"), 200, "Questions", "Choices", "Users")
		expect(t, s.Get("/static/admin/admin.css"), 200)
		expect(t, s.Get("/admin/polls/nothing/"), 404)
		expect(t, s.Get("/admin/polls/question/999/"), 404)

		// Lists: search, filter, sort, and nonsense parameters.
		expect(t, s.Get("/admin/polls/question/?q=tabs+boss&status=open&o=-text"), 200, "Tabs &lt;or&gt;", `aria-sort="descending"`, "1 question")
		expect(t, s.Get("/admin/polls/question/?q=tabs+zebra"), 200, "No questions match")
		expect(t, s.Get("/admin/polls/question/?status=closed"), 200, "No questions match")
		expect(t, s.Get("/admin/polls/question/?status=%27x&o=;drop&p=-4"), 200, "1 question")
		expect(t, s.Get(fmt.Sprintf("/admin/polls/choice/?question=%d&p=99", s.question.ID)), 200, "2 choices")

		must(t, s.db.Save(ctx, &polls.Question{Text: "Orphan", Status: "closed", PubDate: time.Now()}))
		expect(t, s.Get("/admin/polls/question/?q=orphan"), 200, "<td>–</td>")

		// Adding, with errors first.
		add := "/admin/polls/question/add/"
		expect(t, s.Get(add), 200, `value="draft" selected`)
		expect(t, s.Post(add, "text", " ", "status", "nope", "pub_date", "yesterday"), 422,
			"This field is required.", "available choices", "valid date and time")
		expect(t, s.Post(add, "text", "Vim?", "status", "open", "pub_date", "2026-01-02T03:04:05"), 302, "/admin/polls/question/")
		expect(t, s.Get("/admin/polls/question/"), 200, "“Vim?” was added", "Jan. 2, 2026, 3:04 a.m.")
		q, err := orm.Objects[polls.Question](s.db).SelectRelated("author").Get(ctx, orm.Q{"text": "Vim?"})
		must(t, err)
		if q.Author.Obj().Username != "boss" {
			t.Error("BeforeSave did not set the author")
		}

		// Editing leaves what the form cannot show alone.
		edit := fmt.Sprintf("/admin/polls/question/%d/", s.question.ID)
		must(t, s.db.Refresh(ctx, s.question))
		before := s.question.PubDate
		expect(t, s.Post(edit, "text", "Edited", "status", "open", "pub_date", before.UTC().Format("2006-01-02T15:04:05"), "_continue", ""), 302, edit)
		must(t, s.db.Refresh(ctx, s.question))
		if s.question.Text != "Edited" || !s.question.PubDate.Equal(before) || s.question.Author.ID == 0 {
			t.Errorf("after editing: %+v (was %v)", s.question, before)
		}

		// unique_together, checked in the form.
		expect(t, s.Post("/admin/polls/choice/add/", "text", "Tabs", "votes", "0", "question", fmt.Sprint(s.question.ID)), 422, "already has this question and choice")

		// Users: passwords are set but never shown.
		expect(t, s.Post("/admin/auth/user/add/", "username", "new", "password", "12345678", "is_active", "on"), 422, "only digits")
		expect(t, s.Post("/admin/auth/user/add/", "username", "boss", "password", "long enough"), 422, "already has this username")
		expect(t, s.Post("/admin/auth/user/add/", "username", "new", "password", "long enough", "is_active", "on"), 302)
		u, err := auth.Authenticate(ctx, s.db, "new", "long enough")
		must(t, err)
		page := fmt.Sprintf("/admin/auth/user/%d/", u.ID)
		if r := s.Get(page); strings.Contains(r.Body, "pbkdf2") {
			t.Error("password hash is shown")
		}
		expect(t, s.Post(page, "username", "new", "is_active", "on", "email", "a@b.co"), 302)
		_, err = auth.Authenticate(ctx, s.db, "new", "long enough")
		must(t, err)

		// Changing your own password keeps you logged in.
		me, err := orm.Objects[auth.User](s.db).Get(ctx, orm.Q{"username": "boss"})
		must(t, err)
		expect(t, s.Post(fmt.Sprintf("/admin/auth/user/%d/", me.ID), "username", "boss", "is_active", "on", "is_staff", "on", "is_superuser", "on", "password", "brand new one"), 302)
		expect(t, s.Get("/admin/"), 200, "Recent changes")

		// Deleting.
		expect(t, s.Get(edit+"delete/"), 200, "2 choices will also be deleted")
		expect(t, s.Post(edit+"delete/"), 302)
		if n, _ := orm.Objects[polls.Choice](s.db).Count(ctx); n != 0 {
			t.Errorf("%d choices left", n)
		}
		expect(t, s.Get("/admin/"), 200, "Deleted", "Edited")
		// An admin deleting their own account must not break the log.
		expect(t, s.Post(fmt.Sprintf("/admin/auth/user/%d/delete/", me.ID)), 302)
		if n, _ := orm.Objects[admin.LogEntry](s.db).Filter(orm.Q{"action": "delete"}).Count(ctx); n != 2 {
			t.Errorf("%d deletions logged", n)
		}
	})
}

func TestAdminPermissions(t *testing.T) {
	each(t, func(t *testing.T, s *site) {
		login(t, s.Client, "helper")
		edit := fmt.Sprintf("/admin/polls/question/%d/", s.question.ID)
		r := s.Get(edit)
		expect(t, r, 200, "Tabs &lt;or&gt;")
		if strings.Contains(r.Body, "<textarea") || strings.Contains(r.Body, ">Save<") {
			t.Error("view-only staff got a form")
		}
		expect(t, s.Get("/admin/polls/question/add/"), 403)
		expect(t, s.Get(edit+"delete/"), 403)
		expect(t, s.Post(edit, "text", "hacked"), 403)
		expect(t, s.Post(edit+"delete/"), 403)
		me, err := orm.Objects[auth.User](s.db).Get(ctx, orm.Q{"username": "helper"})
		must(t, err)
		expect(t, s.Post(fmt.Sprintf("/admin/auth/user/%d/", me.ID), "username", "helper", "is_superuser", "on"), 403)
	})
}

func TestTimeZone(t *testing.T) {
	each(t, func(t *testing.T, s *site) {
		s.project.Settings.TimeZone = time.FixedZone("X", 2*3600)
		s.Client = djinntest.New(t, s.project)
		login(t, s.Client, "boss")
		expect(t, s.Post("/admin/polls/question/add/", "text", "When?", "status", "open", "pub_date", "2026-06-01T01:30"), 302)
		q, err := orm.Objects[polls.Question](s.db).Get(ctx, orm.Q{"text": "When?"})
		must(t, err)
		if got := q.PubDate.UTC().Format("2006-01-02 15:04"); got != "2026-05-31 23:30" {
			t.Errorf("stored %s", got)
		}
		expect(t, s.Get("/admin/polls/question/"), 200, "June 1, 2026, 1:30 a.m.")
	})
}

func TestProduction(t *testing.T) {
	auth.Iterations = 1000
	p := project(testdb.SQLite(t))
	p.Settings.Debug = false
	if _, err := p.Handler(); err == nil || !strings.Contains(err.Error(), "AllowedHosts") {
		t.Errorf("missing AllowedHosts: %v", err)
	}
	p.Settings.AllowedHosts = []string{".example.com"}
	p.Settings.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	c := djinntest.New(t, p) // without migrating, so queries fail
	expect(t, c.Get("/polls/"), 400)
	c.Host = "www.example.com:443"
	r := c.Get("/polls/")
	expect(t, r, 500, "Something went wrong")
	if strings.Contains(r.Body, "polls_question") {
		t.Error("error details leaked")
	}
	if r := c.Get("/missing/"); r.Status != 404 || strings.Contains(r.Body, "admin") {
		t.Error("404 page lists routes")
	}
	if r.Header.Get("X-Frame-Options") != "DENY" || r.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Error("security headers missing")
	}
}
