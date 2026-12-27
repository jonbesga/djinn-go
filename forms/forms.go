// Package forms validates submitted data and renders HTML forms.
package forms

import (
	"errors"
	"fmt"
	"html"
	"net/mail"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"djinn/orm"
	"djinn/templates"
)

// Field is one form input.
type Field struct {
	Name     string
	Label    string
	Help     string
	Required bool
	Initial  any
	// Widget is the input type, or "textarea" or "select".
	Widget    string
	MaxLength int
	Choices   []orm.Choice // for selects
	Attrs     map[string]string

	convert    func(string) (any, error) // called with non-empty text only
	empty      any                       // cleaned value of an empty input
	validators []func(any) error
	location   *time.Location
}

// Option configures a field.
type Option func(*Field)

func Optional() Option       { return func(f *Field) { f.Required = false } }
func Label(s string) Option  { return func(f *Field) { f.Label = s } }
func Help(s string) Option   { return func(f *Field) { f.Help = s } }
func Initial(v any) Option   { return func(f *Field) { f.Initial = v } }
func Widget(s string) Option { return func(f *Field) { f.Widget = s } }
func MaxLength(n int) Option { return func(f *Field) { f.MaxLength = n } }
func Validate(fn func(value any) error) Option {
	return func(f *Field) { f.validators = append(f.validators, fn) }
}

// Attr sets an HTML attribute on the input.
func Attr(name, value string) Option {
	return func(f *Field) {
		if f.Attrs == nil {
			f.Attrs = map[string]string{}
		}
		f.Attrs[name] = value
	}
}

func newField(name, widget string, empty any, convert func(string) (any, error), opts []Option) *Field {
	label := strings.ReplaceAll(name, "_", " ")
	if label != "" {
		label = strings.ToUpper(label[:1]) + label[1:]
	}
	f := &Field{Name: name, Label: label, Required: true, Widget: widget, empty: empty, convert: convert}
	for _, o := range opts {
		o(f)
	}
	return f
}

func asIs(s string) (any, error) { return s, nil }

func Char(name string, opts ...Option) *Field     { return newField(name, "text", "", asIs, opts) }
func Textarea(name string, opts ...Option) *Field { return newField(name, "textarea", "", asIs, opts) }

// Password never shows a submitted value again and does not trim spaces.
func Password(name string, opts ...Option) *Field {
	return newField(name, "password", "", asIs, opts)
}

func Integer(name string, opts ...Option) *Field {
	return newField(name, "number", nil, func(s string) (any, error) {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil, errors.New("Enter a whole number.")
		}
		return n, nil
	}, opts)
}

func Float(name string, opts ...Option) *Field {
	return newField(name, "number", nil, func(s string) (any, error) {
		n, err := strconv.ParseFloat(s, 64)
		if err != nil || n != n || n > 1e308 || n < -1e308 {
			return nil, errors.New("Enter a number.")
		}
		return n, nil
	}, append([]Option{Attr("step", "any")}, opts...))
}

// Boolean is a checkbox. Required means it must be ticked, so it is optional
// unless you ask for that.
func Boolean(name string, opts ...Option) *Field {
	f := newField(name, "checkbox", false, func(s string) (any, error) {
		return !slices.Contains([]string{"false", "False", "0", "off"}, s), nil
	}, append([]Option{Optional()}, opts...))
	return f
}

func Email(name string, opts ...Option) *Field {
	return newField(name, "email", "", checkEmail, opts)
}

func checkEmail(s string) (any, error) {
	a, err := mail.ParseAddress(s)
	if err != nil || a.Address != s || !strings.Contains(s[strings.LastIndex(s, "@")+1:], ".") {
		return nil, errors.New("Enter a valid email address.")
	}
	return s, nil
}

func URL(name string, opts ...Option) *Field { return newField(name, "url", "", checkURL, opts) }

func checkURL(s string) (any, error) {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("Enter a valid URL, starting with http:// or https://.")
	}
	return s, nil
}

func Slug(name string, opts ...Option) *Field { return newField(name, "text", "", checkSlug, opts) }

var slugPattern = regexp.MustCompile(`^[-a-zA-Z0-9_]+$`)

func checkSlug(s string) (any, error) {
	if !slugPattern.MatchString(s) {
		return nil, errors.New("Use only letters, numbers, underscores and hyphens.")
	}
	return s, nil
}

// Select offers fixed choices.
func Select(name string, choices []orm.Choice, opts ...Option) *Field {
	return newField(name, "select", "", func(s string) (any, error) {
		if !slices.ContainsFunc(choices, func(c orm.Choice) bool { return c.Value == s }) {
			return nil, errors.New("Select one of the available choices.")
		}
		return s, nil
	}, append([]Option{func(f *Field) { f.Choices = choices }}, opts...))
}

func Date(name string, opts ...Option) *Field {
	return newField(name, "date", nil, func(s string) (any, error) {
		t, err := time.Parse("2006-01-02", s)
		if err != nil {
			return nil, errors.New("Enter a valid date.")
		}
		return orm.DateOf(t), nil
	}, opts)
}

// DateTime reads and shows times in loc, or UTC if it is nil.
func DateTime(name string, loc *time.Location, opts ...Option) *Field {
	if loc == nil {
		loc = time.UTC
	}
	f := newField(name, "datetime-local", nil, func(s string) (any, error) {
		for _, layout := range []string{"2006-01-02T15:04:05", "2006-01-02T15:04"} {
			if t, err := time.ParseInLocation(layout, s, loc); err == nil {
				return t.UTC(), nil
			}
		}
		return nil, errors.New("Enter a valid date and time.")
	}, append([]Option{Attr("step", "1")}, opts...))
	f.location = loc
	return f
}

// text is how a value appears in the input.
func (f *Field) text(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case time.Time:
		if t.IsZero() {
			return ""
		}
		if f.location != nil {
			t = t.In(f.location)
		}
		return t.Format("2006-01-02T15:04:05")
	case *time.Time:
		if t == nil {
			return ""
		}
		return f.text(*t)
	case orm.Date:
		if t.IsZero() {
			return ""
		}
		return t.String()
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}

func (f *Field) clean(raw string) (any, error) {
	if f.Widget != "password" {
		raw = strings.TrimSpace(raw)
	}
	if raw == "" {
		if f.Required {
			return nil, errors.New("This field is required.")
		}
		return f.empty, nil
	}
	if !utf8.ValidString(raw) || strings.ContainsRune(raw, 0) {
		return nil, errors.New("This contains characters that are not allowed.")
	}
	if n := utf8.RuneCountInString(raw); f.MaxLength > 0 && n > f.MaxLength {
		return nil, fmt.Errorf("Use at most %d characters (this has %d).", f.MaxLength, n)
	}
	v, err := f.convert(raw)
	if err != nil {
		return nil, err
	}
	for _, check := range f.validators {
		if err := check(v); err != nil {
			return nil, err
		}
	}
	return v, nil
}

// Form is a set of fields and, once bound, the data submitted for them. Build
// a new one for each request.
type Form struct {
	Fields  []*Field
	Cleaned map[string]any // valid values, after IsValid

	// Clean, if set, checks fields against each other once each is valid. It
	// can call AddError.
	Clean func(*Form) error

	data   url.Values
	bound  bool
	errors map[string][]string
	done   bool
}

// New returns an unbound form.
func New(fields ...*Field) *Form { return &Form{Fields: fields} }

// Bind attaches submitted data and returns the form.
func (f *Form) Bind(data url.Values) *Form {
	f.data, f.bound, f.done = data, true, false
	return f
}

func (f *Form) Bound() bool { return f.bound }

// AddError records an error on a field, or on the whole form if name is "".
func (f *Form) AddError(name, message string) {
	if f.errors == nil {
		f.errors = map[string][]string{}
	}
	f.errors[name] = append(f.errors[name], message)
	delete(f.Cleaned, name)
}

// IsValid validates bound data. An unbound form is never valid.
func (f *Form) IsValid() bool {
	if !f.bound {
		return false
	}
	if !f.done {
		f.done, f.errors, f.Cleaned = true, nil, map[string]any{}
		for _, field := range f.Fields {
			if v, err := field.clean(f.data.Get(field.Name)); err != nil {
				f.AddError(field.Name, err.Error())
			} else {
				f.Cleaned[field.Name] = v
			}
		}
		if f.Clean != nil && len(f.errors) == 0 {
			if err := f.Clean(f); err != nil {
				f.AddError("", err.Error())
			}
		}
	}
	return len(f.errors) == 0
}

// Text returns a cleaned text value.
func (f *Form) Text(name string) string { s, _ := f.Cleaned[name].(string); return s }

// Int returns a cleaned integer value, or 0 if it was left empty.
func (f *Form) Int(name string) int64 { n, _ := f.Cleaned[name].(int64); return n }

// Bool returns a cleaned checkbox value.
func (f *Form) Bool(name string) bool { b, _ := f.Cleaned[name].(bool); return b }

// Errors returns every error by field name; "" holds form-wide errors.
func (f *Form) Errors() map[string][]string { return f.errors }

// NonFieldErrors returns errors about the form as a whole.
func (f *Form) NonFieldErrors() []string { return f.errors[""] }

// Field returns a field by name for rendering, or nil.
func (f *Form) Field(name string) *BoundField {
	for _, field := range f.Fields {
		if field.Name == name {
			return &BoundField{field, f}
		}
	}
	return nil
}

// Inputs returns every field ready for rendering.
func (f *Form) Inputs() []*BoundField {
	out := make([]*BoundField, len(f.Fields))
	for i, field := range f.Fields {
		out[i] = &BoundField{field, f}
	}
	return out
}

// TemplateLookup gives templates {{ form.title }} for a field, alongside
// {{ form.inputs }} and {{ form.non_field_errors }}.
func (f *Form) TemplateLookup(name string) (any, any, error) {
	if b := f.Field(name); b != nil {
		return b, nil, nil
	}
	switch name {
	case "inputs":
		return f.Inputs(), nil, nil
	case "errors":
		return f.Errors(), nil, nil
	case "non_field_errors":
		return f.NonFieldErrors(), nil, nil
	}
	return nil, nil, fmt.Errorf("form has no field %q", name)
}

// HTML renders every field, without the <form> tag or CSRF token.
func (f *Form) HTML() templates.Safe {
	out := errorList(f.NonFieldErrors(), "")
	for _, b := range f.Inputs() {
		out += b.Row()
	}
	return out
}

func errorList(errs []string, id string) templates.Safe {
	if len(errs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(`<ul class="errorlist"`)
	if id != "" {
		b.WriteString(` id="` + html.EscapeString(id) + `"`)
	}
	b.WriteString(` role="alert">`)
	for _, e := range errs {
		b.WriteString("<li>" + html.EscapeString(e) + "</li>")
	}
	b.WriteString("</ul>")
	return templates.Safe(b.String())
}

// BoundField is a field together with the data of its form.
type BoundField struct {
	*Field
	form *Form
}

func (b *BoundField) ID() string       { return "id_" + b.Name }
func (b *BoundField) Errors() []string { return b.form.errors[b.Name] }

// ErrorList renders the field's errors.
func (b *BoundField) ErrorList() templates.Safe { return errorList(b.Errors(), b.ID()+"_errors") }

// Value is the text to show in the input.
func (b *BoundField) Value() string {
	if b.Widget == "password" {
		return ""
	}
	if b.form.bound {
		return b.form.data.Get(b.Name)
	}
	return b.text(b.Initial)
}

// Row renders the label, input, help and errors together.
func (b *BoundField) Row() templates.Safe {
	label := fmt.Sprintf(`<label for="%s">%s</label>`, b.ID(), html.EscapeString(b.Label))
	help := ""
	if b.Help != "" {
		help = fmt.Sprintf(`<small class="help" id="%s_help">%s</small>`, b.ID(), html.EscapeString(b.Help))
	}
	body := label + string(b.HTML())
	class := "field"
	if b.Widget == "checkbox" {
		body, class = string(b.HTML())+label, "field field-checkbox"
	}
	if b.Widget == "hidden" {
		return b.HTML()
	}
	return templates.Safe(fmt.Sprintf(`<div class="%s">%s%s%s</div>`, class, body, help, b.ErrorList()))
}

// HTML renders just the input.
func (b *BoundField) HTML() templates.Safe {
	attrs := map[string]string{"id": b.ID(), "name": b.Name}
	for k, v := range b.Attrs {
		attrs[k] = v
	}
	if b.Required {
		attrs["required"] = ""
	}
	if b.MaxLength > 0 && b.Widget != "select" {
		attrs["maxlength"] = strconv.Itoa(b.MaxLength)
	}
	var described []string
	if b.Help != "" {
		described = append(described, b.ID()+"_help")
	}
	if len(b.Errors()) > 0 {
		attrs["aria-invalid"] = "true"
		described = append(described, b.ID()+"_errors")
	}
	if len(described) > 0 {
		attrs["aria-describedby"] = strings.Join(described, " ")
	}
	value := b.Value()
	switch b.Widget {
	case "textarea":
		// Browsers drop one leading newline, so add one to keep the value's own.
		return templates.Safe("<textarea" + attributes(attrs) + ">\n" + html.EscapeString(value) + "</textarea>")
	case "select":
		var s strings.Builder
		s.WriteString("<select" + attributes(attrs) + ">")
		if !b.Required || value == "" {
			s.WriteString(`<option value="">---------</option>`)
		}
		for _, c := range b.Choices {
			selected := ""
			if c.Value == value {
				selected = " selected"
			}
			fmt.Fprintf(&s, `<option value="%s"%s>%s</option>`, html.EscapeString(c.Value), selected, html.EscapeString(c.Label))
		}
		s.WriteString("</select>")
		return templates.Safe(s.String())
	case "checkbox":
		if v, _ := b.convert(value); value != "" && v == true {
			attrs["checked"] = ""
		}
	default:
		attrs["value"] = value
	}
	attrs["type"] = b.Widget
	return templates.Safe("<input" + attributes(attrs) + ">")
}

func attributes(attrs map[string]string) string {
	names := make([]string, 0, len(attrs))
	for k := range attrs {
		names = append(names, k)
	}
	slices.Sort(names)
	var b strings.Builder
	for _, k := range names {
		b.WriteString(" " + k)
		if v := attrs[k]; v != "" || k == "value" {
			b.WriteString(`="` + html.EscapeString(v) + `"`)
		}
	}
	return b.String()
}
