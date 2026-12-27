// Package sqlite opens SQLite databases using a driver that needs no cgo.
package sqlite

import (
	"database/sql"
	"net/url"

	"djinn/orm"

	_ "modernc.org/sqlite"
)

// Open opens (creating if needed) the database file at path. ":memory:" gives
// a private in-memory database limited to one connection.
func Open(path string) (*orm.DB, error) {
	q := url.Values{"_txlock": {"immediate"}, "_pragma": {"foreign_keys(1)", "busy_timeout(5000)"}}
	if path != ":memory:" {
		q.Add("_pragma", "journal_mode(WAL)")
	}
	pool, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Opaque: url.PathEscape(path), RawQuery: q.Encode()}).String())
	if err != nil {
		return nil, err
	}
	if path == ":memory:" {
		pool.SetMaxOpenConns(1)
	}
	if err := pool.Ping(); err != nil {
		pool.Close()
		return nil, err
	}
	return orm.NewDB(pool, orm.SQLite), nil
}
