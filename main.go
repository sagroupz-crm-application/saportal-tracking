// Tracking service: check-in/out, GPS pings, visit lifecycle, comments.
// Standalone microservice — build & host independently.
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"time"

	"tracking/config"
	"tracking/handler"
	"tracking/routes"
	"tracking/services"
)

func main() {
	cfg := config.Load("tracking")
	ctx := context.Background()

	pool, err := services.Connect(ctx, cfg.DataServiceURL, cfg.InternalToken)
	if err != nil {
		slog.Error("dataservice connect failed", "err", err)
		os.Exit(1)
	}
	defer pool.Close()

	blob, err := services.NewBlob(ctx, services.BlobConfig{
		Endpoint: cfg.BlobEndpoint, Bucket: cfg.BlobBucket, Region: cfg.BlobRegion,
		AccessKey: cfg.BlobAccessKey, SecretKey: cfg.BlobSecretKey,
	})
	if err != nil {
		slog.Error("blob client failed", "err", err)
		os.Exit(1)
	}

	jwtm := services.NewManager(cfg.JWTSecret, cfg.JWTAccessTTL, cfg.JWTRefreshTTL)
	h := &handler.Handler{DB: pool, Blob: blob}
	go h.RunBeatReminderWorker(ctx)

	srv := &http.Server{
		Addr:              cfg.Addr(),
		Handler:           routes.New(h, jwtm),
		ReadHeaderTimeout: 5 * time.Second,
	}
	slog.Info("tracking listening", "addr", cfg.Addr())
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		slog.Error("serve failed", "err", err)
		os.Exit(1)
	}
}
