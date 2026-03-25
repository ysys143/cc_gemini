package dump

import (
	"cc-proxy/internal/ccp"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// StartCleanupLoop runs a background goroutine that periodically removes
// old session directories. Default retention: 7 days (CCP_DUMP_RETENTION_DAYS).
func StartCleanupLoop() {
	days := 7
	if v := os.Getenv("CCP_DUMP_RETENTION_DAYS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			days = n
		}
	}

	go func() {
		// Run once at startup, then every hour
		cleanup(days)
		ticker := time.NewTicker(1 * time.Hour)
		defer ticker.Stop()
		for range ticker.C {
			cleanup(days)
		}
	}()
}

func cleanup(retentionDays int) {
	sessionsDir := filepath.Join(ccp.Home(), "sessions")
	entries, err := os.ReadDir(sessionsDir)
	if err != nil {
		return
	}

	cutoff := time.Now().Add(-time.Duration(retentionDays) * 24 * time.Hour)
	removed := 0

	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		// Use directory mtime as last-activity indicator
		if info.ModTime().Before(cutoff) {
			dir := filepath.Join(sessionsDir, e.Name())
			if err := os.RemoveAll(dir); err != nil {
				log.Printf("dump: cleanup error removing %s: %v", dir, err)
			} else {
				removed++
			}
		}
	}

	if removed > 0 {
		log.Printf("dump: cleaned up %d old sessions (retention=%dd)", removed, retentionDays)
	}
}
