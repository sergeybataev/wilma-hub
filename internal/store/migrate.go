package store

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/pressly/goose/v3"

	"github.com/sergeybataev/wilma-hub/migrations"
)

// RunMigrations executes embedded pressly/goose SQL migrations for driver ("postgres" or "sqlite").
func RunMigrations(ctx context.Context, driver string, db *sql.DB) error {
	var dialect goose.Dialect
	var subDir string
	switch driver {
	case "postgres":
		dialect = goose.DialectPostgres
		subDir = "postgres"
		goose.SetBaseFS(migrations.PostgresFS)
	case "sqlite":
		dialect = goose.DialectSQLite3
		subDir = "sqlite"
		goose.SetBaseFS(migrations.SQLiteFS)
	default:
		return fmt.Errorf("unsupported migration driver %q", driver)
	}
	if err := goose.SetDialect(string(dialect)); err != nil {
		return fmt.Errorf("goose set dialect: %w", err)
	}
	if err := goose.UpContext(ctx, db, subDir); err != nil {
		return fmt.Errorf("goose up (%s): %w", driver, err)
	}
	return nil
}
