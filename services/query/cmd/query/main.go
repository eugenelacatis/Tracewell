// query-svc serves the read and tenancy API the dashboard uses.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/eugenelacatis/tracewell/services/query/internal/api"
	"github.com/eugenelacatis/tracewell/services/query/internal/auth"
	"github.com/eugenelacatis/tracewell/services/query/internal/cache"
	"github.com/eugenelacatis/tracewell/services/query/internal/prom"
	"github.com/eugenelacatis/tracewell/services/query/internal/store"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(logger); err != nil {
		logger.Error("query-svc exited", "err", err)
		os.Exit(1)
	}
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func run(logger *slog.Logger) error {
	addr := env("QUERY_HTTP_ADDR", ":8082")
	chDSN := env("QUERY_CLICKHOUSE_DSN", "clickhouse://tracewell:tracewell@localhost:9000/tracewell")
	pgDSN := env("QUERY_POSTGRES_DSN", "postgres://tracewell:tracewell@localhost:5432/tracewell?sslmode=disable")
	redisAddr := env("QUERY_REDIS_ADDR", "localhost:6379")
	promURL := os.Getenv("QUERY_PROMETHEUS_URL")

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	ch, err := store.OpenClickHouse(chDSN)
	if err != nil {
		return err
	}
	defer ch.Close()

	pg, err := pgxpool.New(ctx, pgDSN)
	if err != nil {
		return err
	}
	defer pg.Close()

	rdb := redis.NewClient(&redis.Options{
		Addr:         redisAddr,
		DialTimeout:  2 * time.Second,
		ReadTimeout:  2 * time.Second,
		WriteTimeout: 2 * time.Second,
	})
	defer rdb.Close()

	var promClient api.MetricsClient
	if promURL != "" {
		promClient = prom.NewClient(promURL, logger)
	}

	srv := &api.Server{
		Store:    ch,
		Meta:     store.Postgres{Pool: pg},
		Keys:     auth.NewCache(auth.Postgres{Pool: pg}, 60*time.Second),
		Sessions: &auth.RedisSessions{Client: rdb},
		Cache:    cache.RedisStore{Client: rdb},
		Prom:     promClient,
		Ready: map[string]api.Pinger{
			"clickhouse": ch.Ping,
			"postgres":   pg.Ping,
			"redis":      func(ctx context.Context) error { return rdb.Ping(ctx).Err() },
		},
		Logger: logger,
	}
	httpSrv := &http.Server{Addr: addr, Handler: srv.Handler(), ReadHeaderTimeout: 5 * time.Second}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("query-svc listening", "addr", addr)
		errCh <- httpSrv.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	logger.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
