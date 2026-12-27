package web

import (
	"errors"
	"fmt"
	"html"
	"io/fs"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"djinn/templates"
)

// Handler serves a project over HTTP.
type Handler struct {
	env    *Env
	view   View
	static []fs.FS
}

// NewHandler builds the middleware chain around the router. Static files are
// looked up in the file systems in order.
func NewHandler(env *Env, middleware []Middleware, static ...fs.FS) *Handler {
	h := &Handler{env: env, static: static}
	h.view = h.guard(h.dispatch)
	for i := len(middleware) - 1; i >= 0; i-- {
		h.view = h.guard(middleware[i](h.view))
	}
	registerTags(env)
	return h
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	start := time.Now()
	req.Body = http.MaxBytesReader(w, req.Body, h.env.Settings.MaxBodySize)
	r := NewRequest(h.env, req)
	r.Match = h.env.Router.Resolve(req.URL.Path)
	res, _ := h.view(r) // guard has turned every error into a response
	if err := res.write(w, req); err != nil {
		h.log().Debug("client went away", "error", err)
	}
	level := slog.LevelInfo
	if res.Status >= 500 {
		level = slog.LevelError
	}
	h.log().Log(req.Context(), level, req.Method+" "+req.URL.Path, "status", res.Status,
		"bytes", len(res.Body), "took", time.Since(start).Round(time.Microsecond))
}

func (h *Handler) log() *slog.Logger { return h.env.Settings.Logger }

func (h *Handler) dispatch(r *Request) (*Response, error) {
	if r.Match != nil {
		return r.Match.entry.view(r)
	}
	if name, ok := strings.CutPrefix(r.URL.Path, h.env.Settings.StaticURL); ok {
		for _, fsys := range h.static {
			if info, err := fs.Stat(fsys, name); err == nil && !info.IsDir() {
				return FromHandler(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					http.ServeFileFS(w, req, fsys, name)
				}))(r)
			}
		}
	}
	return nil, NotFound("There is no page at this address.")
}

// guard converts errors and panics to responses, so that each middleware
// always sees a response from the layer below.
func (h *Handler) guard(view View) View {
	return func(r *Request) (res *Response, _ error) {
		defer func() {
			if p := recover(); p != nil {
				if p == http.ErrAbortHandler {
					panic(p)
				}
				err, ok := p.(error)
				if !ok {
					err = fmt.Errorf("%v", p)
				}
				res = h.failure(r, fmt.Errorf("panic: %w", err), debug.Stack())
			}
		}()
		res, err := view(r)
		if err == nil && res == nil {
			err = errors.New("the view returned neither a response nor an error")
		}
		if err != nil {
			return h.failure(r, err, nil), nil
		}
		if res.Header == nil {
			res.Header = http.Header{}
		}
		return res, nil
	}
}

func (h *Handler) failure(r *Request, err error, stack []byte) *Response {
	status, message := http.StatusInternalServerError, "Something went wrong. The error has been logged."
	var he *HTTPError
	if errors.As(err, &he) {
		status, message = he.Status, he.Message
	} else {
		h.log().Error("view failed", "method", r.Method, "path", r.URL.Path, "error", err, "stack", string(stack))
	}
	if !h.env.Settings.Debug {
		// A project can supply 404.html, 500.html and so on. They get no
		// context processors, which may be what failed.
		body, terr := h.env.Templates.Render(fmt.Sprintf("%d.html", status), templates.Vars{"message": message})
		if terr == nil {
			return HTML(body).WithStatus(status)
		}
		if !errors.Is(terr, templates.ErrNotFound) {
			h.log().Error("error template failed", "error", terr)
		}
		return HTML(errorPage(status, message, "")).WithStatus(status)
	}
	detail := ""
	switch {
	case status == http.StatusNotFound && r.Match == nil:
		var b strings.Builder
		for _, p := range h.env.Router.Patterns() {
			fmt.Fprintf(&b, "/%s", p[0])
			if p[1] != "" {
				fmt.Fprintf(&b, "    [%s]", p[1])
			}
			b.WriteByte('\n')
		}
		message = "No route matches " + r.URL.Path + ". These were tried, in order:"
		detail = b.String()
	case he == nil:
		message = err.Error()
		detail = string(stack)
	}
	return HTML(errorPage(status, message, detail)).WithStatus(status)
}

func errorPage(status int, message, detail string) string {
	title := fmt.Sprintf("%d %s", status, http.StatusText(status))
	if detail != "" {
		detail = "<pre>" + html.EscapeString(detail) + "</pre>"
	}
	return `<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width">
<title>` + title + `</title><style>:root{color-scheme:light dark}body{font:16px/1.5 system-ui,sans-serif;max-width:60rem;margin:12vh auto;padding:0 1.5rem}
h1{font-size:1.4rem}p{white-space:pre-wrap;overflow-wrap:anywhere}pre{overflow:auto;padding:1rem;border:1px solid #8886;border-radius:6px;font-size:13px}</style>
<h1>` + title + `</h1><p>` + html.EscapeString(message) + `</p>` + detail + `</html>`
}

func registerTags(env *Env) {
	env.Templates.Tag("url", func(_ *templates.Context, args []any, kwargs map[string]any) (any, error) {
		if len(args) == 0 {
			return nil, errors.New("needs a route name")
		}
		if len(kwargs) > 0 {
			args = []any{args[0], Params(kwargs)}
		}
		return env.Router.Reverse(fmt.Sprint(args[0]), args[1:]...)
	})
	env.Templates.Tag("static", func(_ *templates.Context, args []any, _ map[string]any) (any, error) {
		if len(args) != 1 {
			return nil, errors.New("needs a file path")
		}
		return env.Settings.StaticURL + fmt.Sprint(args[0]), nil
	})
	env.Templates.Tag("csrf_token", func(c *templates.Context, _ []any, _ map[string]any) (any, error) {
		token, ok := c.Get(csrfVar).(func() string)
		if !ok {
			return nil, errors.New("only works in templates rendered with web.Render")
		}
		return templates.Safe(`<input type="hidden" name="` + csrfField + `" value="` + token() + `">`), nil
	})
}
