// Package auth provides user accounts, login and access control. It needs
// sessions.App.
package auth

import (
	"context"
	"crypto/subtle"
	"embed"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"djinn"
	"djinn/contrib/sessions"
	"djinn/forms"
	"djinn/orm"
	"djinn/web"
)

//go:embed templates
var files embed.FS

// App adds accounts to a project. Templates get a "user" variable, which is
// empty for anonymous visitors.
var App = djinn.App{
	Label:     "auth",
	Models:    []any{User{}},
	Templates: djinn.Sub(files, "templates"),
	Processors: []func(*djinn.Request) djinn.Vars{func(r *djinn.Request) djinn.Vars {
		return djinn.Vars{"user": func() *User { return CurrentUser(r) }}
	}},
	Commands: commands,
}

// Routes has the "login" and "logout" views. Mount it where Settings.LoginURL
// points: djinn.Include("accounts/", "", auth.Routes...).
var Routes = []djinn.Route{
	djinn.Path("login/", djinn.Methods(Login("auth/login.html", "/"), "GET", "POST"), "login"),
	djinn.Path("logout/", djinn.Methods(LogoutView("/"), "POST"), "logout"),
}

// User is an account.
type User struct {
	orm.Model
	Username    string     `orm:"max_length=150;unique;help=Letters, digits and @ . + - _ only"`
	Email       string     `orm:"max_length=254;blank;email"`
	FirstName   string     `orm:"max_length=150;blank"`
	LastName    string     `orm:"max_length=150;blank"`
	Password    string     `orm:"max_length=255;readonly" json:"-"`
	IsActive    bool       `orm:"default=true;help=Turn off instead of deleting the account"`
	IsStaff     bool       `orm:"help=Can log in to the admin"`
	IsSuperuser bool       `orm:"help=Can do everything"`
	LastLogin   *time.Time `orm:"readonly"`
	DateJoined  time.Time  `orm:"auto_now_add"`
}

func (User) Meta() orm.Options { return orm.Options{Ordering: []string{"username"}} }

func (u User) String() string { return u.Username }

// FullName falls back to the username.
func (u *User) FullName() string {
	if name := strings.TrimSpace(u.FirstName + " " + u.LastName); name != "" {
		return name
	}
	return u.Username
}

var usernamePattern = regexp.MustCompile(`^[a-zA-Z0-9@.+_-]+$`)

// Clean validates the user in model forms.
func (u *User) Clean() error {
	if !usernamePattern.MatchString(u.Username) {
		return errors.New("A username can contain only letters, digits and @ . + - _")
	}
	return nil
}

// SetPassword stores a hash of the password without saving the user.
func (u *User) SetPassword(password string) { u.Password = HashPassword(password) }

// CheckPassword reports whether the password is correct.
func (u *User) CheckPassword(password string) bool {
	ok, _ := CheckHash(password, u.Password)
	return ok
}

// CreateUser validates and saves a new active user.
func CreateUser(ctx context.Context, db *orm.DB, username, email, password string, change ...func(*User)) (*User, error) {
	u := &User{Username: username, Email: email, IsActive: true}
	if err := u.Clean(); err != nil {
		return nil, err
	}
	if err := ValidatePassword(password, username); err != nil {
		return nil, err
	}
	u.SetPassword(password)
	for _, fn := range change {
		fn(u)
	}
	return u, db.Save(ctx, u)
}

// ErrInvalidLogin is deliberately vague about what was wrong.
var ErrInvalidLogin = errors.New("The username or password is not correct.")

var dummyHash = sync.OnceValue(func() string { return HashPassword("") })

// Authenticate returns the active user with these credentials.
func Authenticate(ctx context.Context, db *orm.DB, username, password string) (*User, error) {
	if len(password) > 4096 {
		return nil, ErrInvalidLogin
	}
	u, err := orm.Objects[User](db).Get(ctx, orm.Q{"username": username})
	if errors.Is(err, orm.ErrDoesNotExist) {
		CheckHash(password, dummyHash()) // take as long as for a real user
		return nil, ErrInvalidLogin
	}
	if err != nil {
		return nil, err
	}
	ok, upgrade := CheckHash(password, u.Password)
	if !ok || !u.IsActive {
		return nil, ErrInvalidLogin
	}
	if upgrade {
		u.SetPassword(password)
		if err := db.Save(ctx, u, "password"); err != nil {
			return nil, err
		}
	}
	return u, nil
}

const (
	sessionUser = "_auth_user"
	sessionHash = "_auth_hash"
)

type userKey struct{}

// credential changes with the password, so changing it ends other sessions.
func credential(r *djinn.Request, u *User) string { return sessions.Token(r, "auth", u.Password) }

// LogIn makes u the current user for this and later requests.
func LogIn(r *djinn.Request, u *User) error {
	now := time.Now().UTC()
	u.LastLogin = &now
	if err := r.DB.Save(r.Ctx(), u, "last_login"); err != nil {
		return err
	}
	s := sessions.Get(r)
	var previous string
	if s.Get(sessionUser, &previous) && previous != strconv.FormatInt(u.ID, 10) {
		s.Flush() // never mix two people's data
	} else {
		s.CycleKey()
	}
	r.RotateCSRF()
	r.SetValue(userKey{}, u)
	return KeepSession(r, u)
}

// KeepSession keeps the current session logged in after u's password changed.
func KeepSession(r *djinn.Request, u *User) error {
	s := sessions.Get(r)
	return errors.Join(s.Set(sessionUser, strconv.FormatInt(u.ID, 10)), s.Set(sessionHash, credential(r, u)))
}

// LogOut forgets the current user and all session data.
func LogOut(r *djinn.Request) {
	sessions.Get(r).Flush()
	r.SetValue(userKey{}, (*User)(nil))
}

// CurrentUser returns the logged-in user, or nil.
func CurrentUser(r *djinn.Request) *User {
	if u, ok := r.Value(userKey{}).(*User); ok {
		return u
	}
	u := loadUser(r)
	r.SetValue(userKey{}, u)
	return u
}

func loadUser(r *djinn.Request) *User {
	var id, hash string
	s := sessions.Get(r)
	if !s.Get(sessionUser, &id) || !s.Get(sessionHash, &hash) {
		return nil
	}
	u, err := orm.Objects[User](r.DB).Get(r.Ctx(), orm.Q{"id": id})
	if err != nil {
		if !errors.Is(err, orm.ErrDoesNotExist) {
			r.Env.Settings.Logger.Error("loading the current user failed", "error", err)
		}
		return nil
	}
	if !u.IsActive || subtle.ConstantTimeCompare([]byte(hash), []byte(credential(r, u))) != 1 {
		return nil
	}
	return u
}

// LoginRequired sends anonymous visitors to the login page.
func LoginRequired(view djinn.View) djinn.View {
	return UserPasses(func(*User) bool { return true }, view)
}

// UserPasses lets in logged-in users for whom test is true. Others get a 403,
// and anonymous visitors go to the login page.
func UserPasses(test func(*User) bool, view djinn.View) djinn.View {
	return func(r *djinn.Request) (*djinn.Response, error) {
		u := CurrentUser(r)
		if u == nil {
			return djinn.RedirectTo(LoginURL(r, r.Env.Settings.LoginURL)), nil
		}
		if !test(u) {
			return nil, djinn.Forbidden("You do not have access to this page.")
		}
		return view(r)
	}
}

// LoginURL adds the current page to a login page's address, to return to.
func LoginURL(r *djinn.Request, login string) string {
	return login + "?" + url.Values{"next": {r.URL.RequestURI()}}.Encode()
}

// Login returns a login view using the given template, which receives "form"
// and "next". Visitors go to next, or to fallback, afterwards.
func Login(template, fallback string) djinn.View {
	return func(r *djinn.Request) (*djinn.Response, error) {
		form := forms.New(
			forms.Char("username", forms.MaxLength(150), forms.Attr("autocomplete", "username"), forms.Attr("autofocus", "")),
			forms.Password("password", forms.Attr("autocomplete", "current-password")),
		)
		next := r.GET("next")
		status := 200
		if r.Method == "POST" {
			next = r.POST().Get("next")
			if form.Bind(r.POST()).IsValid() {
				u, err := Authenticate(r.Ctx(), r.DB, form.Text("username"), form.Text("password"))
				if err == nil {
					if err := LogIn(r, u); err != nil {
						return nil, err
					}
					return djinn.RedirectTo(r.SafeRedirect(next, fallback)), nil
				}
				if !errors.Is(err, ErrInvalidLogin) {
					return nil, err
				}
				form.AddError("", err.Error())
			}
			status = 422
		}
		res, err := djinn.Render(r, template, djinn.Vars{"form": form, "next": next})
		if err != nil {
			return nil, err
		}
		return res.WithStatus(status), nil
	}
}

// LogoutView logs the user out and goes to next. It must only accept POST.
func LogoutView(next string) djinn.View {
	return func(r *djinn.Request) (*web.Response, error) {
		LogOut(r)
		return djinn.RedirectTo(r.SafeRedirect(r.POST().Get("next"), next)), nil
	}
}
