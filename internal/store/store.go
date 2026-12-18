package store

import (
	"context"
	"errors"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrNotFound = errors.New("post not found")

type Post struct {
	ID           int64      `json:"id"`
	SHA256       string     `json:"sha256"`
	SourceSite   string     `json:"source_site"`
	Rating       string     `json:"rating"`
	RelMediaPath string     `json:"rel_media_path"`
	MediaURL     string     `json:"media_url"`
	ThumbURL     string     `json:"thumb_url"`
	CreatedAt    time.Time  `json:"created_at"`
	Tags         []TagCount `json:"tags,omitempty"`
}

type TagCount struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// Repository defines the data access contract for the web layer.
type Repository interface {
	ListPosts(ctx context.Context, rawQuery string, page, pageSize int) ([]Post, bool, error)
	GetPost(ctx context.Context, id int64) (*Post, error)
	TopTags(ctx context.Context, limit int) ([]TagCount, error)
	Ping(ctx context.Context) error
}

type PostgresStore struct {
	db *pgxpool.Pool
}

func NewPostgresStore(db *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{db: db}
}

func (s *PostgresStore) Ping(ctx context.Context) error {
	return s.db.Ping(ctx)
}

// ParseSearchQuery extracts regular tags and optional `rating:<value>` Danbooru-style qualifiers.
func ParseSearchQuery(raw string) (tags []string, rating string) {
	seen := make(map[string]struct{})
	for _, token := range strings.Fields(strings.ToLower(strings.TrimSpace(raw))) {
		if strings.HasPrefix(token, "rating:") {
			r := strings.TrimPrefix(token, "rating:")
			if r != "" {
				rating = r
			}
			continue
		}
		if _, dup := seen[token]; dup {
			continue
		}
		seen[token] = struct{}{}
		tags = append(tags, token)
		if len(tags) >= 10 { // Cap tag count to prevent abusive multi-JOIN queries
			break
		}
	}
	return tags, rating
}

func (s *PostgresStore) ListPosts(ctx context.Context, rawQuery string, page, pageSize int) ([]Post, bool, error) {
	tags, rating := ParseSearchQuery(rawQuery)
	offset := (page - 1) * pageSize
	limit := pageSize + 1

	var (
		sqlQuery string
		args     []any
	)

	switch {
	case len(tags) == 0 && rating == "":
		sqlQuery = `
			SELECT id, sha256, source_site, COALESCE(rating, 'general'), file_path, created_at
			FROM media_items
			WHERE status = 'approved'
			ORDER BY processed_at DESC NULLS LAST, id DESC
			LIMIT $1 OFFSET $2
		`
		args = []any{limit, offset}

	case len(tags) == 0 && rating != "":
		sqlQuery = `
			SELECT id, sha256, source_site, COALESCE(rating, 'general'), file_path, created_at
			FROM media_items
			WHERE status = 'approved' AND LOWER(COALESCE(rating, 'general')) = $1
			ORDER BY processed_at DESC NULLS LAST, id DESC
			LIMIT $2 OFFSET $3
		`
		args = []any{rating, limit, offset}

	case len(tags) > 0 && rating == "":
		sqlQuery = `
			SELECT m.id, m.sha256, m.source_site, COALESCE(m.rating, 'general'), m.file_path, m.created_at
			FROM media_items m
			JOIN media_tags mt ON mt.media_id = m.id
			JOIN tags t ON t.id = mt.tag_id
			WHERE m.status = 'approved' AND t.name = ANY($1)
			GROUP BY m.id
			HAVING COUNT(DISTINCT t.name) = $2
			ORDER BY m.processed_at DESC NULLS LAST, m.id DESC
			LIMIT $3 OFFSET $4
		`
		args = []any{tags, len(tags), limit, offset}

	default:
		sqlQuery = `
			SELECT m.id, m.sha256, m.source_site, COALESCE(m.rating, 'general'), m.file_path, m.created_at
			FROM media_items m
			JOIN media_tags mt ON mt.media_id = m.id
			JOIN tags t ON t.id = mt.tag_id
			WHERE m.status = 'approved'
			  AND LOWER(COALESCE(m.rating, 'general')) = $1
			  AND t.name = ANY($2)
			GROUP BY m.id
			HAVING COUNT(DISTINCT t.name) = $3
			ORDER BY m.processed_at DESC NULLS LAST, m.id DESC
			LIMIT $4 OFFSET $5
		`
		args = []any{rating, tags, len(tags), limit, offset}
	}

	rows, err := s.db.Query(ctx, sqlQuery, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()

	var out []Post
	for rows.Next() {
		var p Post
		var dbPath string
		if err := rows.Scan(&p.ID, &p.SHA256, &p.SourceSite, &p.Rating, &dbPath, &p.CreatedAt); err != nil {
			return nil, false, err
		}
		populateURLs(&p, dbPath)
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}

	hasNext := len(out) > pageSize
	if hasNext {
		out = out[:pageSize]
	}
	return out, hasNext, nil
}

func (s *PostgresStore) GetPost(ctx context.Context, id int64) (*Post, error) {
	var p Post
	var dbPath string
	err := s.db.QueryRow(ctx, `
		SELECT id, sha256, source_site, COALESCE(rating, 'general'), file_path, created_at
		FROM media_items
		WHERE id = $1 AND status = 'approved'
	`, id).Scan(&p.ID, &p.SHA256, &p.SourceSite, &p.Rating, &dbPath, &p.CreatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	populateURLs(&p, dbPath)

	rows, err := s.db.Query(ctx, `
		SELECT t.name, (
			SELECT COUNT(*)
			FROM media_tags mt2
			JOIN media_items m2 ON m2.id = mt2.media_id
			WHERE mt2.tag_id = t.id AND m2.status = 'approved'
		) AS cnt
		FROM media_tags mt
		JOIN tags t ON t.id = mt.tag_id
		WHERE mt.media_id = $1
		ORDER BY t.name ASC
	`, id)
	if err != nil {
		return &p, nil
	}
	defer rows.Close()

	for rows.Next() {
		var tc TagCount
		if err := rows.Scan(&tc.Name, &tc.Count); err == nil {
			p.Tags = append(p.Tags, tc)
		}
	}
	return &p, nil
}

func (s *PostgresStore) TopTags(ctx context.Context, limit int) ([]TagCount, error) {
	if limit <= 0 {
		limit = 25
	}
	rows, err := s.db.Query(ctx, `
		SELECT t.name, COUNT(*) AS cnt
		FROM media_tags mt
		JOIN tags t ON t.id = mt.tag_id
		JOIN media_items m ON m.id = mt.media_id
		WHERE m.status = 'approved'
		GROUP BY t.name
		ORDER BY cnt DESC, t.name ASC
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []TagCount
	for rows.Next() {
		var tc TagCount
		if err := rows.Scan(&tc.Name, &tc.Count); err != nil {
			return nil, err
		}
		out = append(out, tc)
	}
	return out, rows.Err()
}

func populateURLs(p *Post, dbPath string) {
	cleaned := strings.ReplaceAll(strings.TrimSpace(dbPath), "\\", "/")
	cleaned = strings.TrimPrefix(cleaned, "/")
	cleaned = strings.TrimPrefix(cleaned, "tagged/")
	cleaned = strings.TrimPrefix(path.Clean("/"+cleaned), "/")

	p.RelMediaPath = cleaned
	encodedPath := encodeURLPath(cleaned)
	p.MediaURL = "/media/" + encodedPath
	p.ThumbURL = "/thumbs/" + encodedPath
	if p.SHA256 != "" {
		p.ThumbURL += "?sha=" + url.QueryEscape(p.SHA256)
	}
}

func encodeURLPath(rel string) string {
	parts := strings.Split(rel, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}
