package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/sergeybataev/wilma-hub/internal/store/sqlstore"
)

// Open opens a PostgreSQL database backed by pgx/v5/stdlib with a live LISTEN/NOTIFY config watcher.
func Open(ctx context.Context, dsn string) (*sqlstore.DBStore, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, fmt.Errorf("open postgres: %w", err)
	}
	db.SetMaxOpenConns(16)
	db.SetMaxIdleConns(4)
	db.SetConnMaxLifetime(30 * time.Minute)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}

	watcher := func(wctx context.Context) (<-chan struct{}, func(), error) {
		ch := make(chan struct{}, 4)
		listenCtx, cancel := context.WithCancel(wctx)
		go func() {
			defer close(ch)
			backoff := time.Second
			for {
				if listenCtx.Err() != nil {
					return
				}
				conn, err := pgx.Connect(listenCtx, dsn)
				if err != nil {
					select {
					case <-listenCtx.Done():
						return
					case <-time.After(backoff):
						if backoff < 30*time.Second {
							backoff *= 2
						}
					}
					continue
				}
				backoff = time.Second
				if _, err := conn.Exec(listenCtx, "LISTEN wilma_config_changed"); err != nil {
					_ = conn.Close(context.Background())
					continue
				}
				for {
					_, err := conn.WaitForNotification(listenCtx)
					if err != nil {
						_ = conn.Close(context.Background())
						break
					}
					select {
					case ch <- struct{}{}:
					default:
					}
				}
			}
		}()
		return ch, cancel, nil
	}

	return sqlstore.New(db, sqlstore.DialectPostgres, watcher), nil
}
