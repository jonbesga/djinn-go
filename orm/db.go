package orm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"
)

// DB is a database handle. Inside Atomic it is bound to a transaction, so pass
// the handle you were given rather than keeping one in a global.
type DB struct {
	pool    *sql.DB
	conn    *sql.Conn
	tx      *sql.Tx
	depth   int
	dialect Dialect

	// OnQuery, if set, is called after every statement.
	OnQuery func(query string, args []any, took time.Duration, err error)
}

// NewDB wraps an open connection pool. Most programs use sqlite.Open or
// postgres.Open instead.
func NewDB(pool *sql.DB, d Dialect) *DB { return &DB{pool: pool, dialect: d} }

func (db *DB) Dialect() Dialect { return db.dialect }

// Pool returns the underlying database/sql pool.
func (db *DB) Pool() *sql.DB { return db.pool }

func (db *DB) Close() error { return db.pool.Close() }

type executor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func (db *DB) executor() executor {
	switch {
	case db.tx != nil:
		return db.tx
	case db.conn != nil:
		return db.conn
	}
	return db.pool
}

func (db *DB) observe(query string, args []any, start time.Time, err error) {
	if db.OnQuery != nil {
		db.OnQuery(query, args, time.Since(start), err)
	}
}

// Exec runs raw SQL that returns no rows.
func (db *DB) Exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	start := time.Now()
	res, err := db.executor().ExecContext(ctx, query, args...)
	db.observe(query, args, start, err)
	return res, err
}

// Query runs raw SQL that returns rows. The caller must close them.
func (db *DB) Query(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	start := time.Now()
	rows, err := db.executor().QueryContext(ctx, query, args...)
	db.observe(query, args, start, err)
	return rows, err
}

// scanOne runs a query and scans its first row, returning sql.ErrNoRows if
// there is none.
func (db *DB) scanOne(ctx context.Context, query string, args []any, dest ...any) error {
	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return err
		}
		return sql.ErrNoRows
	}
	if err := rows.Scan(dest...); err != nil {
		return err
	}
	return rows.Close()
}

// Pinned calls fn with a handle bound to a single connection, for work that
// depends on connection state such as PRAGMAs or advisory locks.
func (db *DB) Pinned(ctx context.Context, fn func(*DB) error) error {
	if db.conn != nil || db.tx != nil {
		return fn(db)
	}
	conn, err := db.pool.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	pinned := *db
	pinned.conn = conn
	return fn(&pinned)
}

// Atomic runs fn in a transaction, committing if it returns nil and rolling
// back if it returns an error or panics. Nested calls use savepoints.
func (db *DB) Atomic(ctx context.Context, fn func(tx *DB) error) (err error) {
	inner := *db
	inner.depth++
	var commit, rollback func() error
	if db.tx == nil {
		var tx *sql.Tx
		if db.conn != nil {
			tx, err = db.conn.BeginTx(ctx, nil)
		} else {
			tx, err = db.pool.BeginTx(ctx, nil)
		}
		if err != nil {
			return err
		}
		inner.tx, commit, rollback = tx, tx.Commit, tx.Rollback
	} else {
		sp := fmt.Sprintf("djinn_sp_%d", db.depth)
		if _, err := db.Exec(ctx, "SAVEPOINT "+sp); err != nil {
			return err
		}
		commit = func() error { _, err := db.Exec(ctx, "RELEASE SAVEPOINT "+sp); return err }
		rollback = func() error {
			_, err := db.Exec(ctx, "ROLLBACK TO SAVEPOINT "+sp)
			return errors.Join(err, commit())
		}
	}
	done := false
	defer func() {
		if !done { // fn panicked
			_ = rollback()
		}
	}()
	err = fn(&inner)
	done = true
	if err != nil {
		if rerr := rollback(); rerr != nil && !errors.Is(rerr, sql.ErrTxDone) {
			return errors.Join(err, rerr)
		}
		return err
	}
	return commit()
}

func modelOf(obj any) (*Meta, Record, error) {
	rec, ok := obj.(Record)
	if !ok || reflect.ValueOf(obj).IsNil() {
		return nil, nil, fmt.Errorf("orm: want a non-nil pointer to a model, got %T", obj)
	}
	meta, err := MetaFor(obj)
	return meta, rec, err
}

// Save inserts obj if it has no primary key and updates it otherwise. Naming
// fields limits an update to those columns.
func (db *DB) Save(ctx context.Context, obj any, fields ...string) error {
	meta, rec, err := modelOf(obj)
	if err != nil {
		return err
	}
	if rec.PK() == 0 {
		if len(fields) > 0 {
			return fmt.Errorf("orm: cannot save selected fields of an unsaved %s", meta.Name)
		}
		return db.insert(ctx, meta, rec)
	}
	only := map[*Field]bool{}
	for _, name := range fields {
		f := meta.Field(name)
		if f == nil {
			return fmt.Errorf("orm: %s has no field %q", meta.Name, name)
		}
		only[f] = true
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	c := &compiler{d: db.dialect}
	var sets []string
	for _, f := range meta.Fields[1:] {
		if len(only) > 0 && !only[f] && !f.AutoNow {
			continue
		}
		if f.AutoNow {
			if err := f.Set(obj, now); err != nil {
				return err
			}
		}
		v, err := f.column(db.dialect, obj)
		if err != nil {
			return err
		}
		sets = append(sets, Quote(f.Col())+" = "+c.arg(v))
	}
	if len(sets) == 0 { // a model with only a primary key
		sets = []string{`"id" = "id"`}
	}
	res, err := db.Exec(ctx, fmt.Sprintf(`UPDATE %s SET %s WHERE "id" = %s`,
		Quote(meta.Table), strings.Join(sets, ", "), c.arg(rec.PK())), c.args...)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		if len(fields) > 0 {
			return ErrDoesNotExist
		}
		return db.insert(ctx, meta, rec) // explicit primary key on a new row
	}
	return nil
}

// column reads the field from obj ready to be written to the database.
func (f *Field) column(d Dialect, obj any) (any, error) {
	v, err := f.encode(d, f.Value(obj))
	if err == nil && v == nil && !f.Null {
		return nil, fmt.Errorf("orm: field %q cannot be null", f.Name)
	}
	return v, err
}

func (db *DB) insert(ctx context.Context, meta *Meta, rec Record) error {
	now := time.Now().UTC().Truncate(time.Microsecond)
	c := &compiler{d: db.dialect}
	var cols, vals []string
	for i, f := range meta.Fields {
		if i == 0 && rec.PK() == 0 {
			continue
		}
		if f.AutoNow || (f.AutoNowAdd && reflect.ValueOf(f.Value(rec)).IsZero()) {
			if err := f.Set(rec, now); err != nil {
				return err
			}
		}
		v, err := f.column(db.dialect, rec)
		if err != nil {
			return err
		}
		cols = append(cols, Quote(f.Col()))
		vals = append(vals, c.arg(v))
	}
	query := fmt.Sprintf(`INSERT INTO %s (%s) VALUES (%s) RETURNING "id"`,
		Quote(meta.Table), strings.Join(cols, ", "), strings.Join(vals, ", "))
	if len(cols) == 0 {
		query = fmt.Sprintf(`INSERT INTO %s DEFAULT VALUES RETURNING "id"`, Quote(meta.Table))
	}
	var id int64
	if err := db.scanOne(ctx, query, c.args, &id); err != nil {
		return err
	}
	rec.setPK(id)
	return nil
}

// Delete removes obj. Dependent rows follow each foreign key's on_delete rule,
// which the database enforces.
func (db *DB) Delete(ctx context.Context, obj any) error {
	meta, rec, err := modelOf(obj)
	if err != nil {
		return err
	}
	if rec.PK() == 0 {
		return fmt.Errorf("orm: cannot delete an unsaved %s", meta.Name)
	}
	if _, err := db.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE "id" = %s`,
		Quote(meta.Table), db.dialect.Placeholder(1)), rec.PK()); err != nil {
		return err
	}
	rec.setPK(0)
	return nil
}

// Refresh reloads every field of obj from the database.
func (db *DB) Refresh(ctx context.Context, obj any) error {
	meta, rec, err := modelOf(obj)
	if err != nil {
		return err
	}
	fresh, err := NewQuery(db, meta).Get(ctx, Q{"id": rec.PK()})
	if err != nil {
		return err
	}
	reflect.ValueOf(obj).Elem().Set(reflect.ValueOf(fresh).Elem())
	return nil
}

func errorHas(err error, parts ...string) bool {
	if err == nil {
		return false
	}
	for _, p := range parts {
		if strings.Contains(err.Error(), p) {
			return true
		}
	}
	return false
}

// IsUniqueViolation reports whether err came from a unique constraint.
func IsUniqueViolation(err error) bool {
	return errorHas(err, "UNIQUE constraint failed", "SQLSTATE 23505")
}

// IsForeignKeyViolation reports whether err came from a foreign key, such as
// deleting a row that is protected by on_delete=restrict.
func IsForeignKeyViolation(err error) bool {
	return errorHas(err, "FOREIGN KEY constraint failed", "SQLSTATE 23503", "SQLSTATE 23001")
}
