package main

import (
	"bufio"
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"rukibooru/internal/adb"
	"rukibooru/internal/booru"
	"rukibooru/internal/scraper"
	"sort"
	"strings"
	"sync"
	"time"
)

type Manifest struct {
	path     string
	uploaded map[string]bool
	mu       sync.RWMutex
}

func loadManifest(path string) *Manifest {
	m := &Manifest{
		path:     path,
		uploaded: make(map[string]bool),
	}

	file, err := os.Open(path)
	if err != nil {
		return m
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		if line := strings.TrimSpace(scanner.Text()); line != "" {
			m.uploaded[line] = true
		}
	}
	return m
}

func (m *Manifest) isUploaded(filePath string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.uploaded[filePath]

}

func (m *Manifest) markUploaded(filePath string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.uploaded[filePath] {
		return
	}
	m.uploaded[filePath] = true

	file, err := os.OpenFile(m.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		log.Printf("Error opening file %s: %s\n", filePath, err)
		return
	}
	defer file.Close()
	_, _ = file.WriteString(filePath + "\n")

}

func Run(ctx context.Context, fetchers []scraper.Fetcher) error {
	szuruClient, err := booru.NewClientFromEnv()
	if err != nil {
		return err
	}

	pixelDestDir := getEnvOrDefault("PIXEL_DEST_DIR", "/sdcard/DCIM/SzuruBackup/")
	manifestPath := getEnvOrDefault("MANIFEST_PATH", "backed_up_images.txt")
	const batchLimitBytes = int64(10 * 1024 * 1024 * 1024) //10GB buffer, 32GB is the limit

	manifest := loadManifest(manifestPath)
	go scraper.StartLoop(ctx, 15*time.Minute, fetchers, szuruClient.UploadPost)
	log.Println("Orchestrator started")

	for {
		if ctx.Err() != nil {
			log.Println("Orchestrator stopped")
			return nil
		}

		backlog, err := szuruClient.GetUnsyncedFiles(manifest.isUploaded)
		if err != nil {
			log.Printf("Error getting unsynced files: %v. Retrying in 1m...\n", err)
			sleepWithContext(ctx, 1*time.Minute)
			continue
		}

		if len(backlog) == 0 {
			sleepWithContext(ctx, 5*time.Minute)
			continue
		}

		adb.ClearPixel(pixelDestDir)
		_ = exec.Command("adb", "shell", fmt.Sprintf("mkdir -p %s", pixelDestDir)).Run()

		sort.Slice(backlog, func(i, j int) bool {
			return backlog[i].Size > backlog[j].Size
		})

		var batchBytes int64
		pushedCount := 0

		for _, item := range backlog {
			if ctx.Err() != nil {
				break
			}
			adb.PushToPixel(item.Path, pixelDestDir)
			manifest.markUploaded(item.Path)
			batchBytes += item.Size
			pushedCount++
		}
		log.Printf("Pushed %d files (%.2f GB). Waiting 90s... \n", pushedCount, float64(batchBytes)/(1024*1024*1024))
		sleepWithContext(ctx, 90*time.Second)
	}
}

func sleepWithContext(ctx context.Context, timeout time.Duration) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}
func getEnvOrDefault(key, defaultValue string) string {
	if val := os.Getenv(key); val != "" {
		return val
	}
	return defaultValue
}
func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	if err := Run(ctx, nil); err != nil {
		log.Fatalf("Fatal orchestrator error:", err)
	}
}
