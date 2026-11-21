package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"pgaio/server"
	"pgaio/service"

	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	log.SetFlags(log.Ldate | log.Ltime | log.Lshortfile)
	log.Println("🚀 Starting PGAIO Backend...")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// PostgreSQL connection
	dbURL := getEnv("DATABASE_URL", "")
	poolConfig, err := pgxpool.ParseConfig(dbURL)
	if err != nil {
		log.Fatalf("failed to parse database URL: %v", err)
	}
	if dbURL == "" {
		port, err := strconv.ParseUint(getEnv("PGPORT", "5432"), 10, 16)
		if err != nil || port == 0 {
			log.Fatal("PGPORT must be an integer between 1 and 65535")
		}
		poolConfig.ConnConfig.Host = getEnv("PGHOST", "/tmp")
		poolConfig.ConnConfig.Port = uint16(port)
		poolConfig.ConnConfig.User = getEnv("POSTGRES_USER", getEnv("POSTGRESQL_USERNAME", "postgres"))
		poolConfig.ConnConfig.Password = getEnv("POSTGRES_PASSWORD", getEnv("POSTGRESQL_PASSWORD", ""))
		poolConfig.ConnConfig.Database = getEnv("POSTGRES_DB", getEnv("POSTGRESQL_DATABASE", getEnv("POSTGRES_USER", "postgres")))
		poolConfig.ConnConfig.TLSConfig = nil
		poolConfig.ConnConfig.Fallbacks = nil
	}
	poolConfig.MaxConns = 5
	poolConfig.MinConns = 1

	// Retry connection to wait for PostgreSQL to start
	var pool *pgxpool.Pool
	for i := 0; i < 30; i++ {
		pool, err = pgxpool.NewWithConfig(ctx, poolConfig)
		if err == nil {
			if err = pool.Ping(ctx); err == nil {
				break
			}
			pool.Close()
		}
		log.Printf("waiting for PostgreSQL... (%d/30)", i+1)
		time.Sleep(2 * time.Second)
	}
	if err != nil {
		log.Fatalf("failed to connect to PostgreSQL after 30 retries: %v", err)
	}
	defer pool.Close()
	log.Println("✅ Connected to PostgreSQL")

	// Pool manager for multi-database support
	configStore := service.NewConfigStore()
	poolMgr := service.NewPoolManager(pool, configStore)
	defer poolMgr.Close()
	jobs := service.NewJobStore()
	plans := service.NewPlanStore()

	// Services
	monitor := service.NewMonitor(pool)
	walg := service.NewWalG(getEnv("PGDATA", "/bitnami/postgresql/data"), jobs, configStore)

	// S3 client (optional)
	var s3Client *service.S3Client
	s3Prefix := getEnv("WALG_S3_PREFIX", "")
	if s3Prefix != "" {
		bucket, _ := service.ParseWalgS3Prefix(s3Prefix)
		endpoint := getEnv("AWS_ENDPOINT", getEnv("AWS_S3_ENDPOINT", ""))
		accessKey := getEnv("AWS_ACCESS_KEY_ID", "")
		secretKey := getEnv("AWS_SECRET_ACCESS_KEY", "")
		region := getEnv("AWS_REGION", getEnv("AWS_DEFAULT_REGION", "us-east-1"))
		useSSL := getEnv("AWS_USE_SSL", "false") == "true"

		s3Client, err = service.NewS3Client(endpoint, accessKey, secretKey, bucket, region, useSSL)
		if err != nil {
			log.Printf("⚠️  S3 client init failed (S3 features disabled): %v", err)
		} else {
			log.Printf("✅ S3 connected (bucket: %s)", bucket)
		}
	} else {
		log.Println("ℹ️  S3 not configured (WALG_S3_PREFIX not set)")
	}

	// PgBouncer admin (optional)
	var pgbouncer *service.PgBouncer
	pgbAddr := getEnv("PGBOUNCER_ADMIN_ADDR", "127.0.0.1:6432")
	pgbUser := getEnv("PGBOUNCER_ADMIN_USER", "pgbouncer")
	pgbPass := getEnv("POSTGRES_PASSWORD", getEnv("POSTGRESQL_PASSWORD", "postgres"))
	pgbouncer = service.NewPgBouncer(pgbAddr, pgbUser, pgbPass)
	log.Printf("✅ PgBouncer admin configured (%s)", pgbAddr)

	// Log file path
	logPath := getEnv("PG_LOG_PATH", "/var/log/postgresql/postgresql.log")
	log.Printf("✅ Log file: %s", logPath)

	// Dashboard password authentication
	authSvc, err := service.NewPasswordAuth()
	if err != nil {
		log.Fatalf("failed to initialize dashboard authentication: %v", err)
	}

	// Backup scheduler
	scheduler := service.NewScheduler(walg, configStore)

	// Alerter (health checks + Telegram)
	alerter := service.NewAlerter(configStore, monitor, walg)

	// HTTP Server
	srv := server.New(monitor, walg, s3Client, pgbouncer, logPath, pool, poolMgr, jobs, plans, authSvc, configStore, scheduler, alerter)
	addr := ":" + getEnv("PGAIO_PORT", "8080")
	httpServer := &http.Server{
		Addr:         addr,
		Handler:      srv,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 60 * time.Second,
		IdleTimeout:  120 * time.Second,
	}

	// Graceful shutdown
	go func() {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		<-sigCh
		log.Println("🛑 Shutting down...")
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shutCancel()
		httpServer.Shutdown(shutCtx)
	}()

	log.Printf("🌐 PGAIO Web UI listening on %s", addr)
	if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("server error: %v", err)
	}
}

func getEnv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
