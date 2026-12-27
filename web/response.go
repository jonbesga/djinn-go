package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"

	"djinn/templates"
)

// Response is what a view returns. Middleware may change it before it is sent.
type Response struct {
	Status int
	Header http.Header
	Body   []byte

	// Handler, if set, writes the response itself, for streaming and files.
	// Status and Body are then ignored.
	Handler http.Handler
}

// NewResponse returns a response with the given content type.
func NewResponse(status int, contentType string, body []byte) *Response {
	return &Response{Status: status, Header: http.Header{"Content-Type": {contentType}}, Body: body}
}

func HTML(body string) *Response {
	return NewResponse(http.StatusOK, "text/html; charset=utf-8", []byte(body))
}

func Text(body string) *Response {
	return NewResponse(http.StatusOK, "text/plain; charset=utf-8", []byte(body))
}

// JSON encodes v as the response body.
func JSON(v any) (*Response, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return NewResponse(http.StatusOK, "application/json", b), nil
}

// WithStatus sets the status and returns the response.
func (r *Response) WithStatus(status int) *Response { r.Status = status; return r }

func (r *Response) SetCookie(c *http.Cookie) {
	if s := c.String(); s != "" {
		r.Header.Add("Set-Cookie", s)
	}
}

// FromHandler adapts a standard handler to a view.
func FromHandler(h http.Handler) View {
	return func(*Request) (*Response, error) {
		return &Response{Status: http.StatusOK, Header: http.Header{}, Handler: h}, nil
	}
}

// Render renders a template with vars plus every context processor's values.
func Render(r *Request, name string, vars templates.Vars) (*Response, error) {
	all := templates.Vars{
		"request": r,
		"debug":   r.Env.Settings.Debug,
		csrfVar:   r.CSRFToken,
	}
	for _, p := range r.Env.Processors {
		for k, v := range p(r) {
			all[k] = v
		}
	}
	for k, v := range vars {
		all[k] = v
	}
	body, err := r.Env.Templates.Render(name, all)
	if err != nil {
		return nil, err
	}
	return HTML(body), nil
}

// RedirectTo sends the browser to a URL. Pass client-supplied URLs through
// Request.SafeRedirect first.
func RedirectTo(url string) *Response {
	res := NewResponse(http.StatusFound, "text/html; charset=utf-8", nil)
	res.Header.Set("Location", url)
	return res
}

// Redirect sends the browser to a named route.
func Redirect(r *Request, name string, args ...any) (*Response, error) {
	url, err := r.Reverse(name, args...)
	if err != nil {
		return nil, err
	}
	return RedirectTo(url), nil
}

func (res *Response) write(w http.ResponseWriter, r *http.Request) error {
	h := w.Header()
	for k, v := range res.Header {
		h[k] = v
	}
	if res.Handler != nil {
		res.Handler.ServeHTTP(w, r)
		return nil
	}
	if res.Status == 0 {
		res.Status = http.StatusOK
	}
	if res.Status >= 200 && res.Status != http.StatusNoContent && res.Status != http.StatusNotModified {
		h.Set("Content-Length", strconv.Itoa(len(res.Body)))
	}
	w.WriteHeader(res.Status)
	if r.Method == http.MethodHead {
		return nil
	}
	if _, err := w.Write(res.Body); err != nil {
		return fmt.Errorf("writing response: %w", err)
	}
	return nil
}
