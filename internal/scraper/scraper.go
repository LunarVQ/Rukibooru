package scraper

import (
	"context"
	"fmt"
	"time"
)

// PostItem is the minimal contract each site file constructs
type PostItem struct {
	Tags       []string `json:"tags"`
	Safety     string   `json:"safety"`
	Source     string   `json:"source,omitempty"`
	ContentURL string   `json:"content_url,omitempty"`
	FileBytes  []byte   `json:"-"`
	Filename   string   `json:"-"`
}

// Fetcher is the contract each site file implements
type Fetcher func(ctx context.Context) ([]PostItem, error)

// StartLoop ticks on an interval and runs all registered fetchers
func StartLoop(ctx context.Context, interval time.Duration, fetchers []Fetcher, upload func(ctx context.Context, item PostItem) error) {
	fmt.Println("Starting scraper...")

	ticker := time.NewTicker(15 * time.Minute)
	defer ticker.Stop()

	fetchers = []Fetcher{
		FetchDanbooru,
		FetchGelbooru,
		FetchPixiv,
	}

	run := func() {
		for _, fetch := range fetchers {
			items, err := fetch(ctx)
			if err != nil {
				fmt.Println("Fetching error:", err)
				continue
			}
			for _, item := range items {
				if err := upload(ctx, item); err != nil {
					fmt.Println("Uploading error:", err)
				}
			}
		}
	}
	run()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run()
		}
	}
}
