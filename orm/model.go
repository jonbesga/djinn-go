// Package orm is a Django-style object-relational mapper: models are plain
// structs, queries are lazy immutable QuerySets, and lookups are written with
// the familiar double-underscore syntax ("author__username__icontains").
package orm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
)

// Model must be embedded in every model struct. It supplies the primary key.
type Model struct {
	ID int64 `json:"id"`
}

// PK returns the primary key; zero means the object has not been saved.
func (m *Model) PK() int64 { return m.ID }

func (m *Model) setPK(id int64) { m.ID = id }

// Record is implemented by a pointer to any struct embedding Model.
type Record interface {
	PK() int64
	setPK(int64)
}

// ErrDoesNotExist is returned when a query expected one row and found none.
var ErrDoesNotExist = errors.New("orm: matching object does not exist")

// ErrMultipleObjects is returned by Get when more than one row matches.
var ErrMultipleObjects = errors.New("orm: get returned more than one object")

// FK is a foreign key to T. ID is always available; the object itself is only
// available after SelectRelated, Load, or assignment with Ref/Set.
type FK[T any] struct {
	ID  int64
	obj *T
}

// Ref builds a foreign key pointing at obj.
func Ref[T any](obj *T) FK[T] {
	var f FK[T]
	f.Set(obj)
	return f
}

// Set points the foreign key at obj. A nil obj clears it.
func (f *FK[T]) Set(obj *T) {
	f.ID, f.obj = 0, obj
	if obj != nil {
		f.ID = any(obj).(Record).PK()
	}
}

// Obj returns the related object if it has been loaded, otherwise nil.
func (f FK[T]) Obj() *T {
	if f.obj == nil || (f.ID != 0 && any(f.obj).(Record).PK() != f.ID) {
		return nil
	}
	return f.obj
}

// Load returns the related object, querying for it on first use. It returns
// nil without error when the foreign key is null.
func (f *FK[T]) Load(ctx context.Context, db *DB) (*T, error) {
	if o := f.Obj(); o != nil {
		return o, nil
	}
	if f.ID == 0 {
		return nil, nil
	}
	o, err := Objects[T](db).Get(ctx, Q{"id": f.ID})
	if err != nil {
		return nil, err
	}
	f.obj = o
	return o, nil
}

// MarshalJSON encodes the key, not the related object.
func (f FK[T]) MarshalJSON() ([]byte, error) {
	if id := f.fkID(); id != 0 {
		return json.Marshal(id)
	}
	return []byte("null"), nil
}

// TemplateLookup lets templates write {{ post.author.username }}. Reaching
// through a relation that was not loaded is an error rather than a hidden query.
func (f FK[T]) TemplateLookup(name string) (value any, resolved any, err error) {
	if name == "id" || name == "pk" {
		return f.fkID(), nil, nil
	}
	if o := f.Obj(); o != nil {
		return nil, o, nil
	}
	if f.fkID() == 0 {
		return nil, nil, nil
	}
	return nil, nil, fmt.Errorf("relation to %s is not loaded (reading %q); add SelectRelated to the query",
		reflect.TypeFor[T]().Name(), name)
}

// String displays the related object, or its key when it is not loaded.
func (f FK[T]) String() string {
	if o := f.Obj(); o != nil {
		return Str(o)
	}
	if id := f.fkID(); id != 0 {
		return fmt.Sprintf("%s object (%d)", reflect.TypeFor[T]().Name(), id)
	}
	return ""
}

func (f FK[T]) relatedType() reflect.Type { return reflect.TypeFor[T]() }

// fkID covers an object that was assigned before it was saved.
func (f FK[T]) fkID() int64 {
	if f.ID == 0 && f.obj != nil {
		return any(f.obj).(Record).PK()
	}
	return f.ID
}

func (f *FK[T]) setFK(id int64, obj any) {
	f.ID, f.obj = id, nil
	if obj != nil {
		f.obj = obj.(*T)
	}
}

type foreignKey interface {
	relatedType() reflect.Type
	fkID() int64
}

type foreignKeySetter interface{ setFK(id int64, obj any) }

// Str is the display string of a model instance: its String method when it has
// one, otherwise "Question object (3)".
func Str(obj any) string {
	if s, ok := obj.(fmt.Stringer); ok {
		return s.String()
	}
	rv := reflect.Indirect(reflect.ValueOf(obj))
	if rv.IsValid() && rv.CanInterface() {
		if s, ok := rv.Interface().(fmt.Stringer); ok {
			return s.String()
		}
	}
	if r, ok := obj.(Record); ok {
		return fmt.Sprintf("%s object (%d)", rv.Type().Name(), r.PK())
	}
	return fmt.Sprint(obj)
}
