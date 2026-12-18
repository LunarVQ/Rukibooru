package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"rukibooru/internal/config"
	"rukibooru/internal/store"
	"rukibooru/internal/thumbs"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static/*
var staticFS embed.FS

type SiteMeta struct {
	Name         string
	Tagline      string
	Badge        string
	Accent       string
	AssetVersion string
}

type GalleryPageData struct {
	Site     SiteMeta
	Query    string
	Posts    []store.Post
	TopTags  []store.TagCount
	Page     int
	PrevPage int
	NextPage int
	HasNext  bool
}

type PostPageData struct {
	Site    SiteMeta
	Post    *store.Post
	Meta    thumbs.FileMeta
	IsVideo bool
}

type Server struct {
	cfg          config.Config
	repo         store.Repository
	thumbs       *thumbs.Service
	tmpl         *template.Template
	staticSub    fs.FS
	assetVersion string
	logger       *slog.Logger
}

func NewServer(cfg config.Config, repo store.Repository, thumbSvc *thumbs.Service, logger *slog.Logger) (*Server, error) {
	if logger == nil {
		logger = slog.Default()
	}

	funcMap := template.FuncMap{
		"formatBytes": formatBytes,
	}
	tmpl, err := template.New("").Funcs(funcMap).ParseFS(templateFS, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("parse templates: %w", err)
	}
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		return nil, fmt.Errorf("init static fs: %w", err)
	}

	h := sha256.New()
	for _, name := range []string{"app.css", "app.js", "htmx.min.js", "favicon.svg"} {
		if b, err := fs.ReadFile(sub, name); err == nil {
			h.Write(b)
		}
	}
	h.Write([]byte(cfg.SiteAccent))
	assetVersion := hex.EncodeToString(h.Sum(nil))[:10]

	return &Server{
		cfg:          cfg,
		repo:         repo,
		thumbs:       thumbSvc,
		tmpl:         tmpl,
		staticSub:    sub,
		assetVersion: assetVersion,
		logger:       logger,
	}, nil
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", s.handleIndex)
	mux.HandleFunc("GET /partials/posts", s.handlePartialPosts)
	mux.HandleFunc("GET /posts/{id}", s.handlePostDetail)
	mux.HandleFunc("GET /api/v1/posts", s.handleAPIPosts)
	mux.HandleFunc("GET /api/v1/posts/{id}", s.handleAPIPostDetail)
	mux.HandleFunc("GET /thumbs/", s.handleThumb)
	mux.HandleFunc("GET /media/", s.handleMedia)
	mux.HandleFunc("GET /static/theme.css", s.handleThemeCSS)
	mux.Handle("GET /static/", http.StripPrefix("/static/", s.staticFileHandler()))
	mux.HandleFunc("GET /favicon.ico", s.handleFavicon)
	mux.HandleFunc("GET /healthz", s.handleHealthz)

	return s.recoverMiddleware(s.logMiddleware(securityHeaders(mux)))
}

func (s *Server) siteMeta() SiteMeta {
	return SiteMeta{
		Name:         s.cfg.SiteName,
		Tagline:      s.cfg.SiteTagline,
		Badge:        s.cfg.SiteBadge,
		Accent:       s.cfg.SiteAccent,
		AssetVersion: s.assetVersion,
	}
}

func (s *Server) staticFileHandler() http.Handler {
	fileServer := http.FileServer(http.FS(s.staticSub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("v") != "" {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=300")
		}
		fileServer.ServeHTTP(w, r)
	})
}

func (s *Server) handleThemeCSS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	if r.URL.Query().Get("v") != "" {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=300")
	}
	_, _ = fmt.Fprintf(w, ":root {\n  --accent: %s;\n}\n", s.cfg.SiteAccent)
}

func (s *Server) handleFavicon(w http.ResponseWriter, r *http.Request) {
	data, err := fs.ReadFile(s.staticSub, "favicon.svg")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(data)
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("tags"))
	page := parsePage(r)

	posts, hasNext, err := s.repo.ListPosts(r.Context(), q, page, s.cfg.PostsPerPage)
	if err != nil {
		s.logger.Error("handleIndex ListPosts failed", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	topTags, err := s.repo.TopTags(r.Context(), 25)
	if err != nil {
		s.logger.Warn("handleIndex TopTags failed", "err", err)
	}

	data := GalleryPageData{
		Site:     s.siteMeta(),
		Query:    q,
		Posts:    posts,
		TopTags:  topTags,
		Page:     page,
		PrevPage: page - 1,
		NextPage: page + 1,
		HasNext:  hasNext,
	}
	s.renderHTML(w, http.StatusOK, "index.html", data)
}

func (s *Server) handlePartialPosts(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("tags"))
	page := parsePage(r)

	posts, hasNext, err := s.repo.ListPosts(r.Context(), q, page, s.cfg.PostsPerPage)
	if err != nil {
		s.logger.Error("handlePartialPosts ListPosts failed", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	data := GalleryPageData{
		Site:     s.siteMeta(),
		Query:    q,
		Posts:    posts,
		Page:     page,
		PrevPage: page - 1,
		NextPage: page + 1,
		HasNext:  hasNext,
	}
	s.renderHTML(w, http.StatusOK, "grid.html", data)
}

func (s *Server) handlePostDetail(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}

	post, err := s.repo.GetPost(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		s.logger.Error("handlePostDetail GetPost failed", "id", id, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	meta, _ := s.thumbs.InspectOriginal(post.RelMediaPath)
	isVideo := strings.HasPrefix(meta.ContentType, "video/")

	data := PostPageData{
		Site:    s.siteMeta(),
		Post:    post,
		Meta:    meta,
		IsVideo: isVideo,
	}
	s.renderHTML(w, http.StatusOK, "post.html", data)
}

func (s *Server) handleAPIPosts(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("tags"))
	page := parsePage(r)

	posts, hasNext, err := s.repo.ListPosts(r.Context(), q, page, s.cfg.PostsPerPage)
	if err != nil {
		s.logger.Error("handleAPIPosts ListPosts failed", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	if posts == nil {
		posts = []store.Post{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"page":     page,
		"has_next": hasNext,
		"results":  posts,
	})
}

func (s *Server) handleAPIPostDetail(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}

	post, err := s.repo.GetPost(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
			return
		}
		s.logger.Error("handleAPIPostDetail GetPost failed", "id", id, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	writeJSON(w, http.StatusOK, post)
}

func (s *Server) handleThumb(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(r.URL.Path, "/thumbs/")
	shaHint := r.URL.Query().Get("sha")

	res, err := s.thumbs.ResolveThumbnail(r.Context(), rel, shaHint)
	if err != nil {
		if errors.Is(err, thumbs.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return
		}
		s.logger.Error("handleThumb failed", "rel", rel, "err", err)
		http.Error(w, "thumbnail error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.Header().Set("X-Thumb-Source", res.Source)
	if res.ETag != "" {
		w.Header().Set("ETag", res.ETag)
		if matchETag(r.Header.Get("If-None-Match"), res.ETag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	if res.ContentType != "" {
		w.Header().Set("Content-Type", res.ContentType)
	}
	http.ServeFile(w, r, res.Path)
}

func (s *Server) handleMedia(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(r.URL.Path, "/media/")
	fullPath, _, err := s.thumbs.ResolveOriginal(rel)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	http.ServeFile(w, r, fullPath)
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()

	dbOK := s.repo.Ping(ctx) == nil
	mediaOK := false
	if info, err := os.Stat(s.cfg.MediaRoot); err == nil && info.IsDir() {
		mediaOK = true
	}

	status := http.StatusOK
	state := "ok"
	if !dbOK || !mediaOK {
		status = http.StatusServiceUnavailable
		state = "degraded"
	}

	writeJSON(w, status, map[string]any{
		"status":   state,
		"database": dbOK,
		"media":    mediaOK,
	})
}

func (s *Server) renderHTML(w http.ResponseWriter, status int, name string, data any) {
	var buf bytes.Buffer
	if err := s.tmpl.ExecuteTemplate(&buf, name, data); err != nil {
		s.logger.Error("template render failed", "template", name, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		w.Header().Set("Content-Security-Policy",
			"default-src 'self'; img-src 'self' data:; media-src 'self'; style-src 'self'; script-src 'self'; object-src 'none'; base-uri 'self'; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				s.logger.Error("panic recovered", "panic", rec, "path", r.URL.Path)
				http.Error(w, "internal error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}

func (s *Server) logMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		if r.URL.Path == "/healthz" && rec.status == http.StatusOK {
			return
		}
		s.logger.Info("http request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"duration_ms", time.Since(start).Milliseconds(),
		)
	})
}

func parsePage(r *http.Request) int {
	p, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || p < 1 {
		return 1
	}
	if p > 10000 {
		return 10000
	}
	return p
}

func matchETag(header, etag string) bool {
	if header == "" || etag == "" {
		return false
	}
	for _, candidate := range strings.Split(header, ",") {
		c := strings.TrimSpace(candidate)
		if c == "*" || c == etag || strings.TrimPrefix(c, "W/") == etag {
			return true
		}
	}
	return false
}

func formatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
