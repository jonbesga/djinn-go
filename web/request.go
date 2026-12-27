// Package web is the HTTP layer: requests, responses, URL routing and
// middleware.
package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"djinn/orm"
	"djinn/templates"
)

// Settings configures a project. SecretKey and DB are required.
type Settings struct {
	SecretKey string // signs sessions; keep it out of version control
	Debug     bool   // detailed error pages; never enable in production
	DB        *orm.DB

	// AllowedHosts lists the host names to serve: "example.com",
	// ".example.com" for subdomains too, or "*". With Debug on and the list
	// empty, only local names are served.
	AllowedHosts []string
	// TrustedOrigins are other origins allowed to submit forms, such as
	// "https://admin.example.com".
	TrustedOrigins []string

	StaticURL   string         // defaults to "/static/"
	LoginURL    string         // defaults to "/accounts/login/"
	TimeZone    *time.Location // for display; storage is always UTC
	MaxBodySize int64          // defaults to 10 MiB

	SSLRedirect bool
	HSTSSeconds int
	// SecureProxyHeader names a header that is "https" when the original
	// request was, e.g. "X-Forwarded-Proto". Only set it if your proxy always
	// overwrites that header.
	SecureProxyHeader string

	Logger *slog.Logger
}

// Env is what views need from the project they run in.
type Env struct {
	Settings   *Settings
	DB         *orm.DB
	Templates  *templates.Engine
	Router     *Router
	Processors []func(*Request) templates.Vars
}

// Request is an HTTP request plus the project it arrived at.
type Request struct {
	*http.Request
	Env   *Env
	DB    *orm.DB
	Match *Match // nil when no route matched

	values    map[any]any
	csrf      string
	setCSRF   bool
	formErr   error
	formReady bool
}

// NewRequest wraps r for the given project.
func NewRequest(env *Env, r *http.Request) *Request {
	return &Request{Request: r, Env: env, DB: env.DB, values: map[any]any{}}
}

// Ctx returns the request's context, cancelled when the client goes away.
func (r *Request) Ctx() context.Context { return r.Context() }

// Value and SetValue carry data between middleware and views.
func (r *Request) Value(key any) any       { return r.values[key] }
func (r *Request) SetValue(key, value any) { r.values[key] = value }

// Param returns a URL parameter as text, or "" if there is none.
func (r *Request) Param(name string) string {
	if r.Match == nil {
		return ""
	}
	return r.Match.Params[name]
}

// ParamInt returns an <int:name> URL parameter.
func (r *Request) ParamInt(name string) int64 {
	n, _ := strconv.ParseInt(r.Param(name), 10, 64) // checked when matching
	return n
}

// GET returns the first query-string value.
func (r *Request) GET(name string) string { return r.URL.Query().Get(name) }

// ParseBody parses a form body once. An oversized or malformed body is an
// HTTPError.
func (r *Request) ParseBody() error {
	if r.formReady {
		return r.formErr
	}
	r.formReady = true
	// ParseMultipartForm discards the errors of urlencoded bodies, so parse
	// those separately first.
	err := r.ParseForm()
	if err == nil {
		if err = r.ParseMultipartForm(4 << 20); errors.Is(err, http.ErrNotMultipart) {
			err = nil
		}
	}
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		err = &HTTPError{http.StatusRequestEntityTooLarge, "The request body is too large."}
	} else if err != nil {
		err = BadRequest("The form data could not be read.")
	}
	r.formErr = err
	return err
}

// POST returns the submitted form data, or nothing if it was unreadable.
func (r *Request) POST() url.Values {
	if r.ParseBody() != nil || r.PostForm == nil {
		return url.Values{}
	}
	return r.PostForm
}

// ReadBody reads the whole request body, for JSON APIs.
func (r *Request) ReadBody() ([]byte, error) {
	b, err := io.ReadAll(r.Request.Body)
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		return nil, &HTTPError{http.StatusRequestEntityTooLarge, "The request body is too large."}
	}
	return b, err
}

// IsSecure reports whether the client connected over HTTPS.
func (r *Request) IsSecure() bool {
	if h := r.Env.Settings.SecureProxyHeader; h != "" {
		return strings.EqualFold(r.Header.Get(h), "https")
	}
	return r.TLS != nil
}

// AbsoluteURL turns a path into a full URL on the requested host.
func (r *Request) AbsoluteURL(path string) string {
	scheme := "http://"
	if r.IsSecure() {
		scheme = "https://"
	}
	return scheme + r.Host + path
}

// Reverse returns the URL of a named route.
func (r *Request) Reverse(name string, args ...any) (string, error) {
	return r.Env.Router.Reverse(name, args...)
}

// SafeRedirect returns target if it is a path on this site, else fallback.
// Use it on any redirect target that came from the client.
func (r *Request) SafeRedirect(target, fallback string) string {
	// Browsers treat a backslash as a slash and ignore control characters.
	if !strings.HasPrefix(target, "/") || strings.HasPrefix(target, "//") ||
		strings.ContainsFunc(target, func(c rune) bool { return c == '\\' || c < ' ' }) {
		return fallback
	}
	if u, err := url.Parse(target); err != nil || u.Host != "" || u.Scheme != "" {
		return fallback
	}
	return target
}

func hostAllowed(s *Settings, hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	allowed := s.AllowedHosts
	if s.Debug && len(allowed) == 0 {
		allowed = []string{".localhost", "127.0.0.1", "::1"}
	}
	for _, a := range allowed {
		a = strings.ToLower(a)
		if a == "*" || a == host || (a[:min(1, len(a))] == "." && (host == a[1:] || strings.HasSuffix(host, a))) {
			return true
		}
	}
	return false
}

// HTTPError is an error with a response status. Its message is shown to users.
type HTTPError struct {
	Status  int
	Message string
}

func (e *HTTPError) Error() string { return fmt.Sprintf("%d %s", e.Status, e.Message) }

// NotFound makes a view answer 404 when returned as its error.
func NotFound(message string) error   { return &HTTPError{http.StatusNotFound, message} }
func Forbidden(message string) error  { return &HTTPError{http.StatusForbidden, message} }
func BadRequest(message string) error { return &HTTPError{http.StatusBadRequest, message} }

// Get404 turns a query's ErrDoesNotExist into a 404:
//
//	post, err := web.Get404(posts.Get(ctx, orm.Q{"slug": slug}))
func Get404[T any](obj T, err error) (T, error) {
	if errors.Is(err, orm.ErrDoesNotExist) {
		err = NotFound("No matching object was found.")
	}
	return obj, err
}
