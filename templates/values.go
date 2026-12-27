package templates

import (
	"cmp"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Lookuper lets a type decide what {{ value.name }} means. Returning a non-nil
// delegate continues the lookup on that object instead.
type Lookuper interface {
	TemplateLookup(name string) (value any, delegate any, err error)
}

var errorType = reflect.TypeFor[error]()

// call invokes functions that take no arguments, as Django does.
func call(v any) (any, error) {
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Func || rv.IsNil() {
		return v, nil
	}
	return callValue(rv)
}

func callValue(fn reflect.Value) (any, error) {
	t := fn.Type()
	if t.NumIn() != 0 || t.NumOut() == 0 || t.NumOut() > 2 || (t.NumOut() == 2 && t.Out(1) != errorType) {
		return nil, fmt.Errorf("templates cannot call a %s", t)
	}
	out := fn.Call(nil)
	if len(out) == 2 && !out[1].IsNil() {
		return nil, out[1].Interface().(error)
	}
	return out[0].Interface(), nil
}

func normalize(s string) string { return strings.ToLower(strings.ReplaceAll(s, "_", "")) }

type member struct {
	method int // -1 if it is a field
	field  []int
}

type memberKey struct {
	t    reflect.Type
	name string
}

var members sync.Map // memberKey -> member

// find matches a template name such as pub_date to a method or field.
func find(t reflect.Type, name string) (member, bool) {
	key := memberKey{t, name}
	if m, ok := members.Load(key); ok {
		return m.(member), true
	}
	want, found, ok := normalize(name), member{method: -1}, false
	for i := range t.NumMethod() {
		if normalize(t.Method(i).Name) == want {
			found, ok = member{method: i}, true
		}
	}
	st := t
	if st.Kind() == reflect.Pointer {
		st = st.Elem()
	}
	if !ok && st.Kind() == reflect.Struct {
		for _, f := range reflect.VisibleFields(st) {
			if f.IsExported() && normalize(f.Name) == want {
				found.field, ok = f.Index, true
				break
			}
		}
	}
	if ok { // only store hits, so unknown names cannot grow the cache
		members.Store(key, found)
	}
	return found, ok
}

// Lookup resolves one step of a dotted path: map key, method, struct field or
// list index. Unknown names give nil, which renders as nothing.
func Lookup(v any, name string) (any, error) {
	for range 10 { // follow delegates
		l, ok := v.(Lookuper)
		if !ok {
			break
		}
		if rv := reflect.ValueOf(v); rv.Kind() == reflect.Pointer && rv.IsNil() {
			return nil, nil
		}
		value, delegate, err := l.TemplateLookup(name)
		if err != nil || delegate == nil {
			if err != nil {
				return nil, err
			}
			return call(value)
		}
		v = delegate
	}
	rv := reflect.ValueOf(v)
	if !rv.IsValid() || (rv.Kind() == reflect.Pointer && rv.IsNil()) {
		return nil, nil
	}
	if rv.Kind() == reflect.Map && rv.Type().Key().Kind() == reflect.String {
		if item := rv.MapIndex(reflect.ValueOf(name).Convert(rv.Type().Key())); item.IsValid() {
			return call(item.Interface())
		}
	}
	if m, ok := find(rv.Type(), name); ok {
		if m.method >= 0 {
			return callValue(rv.Method(m.method))
		}
		f, err := reflect.Indirect(rv).FieldByIndexErr(m.field)
		if err != nil {
			return nil, nil // through a nil embedded pointer
		}
		return call(f.Interface())
	}
	for rv.Kind() == reflect.Pointer {
		rv = rv.Elem()
	}
	if i, err := strconv.Atoi(name); err == nil && i >= 0 {
		if k := rv.Kind(); (k == reflect.Slice || k == reflect.Array) && i < rv.Len() {
			return rv.Index(i).Interface(), nil
		}
	}
	return nil, nil
}

// Truthy follows Python: zero numbers and empty strings and lists are false.
func Truthy(v any) bool {
	if v == nil {
		return false
	}
	if t, ok := v.(interface{ IsZero() bool }); ok {
		if rv := reflect.ValueOf(v); rv.Kind() != reflect.Pointer || !rv.IsNil() {
			return !t.IsZero()
		}
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Bool:
		return rv.Bool()
	case reflect.String, reflect.Slice, reflect.Map, reflect.Array:
		return rv.Len() > 0
	case reflect.Pointer, reflect.Interface, reflect.Func:
		return !rv.IsNil()
	case reflect.Struct:
		return true
	}
	return !rv.IsZero()
}

func toString(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case Safe:
		return string(t)
	case bool:
		if t {
			return "True"
		}
		return "False"
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case error:
		return t.Error()
	case fmt.Stringer:
		if rv := reflect.ValueOf(v); rv.Kind() == reflect.Pointer && rv.IsNil() {
			return ""
		}
		return t.String()
	}
	if rv := reflect.ValueOf(v); rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return ""
		}
		if rv.Elem().Kind() != reflect.Struct {
			return toString(rv.Elem().Interface())
		}
	}
	return fmt.Sprint(v)
}

func toFloat(v any) (float64, bool) {
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Pointer && !rv.IsNil() {
		rv = rv.Elem()
	}
	switch {
	case !rv.IsValid():
		return 0, false
	case rv.CanInt():
		return float64(rv.Int()), true
	case rv.CanUint():
		return float64(rv.Uint()), true
	case rv.CanFloat():
		return rv.Float(), true
	}
	return 0, false
}

func isText(v any) (string, bool) {
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.String {
		return rv.String(), true
	}
	return "", false
}

// compare orders two values; ok is false if they are not comparable.
func compare(a, b any) (n int, ok bool) {
	if x, isX := a.(dateOnly); isX {
		if y, isY := b.(dateOnly); isY {
			return x.DateOnly().Compare(y.DateOnly()), true
		}
	}
	if x, isX := toFloat(a); isX {
		if y, isY := toFloat(b); isY {
			return cmp.Compare(x, y), true
		}
	}
	if x, isX := isText(a); isX {
		if y, isY := isText(b); isY {
			return cmp.Compare(x, y), true
		}
	}
	if x, isX := a.(time.Time); isX {
		if y, isY := b.(time.Time); isY {
			return x.Compare(y), true
		}
	}
	return 0, false
}

func equal(a, b any) bool {
	if n, ok := compare(a, b); ok {
		return n == 0
	}
	if x, ok := a.(interface{ PK() int64 }); ok { // the same row loaded twice
		if y, ok := b.(interface{ PK() int64 }); ok && reflect.TypeOf(a) == reflect.TypeOf(b) &&
			!reflect.ValueOf(a).IsNil() && !reflect.ValueOf(b).IsNil() {
			return x.PK() == y.PK()
		}
	}
	return reflect.DeepEqual(a, b)
}

func contains(item, list any) (bool, error) {
	if s, ok := isText(list); ok {
		return strings.Contains(s, toString(item)), nil
	}
	if rv := reflect.ValueOf(list); rv.Kind() == reflect.Map {
		for _, k := range rv.MapKeys() {
			if equal(item, k.Interface()) {
				return true, nil
			}
		}
		return false, nil
	}
	items, err := toSlice(list)
	for _, x := range items {
		if equal(item, x) {
			return true, nil
		}
	}
	return false, err
}
