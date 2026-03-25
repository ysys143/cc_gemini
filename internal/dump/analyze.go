package dump

import (
	"embed"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

//go:embed template.html
var templateFS embed.FS

type dumpEntry struct {
	Data     json.RawMessage `json:"data"`
	Size     int64           `json:"size"`
	Response json.RawMessage `json:"response"`
}

// GenerateHTML reads all dump files from dumpsDir and writes a self-contained
// HTML viewer to outputPath. This is the Go port of analyze.py.
func GenerateHTML(dumpsDir, outputPath string) error {
	entries, err := os.ReadDir(dumpsDir)
	if err != nil {
		return err
	}

	dumps := make(map[string]*dumpEntry)
	var keys []string

	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, "-req.json") {
			continue
		}

		reqPath := filepath.Join(dumpsDir, name)
		reqData, err := os.ReadFile(reqPath)
		if err != nil {
			continue
		}
		info, err := os.Stat(reqPath)
		if err != nil {
			continue
		}

		entry := &dumpEntry{
			Data: json.RawMessage(reqData),
			Size: info.Size(),
		}

		// Load matching response file
		resName := strings.Replace(name, "-req.json", "-res.json", 1)
		resPath := filepath.Join(dumpsDir, resName)
		if resData, err := os.ReadFile(resPath); err == nil {
			entry.Response = json.RawMessage(resData)
		}

		dumps[name] = entry
		keys = append(keys, name)
	}

	if len(dumps) == 0 {
		return nil // nothing to generate
	}

	sort.Strings(keys)

	// Build ordered map for JSON
	orderedDumps := make(map[string]*dumpEntry, len(keys))
	for _, k := range keys {
		orderedDumps[k] = dumps[k]
	}

	dumpsJSON, err := json.Marshal(orderedDumps)
	if err != nil {
		return err
	}

	tmpl, err := templateFS.ReadFile("template.html")
	if err != nil {
		return err
	}

	html := strings.Replace(string(tmpl), "%%DUMPS_JSON%%", string(dumpsJSON), 1)

	if err := os.WriteFile(outputPath, []byte(html), 0644); err != nil {
		return err
	}

	log.Printf("dump: generated %s (%d requests)", outputPath, len(dumps))
	return nil
}
