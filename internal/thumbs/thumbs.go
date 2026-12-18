package thumbs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"

	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
	"golang.org/x/sync/singleflight"
)

var (
	ErrNotFound         = errors.New("media not found")
	ErrUnsupportedMedia = errors.New("unsupported media format")
	ErrImageTooLarge    = errors.New("image exceeds safe decode limits")

	hexSHA256Re = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
	thumbExts   = []string{".webp", ".jpg", ".jpeg", ".png"}
	// Background used when flattening images with alpha transparency into JPEG.
	alphaMatte = color.RGBA{R: 15, G: 15, B: 18, A: 255}
)

type Options struct {
	MediaRoot        string
	ThumbRoot        string
	CacheDir         string
	Width            int
	Quality          int
	MaxWorkers       int
	MaxPixels        int64
	MaxSourceBytes   int64
	GenerateOnDemand bool
	Logger           *slog.Logger
}

type Result struct {
	Path        string
	ContentType string
	ETag        string
	Source      string // "pregenerated", "cache", "generated", "original"
}

// Service resolves thumbnails using an industry-standard tiered pipeline:
//  1. Pre-generated thumbnail in ThumbRoot (e.g. written by Win11/WSL2 worker or batch CLI)
//  2. Local SSD disk cache in CacheDir (avoids repeat network-drive I/O)
//  3. Bounded, singleflight-deduplicated on-demand resizing with decompression bomb guards
//  4. Safe fallback to original media file if resizing is disabled or unsupported (e.g. video)
type Service struct {
	mediaRoot        string
	thumbRoot        string
	cacheDir         string
	width            int
	quality          int
	maxPixels        int64
	maxSourceBytes   int64
	generateOnDemand bool
	logger           *slog.Logger

	sem chan struct{}
	sf  singleflight.Group
}

func NewService(opts Options) (*Service, error) {
	if opts.Width <= 0 {
		opts.Width = 480
	}
	if opts.Quality <= 0 || opts.Quality > 100 {
		opts.Quality = 82
	}
	if opts.MaxWorkers <= 0 {
		opts.MaxWorkers = 4
	}
	if opts.MaxPixels <= 0 {
		opts.MaxPixels = 64_000_000
	}
	if opts.MaxSourceBytes <= 0 {
		opts.MaxSourceBytes = 50 * 1024 * 1024
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}

	if opts.CacheDir != "" && opts.GenerateOnDemand {
		if err := os.MkdirAll(opts.CacheDir, 0o755); err != nil {
			return nil, fmt.Errorf("create thumb cache dir %q: %w", opts.CacheDir, err)
		}
	}

	return &Service{
		mediaRoot:        filepath.Clean(opts.MediaRoot),
		thumbRoot:        cleanOptional(opts.ThumbRoot),
		cacheDir:         cleanOptional(opts.CacheDir),
		width:            opts.Width,
		quality:          opts.Quality,
		maxPixels:        opts.MaxPixels,
		maxSourceBytes:   opts.MaxSourceBytes,
		generateOnDemand: opts.GenerateOnDemand,
		logger:           opts.Logger,
		sem:              make(chan struct{}, opts.MaxWorkers),
	}, nil
}

// FileMeta describes lightweight metadata inspected from an original file header.
type FileMeta struct {
	SizeBytes   int64
	Width       int
	Height      int
	Format      string
	ContentType string
}

// InspectOriginal reads file size and image dimensions (header-only, no full pixel decode).
func (s *Service) InspectOriginal(relPath string) (FileMeta, error) {
	fullPath, info, err := s.ResolveOriginal(relPath)
	if err != nil {
		return FileMeta{}, err
	}
	meta := FileMeta{
		SizeBytes:   info.Size(),
		ContentType: contentTypeForExt(filepath.Ext(fullPath)),
	}
	f, err := os.Open(fullPath)
	if err != nil {
		return meta, nil
	}
	defer f.Close()

	if cfg, format, err := image.DecodeConfig(f); err == nil {
		meta.Width = cfg.Width
		meta.Height = cfg.Height
		meta.Format = format
	}
	return meta, nil
}

// ResolveOriginal safely maps a relative media path to a regular file under MediaRoot.
func (s *Service) ResolveOriginal(relPath string) (string, os.FileInfo, error) {
	fullPath, err := SafeJoin(s.mediaRoot, relPath)
	if err != nil {
		return "", nil, ErrNotFound
	}
	info, err := os.Stat(fullPath)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			s.logger.Error("permission denied accessing media file", "path", fullPath, "err", err)
		}
		return "", nil, ErrNotFound
	}
	if info.IsDir() || !info.Mode().IsRegular() {
		return "", nil, ErrNotFound
	}
	return fullPath, info, nil
}

// ResolveThumbnail returns the best available thumbnail file for relPath (and optional sha256 hint).
func (s *Service) ResolveThumbnail(ctx context.Context, relPath, shaHint string) (Result, error) {
	// Tier 1: Pre-generated thumbnail in ThumbRoot (supports mirrored paths & SHA-256 layouts).
	if pregenPath, ok := s.findPregenerated(relPath, shaHint); ok {
		return Result{
			Path:        pregenPath,
			ContentType: contentTypeForExt(filepath.Ext(pregenPath)),
			ETag:        fileETag(pregenPath),
			Source:      "pregenerated",
		}, nil
	}

	// Verify the original media file exists under MediaRoot.
	origPath, origInfo, err := s.ResolveOriginal(relPath)
	if err != nil {
		return Result{}, ErrNotFound
	}

	// If on-demand generation is disabled or no cache directory is configured, fall back to original.
	if !s.generateOnDemand || s.cacheDir == "" {
		return Result{
			Path:        origPath,
			ContentType: contentTypeForExt(filepath.Ext(origPath)),
			ETag:        infoETag(origPath, origInfo),
			Source:      "original",
		}, nil
	}

	// Tier 2: Check local disk cache (content + mtime + dimensions keyed).
	cacheKey := s.cacheKey(relPath, origInfo)
	cachePath := s.cachePathForKey(cacheKey)
	if info, err := os.Stat(cachePath); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
		return Result{
			Path:        cachePath,
			ContentType: "image/jpeg",
			ETag:        `"` + cacheKey + `"`,
			Source:      "cache",
		}, nil
	}

	// Tier 3: Deduplicated, bounded-concurrency on-demand generation.
	v, err, _ := s.sf.Do(cacheKey, func() (any, error) {
		// Re-check cache in case a racing request just finished writing it.
		if info, err := os.Stat(cachePath); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
			return Result{
				Path:        cachePath,
				ContentType: "image/jpeg",
				ETag:        `"` + cacheKey + `"`,
				Source:      "cache",
			}, nil
		}

		// Acquire worker slot respecting request context cancellation.
		select {
		case s.sem <- struct{}{}:
			defer func() { <-s.sem }()
		case <-ctx.Done():
			return Result{}, ctx.Err()
		}

		if err := s.generateToPath(origPath, origInfo, cachePath); err != nil {
			return Result{}, err
		}

		return Result{
			Path:        cachePath,
			ContentType: "image/jpeg",
			ETag:        `"` + cacheKey + `"`,
			Source:      "generated",
		}, nil
	})
	if err != nil {
		// Gracefully fall back to serving the original file for unsupported formats (e.g. WebM/MP4)
		// or oversized images rather than returning broken image icons.
		if errors.Is(err, ErrUnsupportedMedia) || errors.Is(err, ErrImageTooLarge) {
			s.logger.Warn("thumbnail generation skipped, serving original",
				"rel_path", relPath, "reason", err.Error())
			return Result{
				Path:        origPath,
				ContentType: contentTypeForExt(filepath.Ext(origPath)),
				ETag:        infoETag(origPath, origInfo),
				Source:      "original",
			}, nil
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return Result{}, err
		}
		s.logger.Error("thumbnail generation failed, falling back to original",
			"rel_path", relPath, "err", err)
		return Result{
			Path:        origPath,
			ContentType: contentTypeForExt(filepath.Ext(origPath)),
			ETag:        infoETag(origPath, origInfo),
			Source:      "original",
		}, nil
	}

	return v.(Result), nil
}

// PrewarmStats summarizes a batch thumbnail pre-generation run.
type PrewarmStats struct {
	Scanned   int64
	Generated int64
	Skipped   int64
	Failed    int64
}

// Prewarm walks MediaRoot and writes mirrored `.jpg` thumbnails into outDir (typically THUMB_ROOT)
// using bounded concurrency. Can be run on either the Mac host or the Win11/WSL2 compute node.
func (s *Service) Prewarm(ctx context.Context, outDir string) (PrewarmStats, error) {
	if outDir == "" {
		return PrewarmStats{}, fmt.Errorf("output directory is required")
	}
	outDir = filepath.Clean(outDir)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return PrewarmStats{}, fmt.Errorf("create output dir %q: %w", outDir, err)
	}

	var stats PrewarmStats
	jobs := make(chan string, 64)
	workers := cap(s.sem)
	if workers < 1 {
		workers = 2
	}

	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for rel := range jobs {
				if ctx.Err() != nil {
					return
				}
				origPath, origInfo, err := s.ResolveOriginal(rel)
				if err != nil {
					atomic.AddInt64(&stats.Failed, 1)
					continue
				}
				base := strings.TrimSuffix(rel, filepath.Ext(rel))
				destPath, err := SafeJoin(outDir, base+".jpg")
				if err != nil {
					atomic.AddInt64(&stats.Failed, 1)
					continue
				}
				if info, err := os.Stat(destPath); err == nil && info.Mode().IsRegular() && info.Size() > 0 && !info.ModTime().Before(origInfo.ModTime()) {
					atomic.AddInt64(&stats.Skipped, 1)
					continue
				}
				if err := s.generateToPath(origPath, origInfo, destPath); err != nil {
					if errors.Is(err, ErrUnsupportedMedia) {
						atomic.AddInt64(&stats.Skipped, 1)
						continue
					}
					s.logger.Warn("prewarm failed", "rel_path", rel, "err", err)
					atomic.AddInt64(&stats.Failed, 1)
					continue
				}
				atomic.AddInt64(&stats.Generated, 1)
			}
		}()
	}

	walkErr := filepath.WalkDir(s.mediaRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(s.mediaRoot, p)
		if err != nil {
			return nil
		}
		atomic.AddInt64(&stats.Scanned, 1)
		select {
		case jobs <- rel:
		case <-ctx.Done():
			return ctx.Err()
		}
		return nil
	})
	close(jobs)
	wg.Wait()

	return stats, walkErr
}

// findPregenerated checks ThumbRoot for existing worker-generated thumbnails across common layouts:
//  1. Mirrored relative path with swapped extension: <thumbRoot>/<dir>/<stem>.{webp,jpg,jpeg,png}
//  2. Exact mirrored relative path:                  <thumbRoot>/<relPath>
//  3. Content-addressed SHA-256 flat:                <thumbRoot>/<sha>.{webp,jpg,jpeg,png}
//  4. Content-addressed SHA-256 2-level fanout:      <thumbRoot>/<sha[0:2]>/<sha[2:4]>/<sha>.{webp,jpg,jpeg,png}
func (s *Service) findPregenerated(relPath, shaHint string) (string, bool) {
	if s.thumbRoot == "" {
		return "", false
	}

	if cleanRel, err := sanitizeRelPath(relPath); err == nil {
		stem := strings.TrimSuffix(cleanRel, filepath.Ext(cleanRel))
		for _, ext := range thumbExts {
			if p, ok := s.existingThumbFile(stem + ext); ok {
				return p, true
			}
		}
		if p, ok := s.existingThumbFile(cleanRel); ok {
			return p, true
		}
	}

	sha := strings.ToLower(strings.TrimSpace(shaHint))
	if hexSHA256Re.MatchString(sha) {
		for _, ext := range thumbExts {
			if p, ok := s.existingThumbFile(sha + ext); ok {
				return p, true
			}
			fanout1 := filepath.Join(sha[:2], sha+ext)
			if p, ok := s.existingThumbFile(fanout1); ok {
				return p, true
			}
			fanout2 := filepath.Join(sha[:2], sha[2:4], sha+ext)
			if p, ok := s.existingThumbFile(fanout2); ok {
				return p, true
			}
		}
	}

	return "", false
}

func (s *Service) existingThumbFile(rel string) (string, bool) {
	full, err := SafeJoin(s.thumbRoot, rel)
	if err != nil {
		return "", false
	}
	info, err := os.Stat(full)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return "", false
	}
	return full, true
}

func (s *Service) generateToPath(origPath string, origInfo os.FileInfo, destPath string) error {
	if origInfo.Size() > s.maxSourceBytes {
		return fmt.Errorf("%w: file size %d exceeds %d", ErrImageTooLarge, origInfo.Size(), s.maxSourceBytes)
	}

	f, err := os.Open(origPath)
	if err != nil {
		return err
	}
	defer f.Close()

	// Inspect image header first to guard against decompression bombs before decoding pixels.
	cfg, _, err := image.DecodeConfig(f)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnsupportedMedia, err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return ErrUnsupportedMedia
	}
	if int64(cfg.Width)*int64(cfg.Height) > s.maxPixels {
		return fmt.Errorf("%w: %dx%d exceeds %d pixels", ErrImageTooLarge, cfg.Width, cfg.Height, s.maxPixels)
	}

	if _, err := f.Seek(0, 0); err != nil {
		return err
	}
	src, _, err := image.Decode(f)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnsupportedMedia, err)
	}

	dstW, dstH := fitWidth(cfg.Width, cfg.Height, s.width)
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	// Pre-fill with dark matte so transparent PNG/WebP artwork composites cleanly into JPEG.
	xdraw.Draw(dst, dst.Bounds(), &image.Uniform{C: alphaMatte}, image.Point{}, xdraw.Src)

	if dstW == cfg.Width && dstH == cfg.Height {
		xdraw.Draw(dst, dst.Bounds(), src, src.Bounds().Min, xdraw.Over)
	} else {
		// Resize into an intermediate RGBA canvas first when source has alpha, then composite over matte.
		scaled := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
		xdraw.CatmullRom.Scale(scaled, scaled.Bounds(), src, src.Bounds(), xdraw.Src, nil)
		xdraw.Draw(dst, dst.Bounds(), scaled, scaled.Bounds().Min, xdraw.Over)
	}

	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(filepath.Dir(destPath), ".thumb-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := jpeg.Encode(tmp, dst, &jpeg.Options{Quality: s.quality}); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func (s *Service) cacheKey(relPath string, info os.FileInfo) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "v1|%s|%d|%d|w=%d|q=%d",
		relPath, info.Size(), info.ModTime().UnixNano(), s.width, s.quality)
	return hex.EncodeToString(h.Sum(nil))
}

func (s *Service) cachePathForKey(key string) string {
	return filepath.Join(s.cacheDir, key[:2], key+".jpg")
}

// fitWidth scales down to maxWidth preserving aspect ratio; never upscales smaller images.
func fitWidth(w, h, maxWidth int) (int, int) {
	if w <= maxWidth {
		return w, h
	}
	newH := int(float64(h) * (float64(maxWidth) / float64(w)))
	if newH < 1 {
		newH = 1
	}
	return maxWidth, newH
}

// SafeJoin prevents directory traversal outside root.
func SafeJoin(root, rel string) (string, error) {
	if root == "" {
		return "", ErrNotFound
	}
	cleanRel, err := sanitizeRelPath(rel)
	if err != nil {
		return "", err
	}
	absRoot := filepath.Clean(root)
	joined := filepath.Join(absRoot, cleanRel)

	relCheck, err := filepath.Rel(absRoot, joined)
	if err != nil || relCheck == "." || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", ErrNotFound
	}
	return joined, nil
}

func sanitizeRelPath(rel string) (string, error) {
	if strings.ContainsRune(rel, '\x00') {
		return "", ErrNotFound
	}
	rel = strings.ReplaceAll(rel, "\\", "/")
	// Reject explicit traversal segments before cleaning so `/media/../../etc/passwd` is never silently normalized into root.
	for _, seg := range strings.Split(rel, "/") {
		if seg == ".." {
			return "", ErrNotFound
		}
	}
	cleaned := filepath.Clean(strings.TrimPrefix(rel, "/"))
	if cleaned == "." || cleaned == "" || strings.HasPrefix(cleaned, "..") || filepath.IsAbs(cleaned) {
		return "", ErrNotFound
	}
	return cleaned, nil
}

func cleanOptional(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	return filepath.Clean(p)
}

func contentTypeForExt(ext string) string {
	switch strings.ToLower(ext) {
	case ".webp":
		return "image/webp"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".png":
		return "image/png"
	case ".gif":
		return "image/gif"
	case ".avif":
		return "image/avif"
	case ".webm":
		return "video/webm"
	case ".mp4":
		return "video/mp4"
	default:
		return "application/octet-stream"
	}
}

func fileETag(p string) string {
	info, err := os.Stat(p)
	if err != nil {
		return ""
	}
	return infoETag(p, info)
}

func infoETag(p string, info os.FileInfo) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s|%d|%d", p, info.Size(), info.ModTime().UnixNano())))
	return `"` + hex.EncodeToString(h[:12]) + `"`
}
