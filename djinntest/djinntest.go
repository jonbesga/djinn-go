// Package djinntest has a test client that behaves like a browser: it keeps
// cookies and sends CSRF tokens.
package djinntest

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"djinn"
)

// Client sends requests straight to a handler. It does not follow redirects.
type Client struct {
	t       testing.TB
	handler http.Handler
	cookies map[string]string
	// Host is the name requests are addressed to.
	Host string
	// SkipCSRF stops POST from adding a token.
	SkipCSRF bool
}

// New returns a client for a project whose migrations have been applied.
func New(t testing.TB, p *djinn.Project) *Client {
	t.Helper()
	h, err := p.Handler()
	if err != nil {
		t.Fatal(err)
	}
	return &Client{t: t, handler: h, cookies: map[string]string{}, Host: "localhost"}
}

// Migrate applies all of the project's migrations.
func Migrate(t testing.TB, p *djinn.Project) {
	t.Helper()
	if err := p.Execute(context.Background(), io.Discard, "migrate"); err != nil {
		t.Fatal(err)
	}
}

// Fork returns another browser visiting the same project.
func (c *Client) Fork() *Client {
	return &Client{t: c.t, handler: c.handler, cookies: map[string]string{}, Host: c.Host}
}

// Cookie and SetCookie access the client's cookies.
func (c *Client) Cookie(name string) string    { return c.cookies[name] }
func (c *Client) SetCookie(name, value string) { c.cookies[name] = value }

// Response is a recorded response.
type Response struct {
	Status   int
	Header   http.Header
	Body     string
	Location string
}

// Do sends a request and records any cookies set by the response.
func (c *Client) Do(req *http.Request) *Response {
	req.Host = c.Host
	for k, v := range c.cookies {
		req.AddCookie(&http.Cookie{Name: k, Value: v})
	}
	rec := httptest.NewRecorder()
	c.handler.ServeHTTP(rec, req)
	res := rec.Result()
	for _, ck := range res.Cookies() {
		if ck.MaxAge < 0 {
			delete(c.cookies, ck.Name)
		} else {
			c.cookies[ck.Name] = ck.Value
		}
	}
	return &Response{res.StatusCode, res.Header, rec.Body.String(), res.Header.Get("Location")}
}

func (c *Client) Get(path string) *Response {
	return c.Do(httptest.NewRequest("GET", path, nil))
}

// Post submits a form given as alternating names and values.
func (c *Client) Post(path string, fields ...string) *Response {
	c.t.Helper()
	data := url.Values{}
	for i := 0; i+1 < len(fields); i += 2 {
		data.Add(fields[i], fields[i+1])
	}
	if !c.SkipCSRF {
		// An unmasked secret never leaves the server, so take a real token
		// from a page that has a form.
		if token := c.token(path); token != "" {
			data.Set("csrfmiddlewaretoken", token)
		}
	}
	req := httptest.NewRequest("POST", path, strings.NewReader(data.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return c.Do(req)
}

func (c *Client) token(path string) string {
	const marker = `name="csrfmiddlewaretoken" value="`
	for _, p := range []string{path, "/accounts/login/"} {
		if _, rest, ok := strings.Cut(c.Get(p).Body, marker); ok {
			token, _, _ := strings.Cut(rest, `"`)
			return token
		}
	}
	return ""
}
