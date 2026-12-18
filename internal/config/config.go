package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

var hexColorRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// Config holds all runtime, storage, thumbnail, and white-label branding settings.
type Config struct {
	// HTTP server
	Port         string
	ReadTimeout  time.Duration
	WriteTimeout time.Duration
	IdleTimeout  time.Duration

	// Database
	DatabaseURL string
	DBMaxConns  int32

	// Media & thumbnail storage
	MediaRoot     string
	ThumbRoot     string
	ThumbCacheDir string

	// Thumbnail generation
	ThumbWidth            int
	ThumbQuality          int
	ThumbMaxWorkers       int
	ThumbMaxPixels        int64
	ThumbMaxSourceBytes   int64
	ThumbGenerateOnDemand bool

	// White-label / "booru in a box" branding
	SiteName     string
	SiteTagline  string
	SiteBadge    string
	SiteAccent   string
	PostsPerPage int
}

// Load reads configuration from environment variables with production-safe defaults.
func Load() (Config, error) {
	defaultWorkers := runtime.NumCPU()
	if defaultWorkers > 4 {
		defaultWorkers = 4
	}
	if defaultWorkers < 1 {
		defaultWorkers = 1
	}

	accent := envString("SITE_ACCENT", "#3b82f6")
	if !hexColorRe.MatchString(accent) {
		accent = "#3b82f6"
	}

	postsPerPage := clampInt(envInt("POSTS_PER_PAGE", 24), 1, 100)
	thumbWidth := clampInt(envInt("THUMB_WIDTH", 480), 64, 1920)
	thumbQuality := clampInt(envInt("THUMB_QUALITY", 82), 30, 95)
	thumbWorkers := clampInt(envInt("THUMB_MAX_WORKERS", defaultWorkers), 1, 32)
	thumbMaxPixels := envInt64("THUMB_MAX_PIXELS", 64_000_000) // 64 MP decompression bomb guard
	if thumbMaxPixels < 1_000_000 {
		thumbMaxPixels = 1_000_000
	}
	thumbMaxSourceBytes := envInt64("THUMB_MAX_SOURCE_BYTES", 50*1024*1024) // 50 MiB
	if thumbMaxSourceBytes < 1024*1024 {
		thumbMaxSourceBytes = 1024 * 1024
	}

	cfg := Config{
		Port:                  envString("PORT", "8080"),
		ReadTimeout:           envDuration("READ_TIMEOUT", 10*time.Second),
		WriteTimeout:          envDuration("WRITE_TIMEOUT", 30*time.Second),
		IdleTimeout:           envDuration("IDLE_TIMEOUT", 60*time.Second),
		DatabaseURL:           strings.TrimSpace(os.Getenv("DATABASE_URL")),
		DBMaxConns:            int32(clampInt(envInt("DB_MAX_CONNS", 16), 1, 100)),
		MediaRoot:             filepath.Clean(envString("MEDIA_ROOT", "/media/tagged")),
		ThumbRoot:             cleanOptionalPath(envString("THUMB_ROOT", "/media/thumbs")),
		ThumbCacheDir:         cleanOptionalPath(envString("THUMB_CACHE_DIR", "/var/cache/rukibooru/thumbs")),
		ThumbWidth:            thumbWidth,
		ThumbQuality:          thumbQuality,
		ThumbMaxWorkers:       thumbWorkers,
		ThumbMaxPixels:        thumbMaxPixels,
		ThumbMaxSourceBytes:   thumbMaxSourceBytes,
		ThumbGenerateOnDemand: envBool("THUMB_GENERATE_ON_DEMAND", true),
		SiteName:              envString("SITE_NAME", "Rukibooru"),
		SiteTagline:           strings.TrimSpace(os.Getenv("SITE_TAGLINE")),
		SiteBadge:             strings.TrimSpace(os.Getenv("SITE_BADGE")),
		SiteAccent:            accent,
		PostsPerPage:          postsPerPage,
	}

	if cfg.DatabaseURL == "" {
		return Config{}, fmt.Errorf("DATABASE_URL is required")
	}

	return cfg, nil
}

func envString(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return fallback
}

func envInt(key string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}

func envInt64(key string, fallback int64) int64 {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return fallback
	}
	return n
}

func envBool(key string, fallback bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return fallback
	}
	return b
}

func envDuration(key string, fallback time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return fallback
	}
	return d
}

func cleanOptionalPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	return filepath.Clean(p)
}

func clampInt(v, minVal, maxVal int) int {
	if v < minVal {
		return minVal
	}
	if v > maxVal {
		return maxVal
	}
	return v
}
