package booru

import (
	"C"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"rukibooru/internal/scraper"
	"strings"
	"time"
)

type FileItem struct {
	Path string
	Size int64
}

type Client struct {
	BaseURL    string
	APIToken   string
	DataDir    string
	HTTPClient *http.Client
}

type postMetadata struct {
	Tags       []string `json:"tags"`
	Safety     string   `json:"safety"`
	Source     string   `json:"source,omitempty"`
	ContentURL string   `json:"contentURL,omitempty"`
}

func NewClientFromEnv() (*Client, error) {
	baseURL := os.Getenv("BOORU_BASE_URL")
	if baseURL == "" {
		baseURL = "http://localhost:8080"
	}
	apiToken := os.Getenv("BOORU_API_TOKEN")
	if apiToken == "" {
		return nil, errors.New("BOORU_API_TOKEN environment variable not set")
	}
	dataDir := os.Getenv("BOORU_DATA_DIR")
	if dataDir == "" {
		return nil, errors.New("BOORU_DATA_DIR environment variable not set")
	}

	return &Client{
		BaseURL:    strings.TrimRight(baseURL, "/"),
		APIToken:   apiToken,
		DataDir:    dataDir,
		HTTPClient: &http.Client{Timeout: 30 * time.Second},
	}, nil
}

func (c *Client) UploadPost(ctx context.Context, item scraper.PostItem) error {
	req, err := c.buildUploadRequest(ctx, item)
	if err != nil {
		return err
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Token "+c.APIToken)

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		resp, _ := io.ReadAll(resp.Body)
		return errors.New(string(resp))
	}
	return nil

}

func (c *Client) buildUploadRequest(ctx context.Context, item scraper.PostItem) (*http.Request, error) {
	endpoint := c.BaseURL + "api/posts/"

	if len(item.FileBytes) > 0 {
		return buildMultipartRequest(ctx, endpoint, item)
	}
	if item.ContentURL == "" {
		return nil, errors.New("no content url provided")
	}
	// *image of anthony mackie* j(SON)
	return buildJSONRequest(ctx, endpoint, item)
}
func buildMultipartRequest(ctx context.Context, endpoint string, item scraper.PostItem) (*http.Request, error) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)

	metabytes, err := json.Marshal(postMetadata{
		Tags:   item.Tags,
		Safety: item.Safety,
		Source: item.Source,
	})
	if err != nil {
		return nil, err
	}
	if err := writer.WriteField("metadata", string(metabytes)); err != nil {
		return nil, err
	}
	filename := filepath.Base(item.Filename)
	if filename == "" || filename == "." || filename == ".." || filename == string(filepath.Separator) {
		filename = "upload.jpg"
	}
	part, err := writer.CreateFormFile("content", filename)
	if err != nil {
		return nil, err
	}
	if _, err := part.Write(item.FileBytes); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	return req, nil
}
func buildJSONRequest(ctx context.Context, endpoint string, item scraper.PostItem) (*http.Request, error) {
	payload, err := json.Marshal(postMetadata{
		Tags:       item.Tags,
		Safety:     item.Safety,
		Source:     item.Source,
		ContentURL: item.ContentURL,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	return req, nil
}

func (c *Client) GetUnsyncedFiles(isUploaded func(string) bool) ([]FileItem, error) {
	if _, err := os.Stat(c.DataDir); err != nil {
		return nil, err
	}
	var results []FileItem
	err := filepath.WalkDir(c.DataDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if strings.Contains(path, "generated-thumbnails") {
			return nil
		}
		if !isSupportedMedia(path) || isUploaded(path) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}

		results = append(results, FileItem{Path: path, Size: info.Size()})
		return nil
	})
	return results, err

}

func isSupportedMedia(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return true
	default:
		return false
	}
}
