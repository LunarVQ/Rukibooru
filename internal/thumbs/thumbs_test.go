package thumbs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func createTestPNG(t *testing.T, path string, w, h int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(x % 255), G: uint8(y % 255), B: 200, A: 180})
		}
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create png: %v", err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
}

func TestResolveThumbnail_OnDemandAndCache(t *testing.T) {
	mediaRoot := t.TempDir()
	thumbRoot := t.TempDir()
	cacheDir := t.TempDir()

	createTestPNG(t, filepath.Join(mediaRoot, "sub", "art.png"), 1200, 1600)

	svc, err := NewService(Options{
		MediaRoot:        mediaRoot,
		ThumbRoot:        thumbRoot,
		CacheDir:         cacheDir,
		Width:            400,
		Quality:          80,
		MaxWorkers:       2,
		GenerateOnDemand: true,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	// First request should generate and cache.
	res1, err := svc.ResolveThumbnail(context.Background(), "sub/art.png", "")
	if err != nil {
		t.Fatalf("first ResolveThumbnail: %v", err)
	}
	if res1.Source != "generated" {
		t.Fatalf("expected source=generated, got %q", res1.Source)
	}
	if res1.ContentType != "image/jpeg" {
		t.Fatalf("expected image/jpeg, got %q", res1.ContentType)
	}

	// Verify dimensions of generated thumbnail preserve aspect ratio (400 x 533).
	f, err := os.Open(res1.Path)
	if err != nil {
		t.Fatalf("open thumb: %v", err)
	}
	cfg, _, err := image.DecodeConfig(f)
	_ = f.Close()
	if err != nil {
		t.Fatalf("decode thumb config: %v", err)
	}
	if cfg.Width != 400 || cfg.Height != 533 {
		t.Fatalf("unexpected thumb dimensions: got %dx%d, want 400x533", cfg.Width, cfg.Height)
	}

	// Second request should hit local disk cache.
	res2, err := svc.ResolveThumbnail(context.Background(), "sub/art.png", "")
	if err != nil {
		t.Fatalf("second ResolveThumbnail: %v", err)
	}
	if res2.Source != "cache" {
		t.Fatalf("expected source=cache, got %q", res2.Source)
	}
	if res2.Path != res1.Path {
		t.Fatalf("expected same cache path, got %q vs %q", res2.Path, res1.Path)
	}
}

func TestResolveThumbnail_PregeneratedLayouts(t *testing.T) {
	mediaRoot := t.TempDir()
	thumbRoot := t.TempDir()
	cacheDir := t.TempDir()

	// Layout 1: Mirrored path with .jpg extension.
	createTestPNG(t, filepath.Join(mediaRoot, "a", "b.png"), 800, 800)
	mirrorThumb := filepath.Join(thumbRoot, "a", "b.jpg")
	if err := os.MkdirAll(filepath.Dir(mirrorThumb), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(mirrorThumb)
	if err != nil {
		t.Fatal(err)
	}
	_ = jpeg.Encode(f, image.NewRGBA(image.Rect(0, 0, 100, 100)), nil)
	_ = f.Close()

	// Layout 2: SHA-256 2-level fanout with .webp extension.
	sum := sha256.Sum256([]byte("sample"))
	sha := hex.EncodeToString(sum[:])
	shaThumb := filepath.Join(thumbRoot, sha[:2], sha[2:4], sha+".webp")
	if err := os.MkdirAll(filepath.Dir(shaThumb), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shaThumb, []byte("RIFFxxxxWEBP"), 0o644); err != nil {
		t.Fatal(err)
	}

	svc, err := NewService(Options{
		MediaRoot:        mediaRoot,
		ThumbRoot:        thumbRoot,
		CacheDir:         cacheDir,
		GenerateOnDemand: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	resMirror, err := svc.ResolveThumbnail(context.Background(), "a/b.png", "")
	if err != nil {
		t.Fatalf("mirror resolve failed: %v", err)
	}
	if resMirror.Source != "pregenerated" || resMirror.Path != mirrorThumb {
		t.Fatalf("expected pregenerated mirror thumb, got %+v", resMirror)
	}

	resSHA, err := svc.ResolveThumbnail(context.Background(), "nonexistent/file.png", sha)
	if err != nil {
		t.Fatalf("sha resolve failed: %v", err)
	}
	if resSHA.Source != "pregenerated" || resSHA.Path != shaThumb || resSHA.ContentType != "image/webp" {
		t.Fatalf("expected pregenerated sha webp thumb, got %+v", resSHA)
	}
}

func TestResolveThumbnail_DecompressionBombFallback(t *testing.T) {
	mediaRoot := t.TempDir()
	cacheDir := t.TempDir()
	createTestPNG(t, filepath.Join(mediaRoot, "big.png"), 500, 500) // 250,000 pixels

	svc, err := NewService(Options{
		MediaRoot:        mediaRoot,
		CacheDir:         cacheDir,
		Width:            200,
		MaxPixels:        100_000, // lower than 250,000 to trigger bomb guard
		GenerateOnDemand: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	res, err := svc.ResolveThumbnail(context.Background(), "big.png", "")
	if err != nil {
		t.Fatalf("expected graceful fallback, got error: %v", err)
	}
	if res.Source != "original" {
		t.Fatalf("expected fallback to original when exceeding MaxPixels, got %q", res.Source)
	}
}

func TestResolveThumbnail_ConcurrentSingleflight(t *testing.T) {
	mediaRoot := t.TempDir()
	cacheDir := t.TempDir()
	createTestPNG(t, filepath.Join(mediaRoot, "race.png"), 900, 900)

	svc, err := NewService(Options{
		MediaRoot:        mediaRoot,
		CacheDir:         cacheDir,
		Width:            300,
		MaxWorkers:       4,
		GenerateOnDemand: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := svc.ResolveThumbnail(context.Background(), "race.png", "")
			if err != nil {
				errs <- err
				return
			}
			if res.Path == "" {
				errs <- os.ErrNotExist
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent resolve failed: %v", err)
	}
}

func TestPrewarm(t *testing.T) {
	mediaRoot := t.TempDir()
	outDir := t.TempDir()
	createTestPNG(t, filepath.Join(mediaRoot, "dir1", "img1.png"), 800, 600)
	createTestPNG(t, filepath.Join(mediaRoot, "dir2", "img2.png"), 300, 300)

	svc, err := NewService(Options{
		MediaRoot:        mediaRoot,
		Width:            400,
		MaxWorkers:       2,
		GenerateOnDemand: false,
	})
	if err != nil {
		t.Fatal(err)
	}

	stats1, err := svc.Prewarm(context.Background(), outDir)
	if err != nil {
		t.Fatalf("Prewarm run 1 failed: %v", err)
	}
	if stats1.Generated != 2 || stats1.Failed != 0 {
		t.Fatalf("unexpected run 1 stats: %+v", stats1)
	}

	// Second run should skip both up-to-date thumbnails.
	stats2, err := svc.Prewarm(context.Background(), outDir)
	if err != nil {
		t.Fatalf("Prewarm run 2 failed: %v", err)
	}
	if stats2.Skipped != 2 || stats2.Generated != 0 {
		t.Fatalf("unexpected run 2 stats: %+v", stats2)
	}
}

func TestSafeJoin_TraversalBlocked(t *testing.T) {
	root := t.TempDir()
	badPaths := []string{
		"../etc/passwd",
		"../../secret",
		"a/../../etc/passwd",
		"",
		".",
		"..",
		"foo\x00bar.png",
	}
	for _, p := range badPaths {
		if got, err := SafeJoin(root, p); err == nil {
			t.Errorf("SafeJoin(%q, %q) unexpectedly succeeded with %q", root, p, got)
		}
	}
}
