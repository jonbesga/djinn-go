// Package postgres opens PostgreSQL databases.
package postgres

import (
	"database/sql"

	"djinn/orm"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// Open connects using a URL such as postgres://user:pass@host/name.
func Open(dsn string) (*orm.DB, error) {
	pool, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(); err != nil {
		pool.Close()
		return nil, err
	}
	return orm.NewDB(pool, orm.Postgres), nil
}
