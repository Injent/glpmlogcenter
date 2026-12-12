package diagnostics

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	_ "github.com/mattn/go-sqlite3"
)

//go:embed schema.sql
var schema string

type Store struct {
	db       *sql.DB
	postgres bool
}

type queries interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type querySet struct {
	conn     queries
	postgres bool
}

func OpenStore(ctx context.Context, databaseURL, sqlitePath string) (*Store, error) {
	driver := "pgx"
	dsn := databaseURL
	postgres := databaseURL != ""
	if !postgres {
		driver = "sqlite3"
		file := url.URL{Scheme: "file", Path: sqlitePath}
		dsn = file.String() + "?_busy_timeout=10000&_foreign_keys=on&_journal_mode=WAL&_synchronous=FULL&_txlock=immediate"
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		return nil, err
	}
	if !postgres {
		db.SetMaxOpenConns(1)
	} else {
		db.SetMaxOpenConns(16)
		db.SetMaxIdleConns(4)
	}
	s := &Store{db: db, postgres: postgres}
	err = s.write(ctx, "schema", func(q querySet) error {
		if err := createTables(ctx, q); err != nil {
			return err
		}
		if err := migrateTracking(ctx, q); err != nil {
			return err
		}
		if err := migrateMappings(ctx, q); err != nil {
			return err
		}
		_, err := q.exec(ctx, `UPDATE tracked_users SET expires_at = 0 WHERE stopped_at IS NULL AND expires_at > ?`, time.Now().UnixNano())
		return err
	})
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("initialize storage: %w", err)
	}
	return s, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) read() querySet {
	return querySet{s.db, s.postgres}
}

func (s *Store) write(ctx context.Context, lock string, fn func(querySet) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := querySet{tx, s.postgres}
	if s.postgres && lock != "" {
		if _, err := q.exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended(?, 0))", lock); err != nil {
			return err
		}
	}
	if err := fn(q); err != nil {
		return err
	}
	return tx.Commit()
}

func (q querySet) sql(statement string) string {
	if !q.postgres {
		return statement
	}
	var result strings.Builder
	index := 0
	for _, char := range statement {
		if char == '?' {
			index++
			result.WriteByte('$')
			result.WriteString(strconv.Itoa(index))
		} else {
			result.WriteRune(char)
		}
	}
	return result.String()
}

func (q querySet) exec(ctx context.Context, statement string, args ...any) (sql.Result, error) {
	return q.conn.ExecContext(ctx, q.sql(statement), args...)
}

func (q querySet) rows(ctx context.Context, statement string, args ...any) (*sql.Rows, error) {
	return q.conn.QueryContext(ctx, q.sql(statement), args...)
}

func (q querySet) row(ctx context.Context, statement string, args ...any) *sql.Row {
	return q.conn.QueryRowContext(ctx, q.sql(statement), args...)
}

type scanner interface {
	Scan(...any) error
}

func createTables(ctx context.Context, q querySet) error {
	ddl := schema
	if q.postgres {
		ddl = strings.ReplaceAll(ddl, " BLOB", " BYTEA")
	}
	for _, statement := range strings.Split(ddl, ";") {
		if strings.TrimSpace(statement) == "" {
			continue
		}
		if _, err := q.exec(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}
