package web

import (
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rukibooru/internal/config"
	"rukibooru/internal/store"
	"rukibooru/internal/thumbs"
)

type fakeRepo struct {
	posts   []store.Post
	topTags []store.TagCount
	pingErr error
}

func (f *fakeRepo) ListPosts(_ context.Context, _ string, _, _ int) ([]store.Post, bool, error) {
	return f.posts, false, nil
}

func (f *fakeRepo) GetPost(_ context.Context, id int64) (*store.Post, error) {
	for i := range f.posts {
		if f.posts[i].ID == id {
			p := f.posts[i]
			return &p, nil
		}
	}
	return nil, store.ErrNotFound
}

func (f *fakeRepo) TopTags(_ context.Context, _ int) ([]store.TagCount, error) {
	return f.topTags, nil
}

func (f *fakeRepo) Ping(_ context.Context) error {
	return f.pingErr
}

func setupTestServer(t *testing.T) (*Server, string) {
	t.Helper()
	mediaRoot := t.TempDir()
	thumbRoot := t.TempDir()
	cacheDir := t.TempDir()

	// Create a real PNG image in mediaRoot.
	imgPath := filepath.Join(mediaRoot, "2026", "sample.png")
	if err := os.MkdirAll(filepath.Dir(imgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 1200, 1600))
	for y := 0; y < 1600; y += 10 {
		img.Set(10, y, color.RGBA{R: 50, G: 200, B: 150, A: 255})
	}
	f, err := os.Create(imgPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	cfg := config.Config{
		MediaRoot:             mediaRoot,
		ThumbRoot:             thumbRoot,
		ThumbCacheDir:         cacheDir,
		ThumbWidth:            400,
		ThumbQuality:          80,
		ThumbMaxWorkers:       2,
		ThumbGenerateOnDemand: true,
		SiteName:              "TestBooru",
		SiteTagline:           "Curated Archive",
		SiteBadge:             "SFW",
		SiteAccent:            "#3b82f6",
		PostsPerPage:          24,
	}

	thumbSvc, err := thumbs.NewService(thumbs.Options{
		MediaRoot:        cfg.MediaRoot,
		ThumbRoot:        cfg.ThumbRoot,
		CacheDir:         cfg.ThumbCacheDir,
		Width:            cfg.ThumbWidth,
		Quality:          cfg.ThumbQuality,
		MaxWorkers:       cfg.ThumbMaxWorkers,
		GenerateOnDemand: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	repo := &fakeRepo{
		posts: []store.Post{
			{
				ID:           42,
				SHA256:       strings.Repeat("a", 64),
				SourceSite:   "danbooru",
				Rating:       "general",
				RelMediaPath: "2026/sample.png",
				MediaURL:     "/media/2026/sample.png",
				ThumbURL:     "/thumbs/2026/sample.png?sha=" + strings.Repeat("a", 64),
				CreatedAt:    time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC),
				Tags:         []store.TagCount{{Name: "kimono", Count: 12}, {Name: "sword", Count: 5}},
			},
		},
		topTags: []store.TagCount{{Name: "kimono", Count: 12}},
	}

	srv, err := NewServer(cfg, repo, thumbSvc, nil)
	if err != nil {
		t.Fatal(err)
	}
	return srv, mediaRoot
}

func TestServerRoutes(t *testing.T) {
	srv, _ := setupTestServer(t)
	h := srv.Handler()

	// 1. Index renders local static assets and thumbnail URLs (no external CDNs).
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `/static/app.css`) || !strings.Contains(body, `/static/htmx.min.js`) {
		t.Errorf("index missing local static assets")
	}
	if strings.Contains(body, "tailwindcss.com") || strings.Contains(body, "unpkg.com") {
		t.Errorf("index still references external CDN")
	}
	if !strings.Contains(body, `/thumbs/2026/sample.png`) || !strings.Contains(body, `/posts/42`) {
		t.Errorf("index missing thumbnail or post detail links")
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") {
		t.Errorf("missing strict CSP header: %q", csp)
	}

	// 2. Post detail page shows dimensions and tags.
	req = httptest.NewRequest(http.MethodGet, "/posts/42", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /posts/42 status = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "1200 × 1600") || !strings.Contains(rec.Body.String(), "kimono") {
		t.Errorf("post detail missing dimensions or tags")
	}

	// 3. Thumbnail endpoint generates JPEG and returns ETag + 304 on If-None-Match.
	req = httptest.NewRequest(http.MethodGet, "/thumbs/2026/sample.png", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /thumbs/2026/sample.png status = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/jpeg" {
		t.Errorf("thumb Content-Type = %q, want image/jpeg", ct)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("missing ETag on thumb response")
	}

	req = httptest.NewRequest(http.MethodGet, "/thumbs/2026/sample.png", nil)
	req.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("expected 304 on matching ETag, got %d", rec.Code)
	}

	// 4. Static assets, favicon, and theme.css serve cleanly.
	for _, path := range []string{"/static/app.css", "/static/app.js", "/static/htmx.min.js", "/static/favicon.svg", "/favicon.ico", "/static/theme.css"} {
		req = httptest.NewRequest(http.MethodGet, path, nil)
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
			t.Errorf("GET %s failed: status=%d len=%d", path, rec.Code, rec.Body.Len())
		}
	}

	// 5. API v1 endpoints return valid JSON with thumb_url & media_url.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/posts/42", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/posts/42 status = %d", rec.Code)
	}
	var got store.Post
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal post JSON: %v", err)
	}
	if got.ID != 42 || !strings.HasPrefix(got.ThumbURL, "/thumbs/") {
		t.Errorf("unexpected API post: %+v", got)
	}

	// 6. Healthz returns 200 OK.
	req = httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /healthz status = %d, body=%s", rec.Code, rec.Body.String())
	}

	// 7. Path traversal is blocked on /media/ and /thumbs/.
	for _, bad := range []string{"/media/../../etc/passwd", "/thumbs/../../etc/passwd"} {
		req = httptest.NewRequest(http.MethodGet, bad, nil)
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code == http.StatusOK {
			t.Errorf("path traversal %s unexpectedly returned 200", bad)
		}
	}
}
