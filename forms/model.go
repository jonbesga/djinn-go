package forms

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"djinn/orm"
)

// ModelOptions selects what a model form contains.
type ModelOptions struct {
	Fields   []string // defaults to every editable field
	Exclude  []string
	Location *time.Location // for date-times; defaults to UTC
	Extra    []*Field       // fields that are not on the model
}

// ModelForm edits one model instance.
type ModelForm struct {
	*Form
	Object any // the instance being edited; IsValid copies the data onto it

	db     *orm.DB
	meta   *orm.Meta
	fields []*orm.Field
}

// maxSelect is how many rows a foreign key may offer as a drop-down before it
// becomes a plain ID input.
const maxSelect = 500

// ForModel builds a form for obj, a pointer to a registered model. Its current
// values are the initial data. Foreign key choices are read from db.
func ForModel(ctx context.Context, db *orm.DB, obj any, opts ModelOptions) (*ModelForm, error) {
	meta, err := orm.MetaFor(obj)
	if err != nil {
		return nil, err
	}
	names := opts.Fields
	if names == nil {
		for _, f := range meta.Fields {
			if !f.ReadOnly && f.Kind != orm.BinaryField {
				names = append(names, f.Name)
			}
		}
	}
	m := &ModelForm{Form: New(), Object: obj, db: db, meta: meta}
	for _, name := range names {
		if slices.Contains(opts.Exclude, name) {
			continue
		}
		mf := meta.Field(name)
		if mf == nil || mf.Kind == orm.AutoField || mf.Kind == orm.BinaryField {
			return nil, fmt.Errorf("forms: %s has no editable field %q", meta.Name, name)
		}
		f, err := fromModel(ctx, db, mf, opts.Location)
		if err != nil {
			return nil, err
		}
		if f.Initial, err = initial(mf, obj); err != nil {
			return nil, err
		}
		m.Fields = append(m.Fields, f)
		m.fields = append(m.fields, mf)
	}
	m.Fields = append(m.Fields, opts.Extra...)
	return m, nil
}

func initial(f *orm.Field, obj any) (any, error) {
	if f.Kind == orm.ForeignKeyField {
		if id := f.RelatedID(obj); id != 0 {
			return id, nil
		}
		return nil, nil
	}
	v := f.Value(obj)
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return nil, nil
		}
		v = rv.Elem().Interface()
	}
	if f.Kind == orm.JSONField {
		b, err := json.MarshalIndent(v, "", "  ")
		if err != nil || string(b) == "null" {
			return nil, err
		}
		return string(b), nil
	}
	return v, nil
}

func fromModel(ctx context.Context, db *orm.DB, mf *orm.Field, loc *time.Location) (*Field, error) {
	label := mf.Verbose
	opts := []Option{Label(strings.ToUpper(label[:1]) + label[1:]), Help(mf.Help)}
	if mf.Blank {
		opts = append(opts, Optional())
	}
	if mf.MaxLength > 0 {
		opts = append(opts, MaxLength(mf.MaxLength))
	}
	if len(mf.Choices) > 0 {
		return nullable(Select(mf.Name, mf.Choices, opts...), mf), nil
	}
	switch mf.Kind {
	case orm.BooleanField:
		if mf.Null {
			return nullable(Select(mf.Name, []orm.Choice{{Value: "true", Label: "Yes"}, {Value: "false", Label: "No"}}, opts...), mf), nil
		}
		return Boolean(mf.Name, opts...), nil
	case orm.IntegerField, orm.BigIntegerField:
		return Integer(mf.Name, opts...), nil
	case orm.FloatField:
		return Float(mf.Name, opts...), nil
	case orm.DateField:
		return Date(mf.Name, opts...), nil
	case orm.DateTimeField:
		return DateTime(mf.Name, loc, opts...), nil
	case orm.JSONField:
		f := Textarea(mf.Name, opts...)
		f.empty = nil
		f.convert = func(s string) (any, error) {
			if !json.Valid([]byte(s)) {
				return nil, errors.New("Enter valid JSON.")
			}
			return s, nil
		}
		return f, nil
	case orm.ForeignKeyField:
		return relation(ctx, db, mf, opts)
	}
	f := Char(mf.Name, opts...)
	switch {
	case mf.Format == "email":
		f = Email(mf.Name, opts...)
	case mf.Format == "url":
		f = URL(mf.Name, opts...)
	case mf.Format == "slug":
		f = Slug(mf.Name, opts...)
	case mf.Kind == orm.TextField:
		f = Textarea(mf.Name, opts...)
	}
	return nullable(f, mf), nil
}

// nullable makes an empty input mean null, or the zero value of types that
// have no empty text.
func nullable(f *Field, mf *orm.Field) *Field {
	if mf.Null || (mf.Kind != orm.CharField && mf.Kind != orm.TextField) {
		f.empty = nil
	}
	return f
}

func relation(ctx context.Context, db *orm.DB, mf *orm.Field, opts []Option) (*Field, error) {
	rel, err := mf.Related()
	if err != nil {
		return nil, err
	}
	all := orm.NewQuery(db, rel)
	objs, err := all.Limit(maxSelect + 1).All(ctx)
	if err != nil {
		return nil, err
	}
	if len(objs) > maxSelect {
		f := Integer(mf.Name, opts...)
		f.Help = strings.TrimSpace(f.Help + " Enter the ID of the " + rel.VerboseName + ".")
		f.validators = append(f.validators, func(v any) error {
			ok, err := all.Filter(orm.Q{"id": v}).Exists(ctx)
			if err == nil && !ok {
				err = fmt.Errorf("There is no %s with this ID.", rel.VerboseName)
			}
			return err
		})
		return f, nil
	}
	choices := make([]orm.Choice, len(objs))
	for i, o := range objs {
		choices[i] = orm.Choice{Value: strconv.FormatInt(o.(orm.Record).PK(), 10), Label: orm.Str(o)}
	}
	f := Select(mf.Name, choices, opts...)
	f.empty = nil
	return f, nil
}

// Bind attaches submitted data and returns the form.
func (m *ModelForm) Bind(data url.Values) *ModelForm { m.Form.Bind(data); return m }

// IsValid validates the data, copies it onto Object, runs the model's own
// Clean() error method if it has one, and checks unique fields. The error is
// for database failures, not invalid data.
func (m *ModelForm) IsValid(ctx context.Context) (bool, error) {
	if !m.Form.IsValid() {
		return false, nil
	}
	for i, mf := range m.fields {
		f := m.Fields[i]
		// Inputs can show less than is stored, such as fractions of a second,
		// so leave untouched values alone.
		if raw := m.data.Get(f.Name); raw != "" && raw == f.text(f.Initial) {
			continue
		}
		if err := mf.Set(m.Object, m.Cleaned[f.Name]); err != nil {
			m.AddError(f.Name, "This value is not allowed.")
		}
	}
	if len(m.errors) > 0 {
		return false, nil
	}
	if c, ok := m.Object.(interface{ Clean() error }); ok {
		if err := c.Clean(); err != nil {
			m.AddError("", err.Error())
			return false, nil
		}
	}
	if err := m.checkUnique(ctx); err != nil {
		return false, err
	}
	return len(m.errors) == 0, nil
}

func (m *ModelForm) checkUnique(ctx context.Context) error {
	groups := slices.Clone(m.meta.UniqueTogether)
	for _, f := range m.fields {
		if f.Unique {
			groups = append(groups, []string{f.Name})
		}
	}
	for _, group := range groups {
		q := orm.Q{}
		var labels []string
		for _, name := range group {
			f := m.meta.Field(name)
			q[name] = f.Value(m.Object)
			labels = append(labels, f.Verbose)
		}
		others := orm.NewQuery(m.db, m.meta).Filter(q)
		for name := range maps.Keys(q) { // nulls never clash
			others = others.Filter(orm.Q{name + "__isnull": false})
		}
		if id := m.Object.(orm.Record).PK(); id != 0 {
			others = others.Exclude(orm.Q{"id": id})
		}
		taken, err := others.Exists(ctx)
		if err != nil {
			return err
		}
		if taken {
			field := ""
			if len(group) == 1 {
				field = group[0]
			}
			m.AddError(field, fmt.Sprintf("Another %s already has this %s.", m.meta.VerboseName, strings.Join(labels, " and ")))
		}
	}
	return nil
}

// Save writes Object to the database. Call it after IsValid returns true.
func (m *ModelForm) Save(ctx context.Context) error { return m.db.Save(ctx, m.Object) }
