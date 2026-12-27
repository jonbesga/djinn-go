package web

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"djinn/templates"
)

func ok(r *Request) (*Response, error) {
	return Text(r.Match.Name + ":" + r.Param("id") + r.Param("rest")), nil
}

func TestRouting(t *testing.T) {
	r, err := NewRouter(
		Path("", ok, "home"),
		Path("a.b/", ok, "dot"),
		Include("blog/", "blog", Path("<int:id>/", ok, "post"), Path("new/", ok, "new"), Path("<id>/", ok, "any"),
			Include("x/", "deep", Path("<uuid:id>/", ok, "u"))),
		Path("files/<path:rest>", ok, "file"),
	)
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		"/": "home", "/a.b/": "dot", "/axb/": "", "/blog/12/": "blog:post", "/blog/new/": "blog:new",
		"/blog/99999999999999999999/": "blog:any", "/blog/a/b/": "", "/files/a/b.txt": "file",
		"/blog/x/11111111-2222-3333-4444-555555555555/": "blog:deep:u", "/blog/12/\n": "",
	} {
		got := ""
		if m := r.Resolve(path); m != nil {
			got = m.Name
		}
		if got != want {
			t.Errorf("%q -> %q, want %q", path, got, want)
		}
	}
	for want, args := range map[string][]any{
		"/blog/7/":        {"blog:post", 7},
		"/blog/8/":        {"blog:post", Params{"id": "8"}},
		"/blog/a%20b%3F/": {"blog:any", "a b?"},
		"/files/a%20b/c":  {"file", "a b/c"},
	} {
		if got, err := r.Reverse(args[0].(string), args[1:]...); got != want {
			t.Errorf("Reverse(%v) = %q, %v", args, got, err)
		}
	}
	for _, args := range [][]any{{"nope"}, {"blog:post"}, {"blog:post", "x"}, {"blog:any", "a/b"}, {"blog:post", Params{"pk": 1}}} {
		if got, err := r.Reverse(args[0].(string), args[1:]...); err == nil {
			t.Errorf("Reverse(%v) = %q, want an error", args, got)
		}
	}
	for _, bad := range []string{"/slash", "<nope:id>/", "<int:id>/<id>/", "<int:/"} {
		if _, err := NewRouter(Path(bad, ok, "")); err == nil {
			t.Errorf("route %q was accepted", bad)
		}
	}
}

func serve(t *testing.T, s Settings, req *http.Request, routes ...Route) *httptest.ResponseRecorder {
	t.Helper()
	s.StaticURL, s.Logger = "/static/", slog.New(slog.NewTextHandler(io.Discard, nil))
	if s.MaxBodySize == 0 {
		s.MaxBodySize = 100
	}
	if s.AllowedHosts == nil {
		s.AllowedHosts = []string{"example.com"}
	}
	router, err := NewRouter(routes...)
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandler(&Env{Settings: &s, Templates: templates.New(), Router: router}, []Middleware{Security, Common, CSRF})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestErrorsBecomeResponses(t *testing.T) {
	for want, view := range map[int]View{
		500: func(*Request) (*Response, error) { panic("secret") },
		404: func(*Request) (*Response, error) { return nil, NotFound("gone") },
		403: func(*Request) (*Response, error) { return nil, Forbidden("no") },
	} {
		rec := serve(t, Settings{}, httptest.NewRequest("GET", "/x/", nil), Path("x/", view, ""))
		if rec.Code != want || strings.Contains(rec.Body.String(), "secret") || rec.Header().Get("X-Frame-Options") == "" {
			t.Errorf("want %d, got %d %s", want, rec.Code, rec.Body)
		}
	}
	rec := serve(t, Settings{Debug: true}, httptest.NewRequest("GET", "/x/", nil),
		Path("x/", func(*Request) (*Response, error) { return nil, errors.New("<visible>") }, ""))
	if !strings.Contains(rec.Body.String(), "&lt;visible&gt;") {
		t.Errorf("debug page: %s", rec.Body)
	}
	if rec := serve(t, Settings{}, httptest.NewRequest("GET", "/x/", nil), Path("x/", func(*Request) (*Response, error) { return nil, nil }, "")); rec.Code != 500 {
		t.Error("nil response", rec.Code)
	}
}

func TestBodies(t *testing.T) {
	echo := Path("x/", func(r *Request) (*Response, error) {
		if err := r.ParseBody(); err != nil {
			return nil, err
		}
		return Text(r.POST().Get("a")), nil
	}, "").CSRFExempt()
	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/x/", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return serve(t, Settings{}, req, echo)
	}
	if rec := post("a=1"); rec.Body.String() != "1" {
		t.Error(rec.Code, rec.Body)
	}
	if rec := post("a=" + strings.Repeat("x", 200)); rec.Code != 413 {
		t.Error("oversized body:", rec.Code)
	}
	if rec := post("a=%zz"); rec.Code != 400 {
		t.Error("malformed body:", rec.Code)
	}
}

func TestSecurity(t *testing.T) {
	get := func(s Settings, target string, header ...string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", target, nil)
		if len(header) > 0 {
			req.Header.Set(header[0], header[1])
		}
		return serve(t, s, req, Path("x/", ok, ""), Path("<path:p>/", ok, ""))
	}
	ssl := Settings{SSLRedirect: true, HSTSSeconds: 60, SecureProxyHeader: "X-Forwarded-Proto"}
	if rec := get(ssl, "/x/?q=1"); rec.Code != 301 || rec.Header().Get("Location") != "https://example.com/x/?q=1" {
		t.Error(rec.Code, rec.Header())
	}
	if rec := get(ssl, "/x/", "X-Forwarded-Proto", "https"); rec.Code != 200 || rec.Header().Get("Strict-Transport-Security") != "max-age=60" {
		t.Error(rec.Code, rec.Header())
	}
	if rec := get(Settings{}, "//evil.com/a"); rec.Header().Get("Location") != "" && !strings.HasPrefix(rec.Header().Get("Location"), "/evil.com") {
		t.Error("open redirect:", rec.Header().Get("Location"))
	}
	for host, want := range map[string]bool{"example.com": true, "EXAMPLE.com:80": true, "a.example.com": false, "example.com.evil.net": false, "": false} {
		if got := hostAllowed(&Settings{AllowedHosts: []string{"example.com"}}, host); got != want {
			t.Errorf("host %q: %v", host, got)
		}
	}
	if !hostAllowed(&Settings{Debug: true}, "[::1]:8000") || hostAllowed(&Settings{Debug: true}, "evil.com") {
		t.Error("debug hosts")
	}
}

func TestMethods(t *testing.T) {
	view := Methods(ok, "GET")
	if rec := serve(t, Settings{}, httptest.NewRequest("HEAD", "/x/", nil), Path("x/", view, "n")); rec.Code != 200 || rec.Body.Len() != 0 {
		t.Error("HEAD", rec.Code, rec.Body)
	}
	if rec := serve(t, Settings{}, httptest.NewRequest("POST", "/x/", nil), Path("x/", view, "n").CSRFExempt()); rec.Code != 405 || rec.Header().Get("Allow") != "GET, HEAD" {
		t.Error("POST", rec.Code, rec.Header())
	}
}
