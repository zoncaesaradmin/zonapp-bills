package main

import (
	"context"
	"database/sql"
	"fmt"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// Begin a database-coordinated write transaction. The lock is scoped to
// this database and serializes billing changes and recurring workers across
// app replicas, including retries.
func (s *Service) beginWrite(ctx context.Context) (*sql.Tx, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(195280, 1)"); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return tx, nil
}

// Initialize the app-owned schema during normal startup. Multiple replicas
// can start together because schema creation and writes share the lock.
func initializeStore(ctx context.Context, db *sql.DB) error {
	service := Service{db: db}
	tx, err := service.beginWrite(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, schema); err != nil {
		return err
	}
	return tx.Commit()
}

func openPostgres(ctx context.Context, dsn string) (*sql.DB, error) {
	if dsn == "" {
		return nil, fmt.Errorf("ZONAPP_DATABASE_DSN is required")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, fmt.Errorf("invalid managed billing database configuration")
	}
	db.SetMaxOpenConns(8)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("managed billing database unavailable")
	}
	return db, nil
}
