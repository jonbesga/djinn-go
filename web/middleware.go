package web

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// Security sets protective headers and optionally forces HTTPS.
func Security(next View) View {
	return func(r *Request) (*Response, error) {
		s := r.Env.Settings
		if s.SSLRedirect && !r.IsSecure() && hostAllowed(s, r.Host) {
			res := RedirectTo("https://" + r.Host + r.URL.RequestURI())
			return res.WithStatus(http.StatusMovedPermanently), nil
		}
		res, err := next(r)
		if err != nil {
			return nil, err
		}
		defaults := map[string]string{
			"X-Content-Type-Options":     "nosniff",
			"X-Frame-Options":            "DENY",
			"Referrer-Policy":            "same-origin",
			"Cross-Origin-Opener-Policy": "same-origin",
		}
		if s.HSTSSeconds > 0 && r.IsSecure() {
			defaults["Strict-Transport-Security"] = "max-age=" + strconv.Itoa(s.HSTSSeconds)
		}
		for k, v := range defaults {
			if res.Header.Get(k) == "" {
				res.Header.Set(k, v)
			}
		}
		return res, nil
	}
}

// Common rejects unknown hosts and adds missing trailing slashes.
func Common(next View) View {
	return func(r *Request) (*Response, error) {
		if !hostAllowed(r.Env.Settings, r.Host) {
			msg := "This host name is not served here."
			if r.Env.Settings.Debug {
				msg += " Add it to Settings.AllowedHosts."
			}
			return nil, BadRequest(msg)
		}
		if r.Match == nil && !strings.HasSuffix(r.URL.Path, "/") && (r.Method == "GET" || r.Method == "HEAD") &&
			r.Env.Router.Resolve(r.URL.Path+"/") != nil {
			// A path starting with two slashes would redirect to another host.
			u := url.URL{Path: "/" + strings.TrimLeft(r.URL.Path, "/") + "/", RawQuery: r.URL.RawQuery}
			return RedirectTo(u.String()).WithStatus(http.StatusMovedPermanently), nil
		}
		return next(r)
	}
}

const (
	csrfCookie = "csrftoken"
	csrfField  = "csrfmiddlewaretoken"
	csrfHeader = "X-CSRFToken"
	csrfVar    = "csrf_token_value"
	csrfLen    = 32
)

func randomBytes(n int) []byte {
	b := make([]byte, n)
	rand.Read(b) // never fails
	return b
}

func decodeSecret(s string) []byte {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || len(b) != csrfLen {
		return nil
	}
	return b
}

// CSRFToken returns a token to include in forms. It is masked differently each
// time so that compression cannot leak it.
func (r *Request) CSRFToken() string {
	secret := decodeSecret(r.csrf)
	if secret == nil {
		secret = randomBytes(csrfLen)
		r.csrf = base64.RawURLEncoding.EncodeToString(secret)
	}
	r.setCSRF = true
	mask := randomBytes(csrfLen)
	masked := make([]byte, csrfLen)
	subtle.XORBytes(masked, secret, mask)
	return base64.RawURLEncoding.EncodeToString(append(mask, masked...))
}

// RotateCSRF issues a new secret. Call it when the user logs in.
func (r *Request) RotateCSRF() {
	r.csrf = base64.RawURLEncoding.EncodeToString(randomBytes(csrfLen))
	r.setCSRF = true
}

func (r *Request) checkCSRF() string {
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || (u.Host != r.Host && !slices.Contains(r.Env.Settings.TrustedOrigins, origin)) {
			return "The request came from another site."
		}
	}
	secret := decodeSecret(r.csrf)
	if secret == nil {
		return "The CSRF cookie is missing. Make sure cookies are enabled."
	}
	token := r.Header.Get(csrfHeader)
	if token == "" {
		token = r.POST().Get(csrfField)
	}
	b, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(b) != 2*csrfLen {
		return "The CSRF token is missing or malformed."
	}
	got := make([]byte, csrfLen)
	subtle.XORBytes(got, b[:csrfLen], b[csrfLen:])
	if subtle.ConstantTimeCompare(got, secret) != 1 {
		return "The CSRF token is not valid. Reload the page and try again."
	}
	return ""
}

// CSRF rejects state-changing requests that lack a valid token.
func CSRF(next View) View {
	return func(r *Request) (*Response, error) {
		if c, err := r.Cookie(csrfCookie); err == nil {
			r.csrf = c.Value
		}
		safe := slices.Contains([]string{"GET", "HEAD", "OPTIONS", "TRACE"}, r.Method)
		if !safe && r.Match != nil && !r.Match.entry.noCSRF {
			if r.Header.Get(csrfHeader) == "" {
				if err := r.ParseBody(); err != nil {
					return nil, err
				}
			}
			if reason := r.checkCSRF(); reason != "" {
				return nil, Forbidden(reason)
			}
		}
		res, err := next(r)
		if err == nil && r.setCSRF {
			res.SetCookie(&http.Cookie{Name: csrfCookie, Value: r.csrf, Path: "/", MaxAge: 365 * 24 * 3600,
				SameSite: http.SameSiteLaxMode, Secure: r.IsSecure()})
			res.Header.Add("Vary", "Cookie")
		}
		return res, err
	}
}
