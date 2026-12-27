package orm

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"time"
)

var timeLayouts = []string{
	time.RFC3339Nano,
	"2006-01-02 15:04:05.999999999-07:00",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02T15:04:05.999999999",
	"2006-01-02T15:04",
	"2006-01-02 15:04",
	"2006-01-02",
}

func parseTime(s string) (time.Time, error) {
	for _, l := range timeLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("%q is not a date or time", s)
}

// encode converts a Go value into what the driver should receive for a column
// of this field's kind. It accepts model instances for foreign keys and
// strings for any kind, so URL parameters can be used in filters directly.
func (f *Field) encode(d Dialect, v any) (any, error) {
	fail := func() (any, error) {
		return nil, fmt.Errorf("orm: field %q (%s) cannot use value %#v", f.Name, f.Kind, v)
	}
	if v == nil {
		return nil, nil
	}
	if f.Kind == JSONField {
		if rv := reflect.ValueOf(v); rv.Kind() == reflect.Pointer && rv.IsNil() {
			return nil, nil
		}
		b, err := json.Marshal(v)
		return string(b), err
	}
	if f.Kind == ForeignKeyField || f.Kind == AutoField {
		var id int64
		switch x := v.(type) {
		case Record:
			if reflect.ValueOf(x).IsNil() {
				return nil, nil
			}
			if id = x.PK(); id == 0 {
				return nil, fmt.Errorf("orm: unsaved %T used for field %q", v, f.Name)
			}
			return id, nil
		case foreignKey:
			if id = x.fkID(); id == 0 {
				return nil, nil
			}
			return id, nil
		}
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return nil, nil
		}
		return f.encode(d, rv.Elem().Interface())
	}
	switch f.Kind {
	case AutoField, ForeignKeyField, IntegerField, BigIntegerField:
		switch {
		case rv.CanInt():
			return rv.Int(), nil
		case rv.CanUint() && rv.Uint() <= math.MaxInt64:
			return int64(rv.Uint()), nil
		case rv.Kind() == reflect.String:
			if n, err := strconv.ParseInt(strings.TrimSpace(rv.String()), 10, 64); err == nil {
				return n, nil
			}
		}
	case FloatField:
		switch {
		case rv.CanFloat():
			return rv.Float(), nil
		case rv.CanInt():
			return float64(rv.Int()), nil
		case rv.Kind() == reflect.String:
			if n, err := strconv.ParseFloat(strings.TrimSpace(rv.String()), 64); err == nil {
				return n, nil
			}
		}
	case BooleanField:
		switch rv.Kind() {
		case reflect.Bool:
			return rv.Bool(), nil
		case reflect.String:
			if b, err := strconv.ParseBool(rv.String()); err == nil {
				return b, nil
			}
		}
	case CharField, TextField:
		if rv.Kind() == reflect.String {
			return rv.String(), nil
		}
	case BinaryField:
		if b, ok := v.([]byte); ok {
			if b == nil {
				b = []byte{}
			}
			return b, nil
		}
	case DateTimeField, DateField:
		switch x := v.(type) {
		case time.Time:
			return d.encodeTime(x, f.Kind), nil
		case Date:
			return d.encodeTime(x.t, f.Kind), nil
		case string:
			if t, err := parseTime(x); err == nil {
				return d.encodeTime(t, f.Kind), nil
			}
		}
	}
	return fail()
}

// assign stores a driver value, or any compatible Go value, in dst.
func (f *Field) assign(dst reflect.Value, src any) error {
	if b, ok := src.([]byte); ok && f.Kind != BinaryField {
		src = string(b)
	}
	if f.Kind == ForeignKeyField {
		set := dst.Addr().Interface().(foreignKeySetter)
		if src == nil {
			set.setFK(0, nil)
			return nil
		}
		if reflect.TypeOf(src) == dst.Type() {
			dst.Set(reflect.ValueOf(src))
			return nil
		}
		if r, ok := src.(Record); ok && reflect.TypeOf(src).Elem() == f.related {
			set.setFK(r.PK(), src)
			return nil
		}
		id, err := f.encode(SQLite, src)
		if err != nil {
			return err
		}
		n, _ := id.(int64)
		set.setFK(n, nil)
		return nil
	}
	if src == nil {
		dst.SetZero()
		return nil
	}
	if reflect.TypeOf(src) == dst.Type() {
		dst.Set(reflect.ValueOf(src))
		return nil
	}
	if f.pointer {
		p := reflect.New(f.Type)
		if err := f.assignScalar(p.Elem(), src); err != nil {
			return err
		}
		dst.Set(p)
		return nil
	}
	return f.assignScalar(dst, src)
}

func (f *Field) assignScalar(dst reflect.Value, src any) error {
	fail := func() error { return fmt.Errorf("orm: cannot store %#v in field %q (%s)", src, f.Name, dst.Type()) }
	if f.Kind == JSONField {
		if s, ok := src.(string); ok {
			return json.Unmarshal([]byte(s), dst.Addr().Interface())
		}
		b, err := json.Marshal(src)
		if err != nil {
			return err
		}
		return json.Unmarshal(b, dst.Addr().Interface())
	}
	rv := reflect.ValueOf(src)
	if rv.Type() == dst.Type() {
		dst.Set(rv)
		return nil
	}
	s, isString := src.(string)
	switch {
	case dst.Type() == timeType || dst.Type() == dateType:
		t, ok := src.(time.Time)
		if !ok {
			if !isString {
				return fail()
			}
			var err error
			if t, err = parseTime(s); err != nil {
				return err
			}
		}
		if dst.Type() == dateType {
			dst.Set(reflect.ValueOf(DateOf(t)))
		} else {
			dst.Set(reflect.ValueOf(t))
		}
	case dst.Kind() == reflect.String && rv.Kind() == reflect.String:
		dst.SetString(rv.String())
	case dst.Kind() == reflect.Bool:
		switch {
		case rv.Kind() == reflect.Bool:
			dst.SetBool(rv.Bool())
		case rv.CanInt():
			dst.SetBool(rv.Int() != 0)
		case isString:
			b, err := strconv.ParseBool(s)
			if err != nil {
				return fail()
			}
			dst.SetBool(b)
		default:
			return fail()
		}
	case dst.CanInt() || dst.CanUint():
		var n int64
		switch {
		case rv.CanInt():
			n = rv.Int()
		case rv.CanFloat() && rv.Float() == math.Trunc(rv.Float()):
			n = int64(rv.Float())
		case isString:
			var err error
			if n, err = strconv.ParseInt(strings.TrimSpace(s), 10, 64); err != nil {
				return fail()
			}
		default:
			return fail()
		}
		if dst.CanInt() {
			if dst.OverflowInt(n) {
				return fail()
			}
			dst.SetInt(n)
		} else {
			if n < 0 || dst.OverflowUint(uint64(n)) {
				return fail()
			}
			dst.SetUint(uint64(n))
		}
	case dst.CanFloat():
		switch {
		case rv.CanFloat():
			dst.SetFloat(rv.Float())
		case rv.CanInt():
			dst.SetFloat(float64(rv.Int()))
		case isString:
			n, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
			if err != nil {
				return fail()
			}
			dst.SetFloat(n)
		default:
			return fail()
		}
	default:
		return fail()
	}
	return nil
}
