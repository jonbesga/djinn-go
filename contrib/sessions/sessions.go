// Package sessions stores per-visitor data in the database, identified by a
// cookie.
package sessions

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"djinn"
	"djinn/orm"
	"djinn/web"
)

// App adds sessions to a project. List it before apps that use sessions.
var App = djinn.App{
	Label:      "sessions",
	Models:     []any{Session{}},
	Middleware: []djinn.Middleware{Middleware},
	Commands: []djinn.Command{{
		Name: "clearsessions", Help: "Delete expired sessions",
		Run: func(ctx context.Context, c *djinn.Call) error {
			n, err := orm.Objects[Session](c.Env.DB).Filter(orm.Q{"expires__lt": time.Now()}).Delete(ctx)
			fmt.Fprintf(c.Out, "Deleted %d expired session(s).\n", n)
			return err
		},
	}},
}

const cookieName = "sessionid"

// Lifetime is how long a session lasts after it last changed.
var Lifetime = 14 * 24 * time.Hour

// Session is a stored session. Only a hash of the cookie is kept, so reading
// the table does not let anyone impersonate visitors.
type Session struct {
	orm.Model
	KeyHash string `orm:"max_length=64;unique"`
	Data    string
	Expires time.Time `orm:"index"`
}

// Store is one visitor's session. Values are stored as JSON.
type Store struct {
	r       *djinn.Request
	key     string // the cookie's value; empty until the session is saved
	oldKey  string // a key to delete when saving
	data    map[string]json.RawMessage
	loaded  bool
	changed bool
	err     error
}

type storeKey struct{}

// Get returns the request's session. It is read from the database on first use.
func Get(r *djinn.Request) *Store {
	s, ok := r.Value(storeKey{}).(*Store)
	if !ok {
		panic("sessions: add sessions.App to the project's Apps")
	}
	return s
}

func hash(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

func (s *Store) load() {
	if s.loaded {
		return
	}
	s.loaded, s.data = true, map[string]json.RawMessage{}
	if s.key == "" {
		return
	}
	row, err := orm.Objects[Session](s.r.DB).Get(s.r.Ctx(), orm.Q{"key_hash": hash(s.key), "expires__gt": time.Now()})
	if errors.Is(err, orm.ErrDoesNotExist) {
		s.key = "" // never adopt a key the server did not issue
		return
	}
	if err == nil {
		err = json.Unmarshal([]byte(row.Data), &s.data)
	}
	s.err = err
}

// Get decodes the value stored under key into dst, reporting whether there
// was one.
func (s *Store) Get(key string, dst any) bool {
	s.load()
	raw, ok := s.data[key]
	return ok && json.Unmarshal(raw, dst) == nil
}

// Set stores a value, which must be encodable as JSON.
func (s *Store) Set(key string, value any) error {
	s.load()
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	s.data[key], s.changed = b, true
	return nil
}

// Delete removes a value.
func (s *Store) Delete(key string) {
	s.load()
	if _, ok := s.data[key]; ok {
		delete(s.data, key)
		s.changed = true
	}
}

// CycleKey moves the data to a new session key. Call it when a visitor gains
// privileges, so a key planted beforehand is useless.
func (s *Store) CycleKey() {
	s.load()
	if s.oldKey == "" {
		s.oldKey = s.key
	}
	s.key, s.changed = "", true
}

// Flush discards all data and the session key.
func (s *Store) Flush() {
	s.CycleKey()
	s.data = map[string]json.RawMessage{}
}

func (s *Store) save(res *djinn.Response) error {
	if !s.changed {
		return s.err
	}
	ctx, sessions := context.WithoutCancel(s.r.Ctx()), orm.Objects[Session](s.r.DB)
	cookie := &http.Cookie{Name: cookieName, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.r.IsSecure()}
	if s.oldKey != "" {
		if _, err := sessions.Filter(orm.Q{"key_hash": hash(s.oldKey)}).Delete(ctx); err != nil {
			return err
		}
	}
	if len(s.data) == 0 {
		if s.key != "" {
			if _, err := sessions.Filter(orm.Q{"key_hash": hash(s.key)}).Delete(ctx); err != nil {
				return err
			}
		}
		if s.key != "" || s.oldKey != "" {
			cookie.MaxAge = -1
			res.SetCookie(cookie)
		}
		return nil
	}
	data, err := json.Marshal(s.data)
	if err != nil {
		return err
	}
	expires := time.Now().Add(Lifetime)
	if s.key != "" {
		n, err := sessions.Filter(orm.Q{"key_hash": hash(s.key)}).Update(ctx, orm.Values{"data": string(data), "expires": expires})
		if err != nil {
			return err
		}
		if n == 0 {
			return nil // logged out by another request; do not bring it back
		}
	} else {
		s.key = rand.Text() + rand.Text()[:6]
		if err := sessions.Create(ctx, &Session{KeyHash: hash(s.key), Data: string(data), Expires: expires}); err != nil {
			return err
		}
	}
	cookie.Value, cookie.MaxAge = s.key, int(Lifetime.Seconds())
	res.SetCookie(cookie)
	return nil
}

// Token derives a secret bound to the project's SecretKey, for other packages.
func Token(r *djinn.Request, purpose, value string) string {
	mac := hmac.New(sha256.New, []byte(r.Env.Settings.SecretKey))
	mac.Write([]byte(purpose + "\x00" + value))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// Middleware loads and saves sessions.
func Middleware(next web.View) web.View {
	return func(r *djinn.Request) (*djinn.Response, error) {
		s := &Store{r: r}
		if c, err := r.Cookie(cookieName); err == nil {
			s.key = c.Value
		}
		r.SetValue(storeKey{}, s)
		res, err := next(r)
		if err != nil {
			return nil, err
		}
		if s.loaded {
			res.Header.Add("Vary", "Cookie")
			if err := s.save(res); err != nil {
				return nil, fmt.Errorf("sessions: %w", err)
			}
		}
		return res, nil
	}
}
