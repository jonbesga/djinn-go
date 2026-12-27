package orm

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"reflect"
	"strings"
)

func newRecord(m *Meta) Record { return reflect.New(m.Type).Interface().(Record) }

// native converts a driver value to the field's Go type; foreign keys become
// their int64 key.
func (f *Field) native(v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	if f.Kind == ForeignKeyField {
		return v, nil
	}
	dst := reflect.New(f.Type).Elem()
	if b, ok := v.([]byte); ok && f.Kind != BinaryField {
		v = string(b)
	}
	err := f.assignScalar(dst, v)
	return dst.Interface(), err
}

// QuerySet is a lazy, immutable, typed query. Nothing touches the database
// until a method taking a context is called.
type QuerySet[T any] struct{ q Query }

// Objects starts a query over every row of model T.
func Objects[T any](db *DB) QuerySet[T] {
	meta, err := metaOf(reflect.TypeFor[T]())
	if err != nil {
		q := NewQuery(db, &Meta{Name: reflect.TypeFor[T]().Name(), Type: reflect.TypeFor[T]()})
		q.err = err
		return QuerySet[T]{q}
	}
	return QuerySet[T]{NewQuery(db, meta)}
}

// New returns a *T with the defaults from its struct tags applied. T must be
// registered.
func New[T any]() *T {
	meta, err := metaOf(reflect.TypeFor[T]())
	if err != nil {
		panic(err)
	}
	return meta.New().(*T)
}

// Untyped returns the underlying Query.
func (s QuerySet[T]) Untyped() Query { return s.q }

// Filter keeps rows matching every condition.
func (s QuerySet[T]) Filter(conds ...Cond) QuerySet[T] { return QuerySet[T]{s.q.Filter(conds...)} }

// Exclude drops rows matching every condition.
func (s QuerySet[T]) Exclude(conds ...Cond) QuerySet[T] { return QuerySet[T]{s.q.Exclude(conds...)} }

// OrderBy replaces the ordering; prefix with "-" to reverse, "?" is random.
func (s QuerySet[T]) OrderBy(f ...string) QuerySet[T] { return QuerySet[T]{s.q.OrderBy(f...)} }
func (s QuerySet[T]) Limit(n int) QuerySet[T]         { return QuerySet[T]{s.q.Limit(n)} }
func (s QuerySet[T]) Offset(n int) QuerySet[T]        { return QuerySet[T]{s.q.Offset(n)} }
func (s QuerySet[T]) Distinct() QuerySet[T]           { return QuerySet[T]{s.q.Distinct()} }

// SelectRelated loads foreign keys, by path, in the same query.
func (s QuerySet[T]) SelectRelated(paths ...string) QuerySet[T] {
	return QuerySet[T]{s.q.SelectRelated(paths...)}
}

// SQL returns the statement and arguments, for debugging.
func (s QuerySet[T]) SQL() (string, []any, error) {
	if s.q.err != nil {
		return "", nil, s.q.err
	}
	return s.q.SQL()
}

func one[T any](obj any, err error) (*T, error) {
	if err != nil {
		return nil, err
	}
	return obj.(*T), nil
}

// All runs the query. The result is never nil when err is nil.
func (s QuerySet[T]) All(ctx context.Context) ([]*T, error) {
	out := []*T{}
	for obj, err := range s.Iter(ctx) {
		if err != nil {
			return nil, err
		}
		out = append(out, obj)
	}
	return out, nil
}

// Iter streams results without holding them all in memory. It occupies a
// connection until the loop ends.
func (s QuerySet[T]) Iter(ctx context.Context) iter.Seq2[*T, error] {
	return func(yield func(*T, error) bool) {
		if s.q.err != nil {
			yield(nil, s.q.err)
			return
		}
		for obj, err := range s.q.Iter(ctx) {
			if !yield(one[T](obj, err)) {
				return
			}
		}
	}
}

// Get returns the single match, ErrDoesNotExist or ErrMultipleObjects.
func (s QuerySet[T]) Get(ctx context.Context, conds ...Cond) (*T, error) {
	if s.q.err != nil {
		return nil, s.q.err
	}
	return one[T](s.q.Get(ctx, conds...))
}

// First returns the first match or ErrDoesNotExist.
func (s QuerySet[T]) First(ctx context.Context) (*T, error) {
	if s.q.err != nil {
		return nil, s.q.err
	}
	return one[T](s.q.First(ctx))
}

// Last returns the last match or ErrDoesNotExist.
func (s QuerySet[T]) Last(ctx context.Context) (*T, error) {
	if s.q.err != nil {
		return nil, s.q.err
	}
	return one[T](s.q.Last(ctx))
}

func (s QuerySet[T]) Count(ctx context.Context) (int, error)   { return s.q.Count(ctx) }
func (s QuerySet[T]) Exists(ctx context.Context) (bool, error) { return s.q.Exists(ctx) }

// Update changes matching rows in one statement and returns how many.
func (s QuerySet[T]) Update(ctx context.Context, v Values) (int64, error) { return s.q.Update(ctx, v) }

// Delete removes matching rows in one statement and returns how many.
func (s QuerySet[T]) Delete(ctx context.Context) (int64, error) { return s.q.Delete(ctx) }

// Values returns only the named fields, as maps.
func (s QuerySet[T]) Values(ctx context.Context, fields ...string) ([]map[string]any, error) {
	return s.q.Values(ctx, fields...)
}

// Aggregate computes Sum, Avg, Min and Max over the matching rows.
func (s QuerySet[T]) Aggregate(ctx context.Context, aggs ...Aggregate) (map[string]any, error) {
	return s.q.Aggregate(ctx, aggs...)
}

// Create inserts objects in one transaction.
func (s QuerySet[T]) Create(ctx context.Context, objs ...*T) error {
	if len(objs) == 1 {
		return s.q.db.Save(ctx, objs[0])
	}
	return s.q.db.Atomic(ctx, func(tx *DB) error {
		for _, o := range objs {
			if err := tx.Save(ctx, o); err != nil {
				return err
			}
		}
		return nil
	})
}

// GetOrCreate returns the row matching lookup, or creates it from lookup's
// exact values plus whatever init sets. The bool reports whether it was
// created.
func (s QuerySet[T]) GetOrCreate(ctx context.Context, lookup Q, init func(*T)) (*T, bool, error) {
	obj, err := s.Get(ctx, lookup)
	if !errors.Is(err, ErrDoesNotExist) {
		return obj, false, err
	}
	obj = s.q.meta.New().(*T)
	for name, v := range lookup {
		if strings.Contains(name, "__") {
			continue
		}
		f := s.q.meta.Field(name)
		if err := f.Set(obj, v); err != nil {
			return nil, false, fmt.Errorf("orm: GetOrCreate: %w", err)
		}
	}
	if init != nil {
		init(obj)
	}
	// Atomic keeps a surrounding transaction usable if the insert loses a race.
	err = s.q.db.Atomic(ctx, func(tx *DB) error { return tx.Save(ctx, obj) })
	if IsUniqueViolation(err) {
		if other, gerr := s.Get(ctx, lookup); gerr == nil {
			return other, false, nil
		}
	}
	if err != nil {
		return nil, false, err
	}
	return obj, true, nil
}
