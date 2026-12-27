package orm

import (
	"fmt"
	"strings"
	"time"
)

// Dialect hides the SQL differences between databases.
type Dialect interface {
	Name() string
	Placeholder(n int) string
	// ColumnType returns the SQL type for a field, without constraints.
	ColumnType(f FieldSpec) string

	encodeTime(t time.Time, k Kind) any
	like(col, op, value string) (sql string, arg any)
	datePart(col, part string, k Kind) string
}

var (
	SQLite   Dialect = sqliteDialect{}
	Postgres Dialect = postgresDialect{}
)

// Quote quotes an SQL identifier.
func Quote(ident string) string { return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"` }

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

func wrapPattern(op, value, any string) string {
	switch strings.TrimPrefix(op, "i") {
	case "contains":
		return any + value + any
	case "startswith":
		return value + any
	case "endswith":
		return any + value
	}
	return value
}

type sqliteDialect struct{}

func (sqliteDialect) Name() string           { return "sqlite" }
func (sqliteDialect) Placeholder(int) string { return "?" }

func (sqliteDialect) ColumnType(f FieldSpec) string {
	switch f.Kind {
	case AutoField:
		return "integer"
	case CharField:
		return fmt.Sprintf("varchar(%d)", f.MaxLength)
	case IntegerField, BigIntegerField, ForeignKeyField:
		return "integer"
	case BooleanField:
		return "boolean"
	case FloatField:
		return "real"
	case DateTimeField:
		return "datetime"
	case DateField:
		return "date"
	case BinaryField:
		return "blob"
	}
	return "text"
}

// Times are stored as fixed-width UTC text so they compare correctly.
func (sqliteDialect) encodeTime(t time.Time, k Kind) any {
	if k == DateField {
		return t.Format("2006-01-02")
	}
	return t.UTC().Format("2006-01-02 15:04:05.000000")
}

func (sqliteDialect) like(col, op, value string) (string, any) {
	if strings.HasPrefix(op, "i") {
		return col + ` LIKE %s ESCAPE '\'`, wrapPattern(op, escapeLike(value), "%")
	}
	// LIKE ignores case in SQLite; GLOB does not.
	value = strings.NewReplacer("[", "[[]", "*", "[*]", "?", "[?]").Replace(value)
	return col + " GLOB %s", wrapPattern(op, value, "*")
}

func (sqliteDialect) datePart(col, part string, _ Kind) string {
	return fmt.Sprintf("CAST(strftime('%s', %s) AS INTEGER)", map[string]string{"month": "%m", "day": "%d"}[part], col)
}

type postgresDialect struct{}

func (postgresDialect) Name() string             { return "postgres" }
func (postgresDialect) Placeholder(n int) string { return fmt.Sprintf("$%d", n) }

func (postgresDialect) ColumnType(f FieldSpec) string {
	switch f.Kind {
	case AutoField:
		return "bigint"
	case CharField:
		return fmt.Sprintf("varchar(%d)", f.MaxLength)
	case IntegerField:
		return "integer"
	case BigIntegerField, ForeignKeyField:
		return "bigint"
	case BooleanField:
		return "boolean"
	case FloatField:
		return "double precision"
	case DateTimeField:
		return "timestamp with time zone"
	case DateField:
		return "date"
	case BinaryField:
		return "bytea"
	case JSONField:
		return "jsonb"
	}
	return "text"
}

func (postgresDialect) encodeTime(t time.Time, k Kind) any {
	if k == DateField {
		return t.Format("2006-01-02")
	}
	return t.UTC().Truncate(time.Microsecond)
}

func (postgresDialect) like(col, op, value string) (string, any) {
	kw := " LIKE "
	if strings.HasPrefix(op, "i") {
		kw = " ILIKE "
	}
	return col + kw + `%s ESCAPE '\'`, wrapPattern(op, escapeLike(value), "%")
}

func (postgresDialect) datePart(col, part string, k Kind) string {
	if k == DateTimeField {
		col += " AT TIME ZONE 'UTC'"
	}
	return fmt.Sprintf("EXTRACT(%s FROM %s)", strings.ToUpper(part), col)
}
