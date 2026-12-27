package orm

import (
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Kind is the abstract column type of a field.
type Kind string

const (
	AutoField       Kind = "auto"
	CharField       Kind = "char"
	TextField       Kind = "text"
	IntegerField    Kind = "integer"
	BigIntegerField Kind = "biginteger"
	BooleanField    Kind = "boolean"
	FloatField      Kind = "float"
	DateTimeField   Kind = "datetime"
	DateField       Kind = "date"
	BinaryField     Kind = "binary"
	JSONField       Kind = "json"
	ForeignKeyField Kind = "foreignkey"
)

// OnDelete is what happens to a row when the row it references is deleted.
type OnDelete string

const (
	Cascade  OnDelete = "cascade"
	Restrict OnDelete = "restrict"
	SetNull  OnDelete = "set_null"
)

// FieldSpec is the part of a field that affects the database schema. It is
// what migrations record.
type FieldSpec struct {
	Name       string
	Column     string // defaults to Name, or Name+"_id" for foreign keys
	Kind       Kind
	MaxLength  int
	Null       bool
	Unique     bool
	Index      bool
	Default    string   // used for existing rows when the column is added
	References string   // "app.Model", foreign keys only
	OnDelete   OnDelete // foreign keys only
}

// Col returns the database column name.
func (f FieldSpec) Col() string {
	switch {
	case f.Column != "":
		return f.Column
	case f.Kind == ForeignKeyField:
		return f.Name + "_id"
	}
	return f.Name
}

// Choice is one allowed value of a field with a fixed set of options.
type Choice struct{ Value, Label string }

// Field describes one model field.
type Field struct {
	FieldSpec
	GoName     string
	Type       reflect.Type // Go type with any pointer removed
	Verbose    string
	Help       string
	Format     string // "email", "url" or "slug": validated by forms
	Choices    []Choice
	Blank      bool // may be left empty in forms
	ReadOnly   bool // hidden from generated forms
	AutoNow    bool
	AutoNowAdd bool

	index   []int
	pointer bool
	related reflect.Type
}

// Related returns the metadata of the model a foreign key points to.
func (f *Field) Related() (*Meta, error) {
	if f.related == nil {
		return nil, fmt.Errorf("orm: %s is not a relation", f.Name)
	}
	return metaOf(f.related)
}

// Value reads the field from a model instance (a pointer to the struct).
func (f *Field) Value(obj any) any {
	return reflect.ValueOf(obj).Elem().FieldByIndex(f.index).Interface()
}

// RelatedID reads the key held by a foreign key field; 0 means null.
func (f *Field) RelatedID(obj any) int64 {
	if fk, ok := f.Value(obj).(foreignKey); ok {
		return fk.fkID()
	}
	return 0
}

// Set assigns v, converting between compatible types. Nil means null.
func (f *Field) Set(obj any, v any) error {
	return f.assign(reflect.ValueOf(obj).Elem().FieldByIndex(f.index), v)
}

// Options customises a model. Return it from a Meta method on the struct.
type Options struct {
	Table             string
	Ordering          []string
	VerboseName       string
	VerboseNamePlural string
	UniqueTogether    [][]string
	Indexes           [][]string
}

// Meta is the parsed description of a model.
type Meta struct {
	Options
	App    string
	Name   string
	Type   reflect.Type
	Fields []*Field // the primary key is always first

	byName map[string]*Field
}

// Label returns "app.Model".
func (m *Meta) Label() string { return m.App + "." + m.Name }

// Field finds a field by its snake_case name. "pk" is an alias for "id", and
// foreign keys also answer to "<name>_id".
func (m *Meta) Field(name string) *Field { return m.byName[name] }

// New allocates an instance with its declared defaults applied.
func (m *Meta) New() any {
	obj := reflect.New(m.Type).Interface()
	for _, f := range m.Fields {
		if f.Default != "" {
			_ = f.Set(obj, f.Default) // validated at registration
		}
	}
	return obj
}

var registry = struct {
	sync.RWMutex
	byType  map[reflect.Type]*Meta
	byLabel map[string]*Meta
}{byType: map[reflect.Type]*Meta{}, byLabel: map[string]*Meta{}}

// Register declares models as belonging to an app. Pass zero values:
// orm.Register("polls", Question{}, Choice{}). Registering twice is a no-op.
func Register(app string, models ...any) error {
	for _, m := range models {
		t := reflect.TypeOf(m)
		if t != nil && t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		if t == nil || t.Kind() != reflect.Struct {
			return fmt.Errorf("orm: %T is not a struct", m)
		}
		meta, err := parseModel(app, t)
		if err != nil {
			return err
		}
		registry.Lock()
		if old := registry.byLabel[meta.Label()]; old != nil && old.Type != t {
			registry.Unlock()
			return fmt.Errorf("orm: two models are named %s", meta.Label())
		}
		if old := registry.byType[t]; old != nil {
			registry.Unlock()
			if old.App != app {
				return fmt.Errorf("orm: %s is already registered in app %q", t.Name(), old.App)
			}
			continue
		}
		registry.byType[t], registry.byLabel[meta.Label()] = meta, meta
		registry.Unlock()
	}
	return nil
}

// Models returns every registered model, sorted by label.
func Models() []*Meta {
	registry.RLock()
	defer registry.RUnlock()
	out := make([]*Meta, 0, len(registry.byLabel))
	for _, m := range registry.byLabel {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Label() < out[j].Label() })
	return out
}

// MetaFor returns the metadata of a registered model instance or zero value.
func MetaFor(model any) (*Meta, error) {
	t := reflect.TypeOf(model)
	if t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return metaOf(t)
}

func metaOf(t reflect.Type) (*Meta, error) {
	registry.RLock()
	defer registry.RUnlock()
	if m := registry.byType[t]; m != nil {
		return m, nil
	}
	return nil, fmt.Errorf("orm: model %v is not registered; add it to an App's Models", t)
}

// CheckRelations verifies that every foreign key points at a registered model.
func CheckRelations() error {
	for _, m := range Models() {
		for _, f := range m.Fields {
			if f.Kind != ForeignKeyField {
				continue
			}
			if _, err := f.Related(); err != nil {
				return fmt.Errorf("%s.%s: %w", m.Label(), f.Name, err)
			}
		}
	}
	return nil
}

var (
	modelType = reflect.TypeFor[Model]()
	timeType  = reflect.TypeFor[time.Time]()
	dateType  = reflect.TypeFor[Date]()
	bytesType = reflect.TypeFor[[]byte]()
	fkType    = reflect.TypeFor[foreignKey]()
)

func parseModel(app string, t reflect.Type) (*Meta, error) {
	m := &Meta{App: app, Name: t.Name(), Type: t, byName: map[string]*Field{}}
	if o, ok := reflect.New(t).Interface().(interface{ Meta() Options }); ok {
		m.Options = o.Meta()
	}
	if m.Table == "" {
		m.Table = app + "_" + strings.ToLower(t.Name())
	}
	if m.VerboseName == "" {
		m.VerboseName = strings.ReplaceAll(SnakeCase(t.Name()), "_", " ")
	}
	if m.VerboseNamePlural == "" {
		m.VerboseNamePlural = m.VerboseName + "s"
	}
	for i := range t.NumField() {
		sf := t.Field(i)
		if sf.Type == modelType && sf.Anonymous {
			m.Fields = append([]*Field{{
				FieldSpec: FieldSpec{Name: "id", Kind: AutoField},
				GoName:    "ID", Type: reflect.TypeFor[int64](), Verbose: "ID",
				ReadOnly: true, Blank: true, index: []int{i, 0},
			}}, m.Fields...)
			continue
		}
		if !sf.IsExported() || sf.Tag.Get("orm") == "-" {
			continue
		}
		f, err := parseField(sf)
		if err != nil {
			return nil, fmt.Errorf("orm: %s.%s: %w", t.Name(), sf.Name, err)
		}
		m.Fields = append(m.Fields, f)
	}
	if len(m.Fields) == 0 || m.Fields[0].Kind != AutoField {
		return nil, fmt.Errorf("orm: %s must embed orm.Model", t.Name())
	}
	for _, f := range m.Fields {
		if strings.Contains(f.Name, "__") {
			return nil, fmt.Errorf("orm: %s.%s: field names cannot contain a double underscore", t.Name(), f.GoName)
		}
		if m.byName[f.Name] != nil {
			return nil, fmt.Errorf("orm: %s has two fields named %q", t.Name(), f.Name)
		}
		m.byName[f.Name] = f
	}
	m.byName["pk"] = m.Fields[0]
	for _, f := range m.Fields {
		if alias := f.Name + "_id"; f.Kind == ForeignKeyField && m.byName[alias] == nil {
			m.byName[alias] = f
		}
	}
	for _, group := range append(append([][]string{}, m.UniqueTogether...), m.Indexes...) {
		for _, name := range group {
			if m.byName[name] == nil {
				return nil, fmt.Errorf("orm: %s.Meta refers to unknown field %q", t.Name(), name)
			}
		}
	}
	return m, nil
}

func parseField(sf reflect.StructField) (*Field, error) {
	f := &Field{GoName: sf.Name, Type: sf.Type, index: sf.Index}
	f.Name = SnakeCase(sf.Name)
	f.Verbose = strings.ReplaceAll(f.Name, "_", " ")
	if f.Type.Kind() == reflect.Pointer {
		f.Type, f.pointer, f.Null, f.Blank = f.Type.Elem(), true, true, true
	}

	opts := map[string]string{}
	for part := range strings.SplitSeq(sf.Tag.Get("orm"), ";") {
		if part = strings.TrimSpace(part); part != "" {
			k, v, _ := strings.Cut(part, "=")
			opts[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	has := func(k string) bool { _, ok := opts[k]; delete(opts, k); return ok }
	take := func(k string) string { v := opts[k]; delete(opts, k); return v }

	asJSON := has("json")
	if v := take("max_length"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("bad max_length %q", v)
		}
		f.MaxLength = n
	}
	switch {
	case asJSON:
		f.Kind = JSONField
	case f.Type.Implements(fkType):
		if f.pointer {
			return nil, fmt.Errorf("use FK[T] with the null option, not *FK[T]")
		}
		f.Kind = ForeignKeyField
		f.related = reflect.Zero(f.Type).Interface().(foreignKey).relatedType()
	case f.Type == dateType:
		f.Kind = DateField
	case f.Type == timeType:
		f.Kind = DateTimeField
	case f.Type == bytesType:
		f.Kind = BinaryField
	default:
		switch f.Type.Kind() {
		case reflect.String:
			f.Kind = TextField
			if f.MaxLength > 0 {
				f.Kind = CharField
			}
		case reflect.Bool:
			f.Kind, f.Blank = BooleanField, true
		case reflect.Int8, reflect.Int16, reflect.Int32, reflect.Uint8, reflect.Uint16:
			f.Kind = IntegerField
		case reflect.Int, reflect.Int64, reflect.Uint32:
			f.Kind = BigIntegerField
		case reflect.Float32, reflect.Float64:
			f.Kind = FloatField
		default:
			return nil, fmt.Errorf(`unsupported type %s (tag it orm:"json" to store it as JSON, or orm:"-" to skip it)`, sf.Type)
		}
	}
	if has("null") {
		if f.Kind != ForeignKeyField && !f.pointer {
			return nil, fmt.Errorf("make the field a pointer (*%s) to allow null", f.Type)
		}
		f.Null, f.Blank = true, true
	}
	if f.Kind == ForeignKeyField {
		f.OnDelete = Cascade
		if v := take("on_delete"); v != "" {
			f.OnDelete = OnDelete(v)
		}
		switch f.OnDelete {
		case Cascade, Restrict:
		case SetNull:
			if !f.Null {
				return nil, fmt.Errorf("on_delete=set_null requires the null option")
			}
		default:
			return nil, fmt.Errorf("unknown on_delete %q", f.OnDelete)
		}
		f.Index = true
	}
	f.Unique = has("unique")
	f.Index = (has("index") || f.Index) && !f.Unique
	f.Blank = has("blank") || f.Blank
	f.AutoNow, f.AutoNowAdd = has("auto_now"), has("auto_now_add")
	f.ReadOnly = has("readonly") || f.AutoNow || f.AutoNowAdd
	if (f.AutoNow || f.AutoNowAdd) && f.Type != timeType {
		return nil, fmt.Errorf("auto_now needs a time.Time field")
	}
	f.Column, f.Help, f.Default = take("column"), take("help"), take("default")
	if v := take("verbose"); v != "" {
		f.Verbose = v
	}
	for _, format := range []string{"email", "url", "slug"} {
		if has(format) {
			f.Format = format
		}
	}
	if v := take("choices"); v != "" {
		for c := range strings.SplitSeq(v, "|") {
			value, label, ok := strings.Cut(c, ":")
			if !ok {
				label = value
			}
			f.Choices = append(f.Choices, Choice{value, label})
		}
	}
	for k := range opts {
		return nil, fmt.Errorf("unknown option %q in orm tag", k)
	}
	if f.Default != "" {
		if err := f.assign(reflect.New(sf.Type).Elem(), f.Default); err != nil {
			return nil, fmt.Errorf("bad default: %w", err)
		}
	}
	return f, nil
}

// Spec returns the schema-relevant part of the field with its reference
// resolved to a label.
func (f *Field) Spec() (FieldSpec, error) {
	s := f.FieldSpec
	if f.Kind == ForeignKeyField {
		rel, err := f.Related()
		if err != nil {
			return s, err
		}
		s.References = rel.Label()
	}
	return s, nil
}

// SnakeCase converts a Go identifier: PubDate -> pub_date, HTMLBody -> html_body.
func SnakeCase(s string) string {
	var b strings.Builder
	rs := []rune(s)
	for i, r := range rs {
		if unicode.IsUpper(r) && i > 0 && rs[i-1] != '_' &&
			(!unicode.IsUpper(rs[i-1]) || (i+1 < len(rs) && unicode.IsLower(rs[i+1]))) {
			b.WriteByte('_')
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}
