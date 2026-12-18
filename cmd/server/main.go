package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"rukibooru/internal/config"
	"rukibooru/internal/store"
	"rukibooru/internal/thumbs"
	"rukibooru/internal/web"
)

func main() {
	prewarm := flag.Bool("prewarm-thumbs", false, "batch-generate thumbnails from media-root into thumb-out and exit (no DB required)")
	mediaRootFlag := flag.String("media-root", "", "override MEDIA_ROOT (used with --prewarm-thumbs)")
	thumbOutFlag := flag.String("thumb-out", "", "output directory for --prewarm-thumbs (defaults to THUMB_ROOT)")
	thumbWidthFlag := flag.Int("thumb-width", 480, "thumbnail width in pixels for --prewarm-thumbs")
	thumbQualityFlag := flag.Int("thumb-quality", 82, "JPEG thumbnail quality (30-95) for --prewarm-thumbs")
	workersFlag := flag.Int("workers", 0, "worker concurrency for --prewarm-thumbs (defaults to NumCPU)")
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *prewarm {
		runPrewarm(ctx, logger, *mediaRootFlag, *thumbOutFlag, *thumbWidthFlag, *thumbQualityFlag, *workersFlag)
		return
	}

	cfg, err := config.Load()
	if err != nil {
		logger.Error("configuration error", "err", err)
		os.Exit(1)
	}

	poolCfg, err := pgxpool.ParseConfig(cfg.DatabaseURL)
	if err != nil {
		logger.Error("invalid DATABASE_URL", "err", err)
		os.Exit(1)
	}
	poolCfg.MaxConns = cfg.DBMaxConns

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		logger.Error("database pool initialization failed", "err", err)
		os.Exit(1)
	}
	defer pool.Close()

	thumbSvc, err := thumbs.NewService(thumbs.Options{
		MediaRoot:        cfg.MediaRoot,
		ThumbRoot:        cfg.ThumbRoot,
		CacheDir:         cfg.ThumbCacheDir,
		Width:            cfg.ThumbWidth,
		Quality:          cfg.ThumbQuality,
		MaxWorkers:       cfg.ThumbMaxWorkers,
		MaxPixels:        cfg.ThumbMaxPixels,
		MaxSourceBytes:   cfg.ThumbMaxSourceBytes,
		GenerateOnDemand: cfg.ThumbGenerateOnDemand,
		Logger:           logger,
	})
	if err != nil {
		logger.Error("thumbnail service initialization failed", "err", err)
		os.Exit(1)
	}

	repo := store.NewPostgresStore(pool)
	app, err := web.NewServer(cfg, repo, thumbSvc, logger)
	if err != nil {
		logger.Error("web server initialization failed", "err", err)
		os.Exit(1)
	}

	httpSrv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           app.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       cfg.ReadTimeout,
		WriteTimeout:      cfg.WriteTimeout,
		IdleTimeout:       cfg.IdleTimeout,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("server starting",
			"site", cfg.SiteName,
			"port", cfg.Port,
			"media_root", cfg.MediaRoot,
			"thumb_root", cfg.ThumbRoot,
			"thumb_cache_dir", cfg.ThumbCacheDir,
			"thumb_on_demand", cfg.ThumbGenerateOnDemand,
		)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		if err != nil {
			logger.Error("http server failed", "err", err)
			os.Exit(1)
		}
	case <-ctx.Done():
		logger.Info("shutdown signal received")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := httpSrv.Shutdown(shutdownCtx); err != nil {
			logger.Error("graceful shutdown failed", "err", err)
			os.Exit(1)
		}
		logger.Info("server stopped cleanly")
	}
}

func runPrewarm(ctx context.Context, logger *slog.Logger, mediaRoot, thumbOut string, width, quality, workers int) {
	if mediaRoot == "" {
		mediaRoot = os.Getenv("MEDIA_ROOT")
	}
	if mediaRoot == "" {
		mediaRoot = "/media/tagged"
	}
	if thumbOut == "" {
		thumbOut = os.Getenv("THUMB_ROOT")
	}
	if thumbOut == "" {
		thumbOut = "/media/thumbs"
	}
	if workers <= 0 {
		workers = runtime.NumCPU()
	}

	svc, err := thumbs.NewService(thumbs.Options{
		MediaRoot:        mediaRoot,
		ThumbRoot:        thumbOut,
		Width:            width,
		Quality:          quality,
		MaxWorkers:       workers,
		GenerateOnDemand: false,
		Logger:           logger,
	})
	if err != nil {
		logger.Error("prewarm init failed", "err", err)
		os.Exit(1)
	}

	start := time.Now()
	logger.Info("starting thumbnail prewarm", "media_root", mediaRoot, "thumb_out", thumbOut, "width", width, "workers", workers)
	stats, err := svc.Prewarm(ctx, thumbOut)
	if err != nil && !errors.Is(err, context.Canceled) {
		logger.Error("prewarm failed", "err", err)
		os.Exit(1)
	}
	logger.Info("thumbnail prewarm finished",
		"scanned", stats.Scanned,
		"generated", stats.Generated,
		"skipped", stats.Skipped,
		"failed", stats.Failed,
		"duration", time.Since(start).Round(time.Millisecond).String(),
	)
}
