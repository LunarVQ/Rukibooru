package config

import "testing"

func TestLoadDefaultsAndOverrides(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgresql://user:pass@localhost:5432/db")
	t.Setenv("SITE_NAME", "CustomBooru")
	t.Setenv("SITE_ACCENT", "#3b82f6")
	t.Setenv("SITE_BADGE", "")
	t.Setenv("POSTS_PER_PAGE", "36")
	t.Setenv("THUMB_WIDTH", "512")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.SiteName != "CustomBooru" {
		t.Errorf("SiteName = %q, want CustomBooru", cfg.SiteName)
	}
	if cfg.SiteAccent != "#3b82f6" {
		t.Errorf("SiteAccent = %q, want #3b82f6", cfg.SiteAccent)
	}
	if cfg.SiteBadge != "" {
		t.Errorf("SiteBadge = %q, want empty when explicitly cleared", cfg.SiteBadge)
	}
	if cfg.PostsPerPage != 36 {
		t.Errorf("PostsPerPage = %d, want 36", cfg.PostsPerPage)
	}
	if cfg.ThumbWidth != 512 {
		t.Errorf("ThumbWidth = %d, want 512", cfg.ThumbWidth)
	}
}

func TestLoadInvalidAccentFallsBack(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgresql://user:pass@localhost:5432/db")
	t.Setenv("SITE_ACCENT", "red; body{display:none}")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.SiteAccent != "#3b82f6" {
		t.Errorf("invalid accent was not sanitized: got %q", cfg.SiteAccent)
	}
}
