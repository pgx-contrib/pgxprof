package pgxprof_test

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgx-contrib/pgxprof"
)

func ExampleNew() {
	dsn := os.Getenv("PGX_DATABASE_URL")
	if dsn == "" {
		return
	}

	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		panic(err)
	}

	config.ConnConfig.Tracer = pgxprof.New(
		pgxprof.WithExplain(true),
		pgxprof.WithAnalyze(true),
		pgxprof.WithBuffers(true),
		pgxprof.WithReporter(pgxprof.NewLoggerReporter(
			pgxprof.WithLogger(slog.Default()),
		)),
	)

	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		panic(err)
	}
	defer pool.Close()

	rows, err := pool.Query(context.Background(), "-- name: ListCustomers\nSELECT first_name, last_name FROM customer")
	if err != nil {
		panic(err)
	}
	defer rows.Close()

	type Customer struct {
		FirstName string `db:"first_name"`
		LastName  string `db:"last_name"`
	}

	for rows.Next() {
		customer, err := pgx.RowToStructByName[Customer](rows)
		if err != nil {
			panic(err)
		}
		fmt.Println(customer.FirstName)
	}
}
