package dump

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var (
	enabled  bool
	dumpsDir string
	once     sync.Once
)

func init() {
	once.Do(func() {
		enabled = os.Getenv("CC_PROXY_DUMP") == "1"
		dumpsDir = os.Getenv("CC_PROXY_DUMP_DIR")
		if dumpsDir == "" {
			dumpsDir = filepath.Join(".", "dumps")
		}
		if enabled {
			os.MkdirAll(dumpsDir, 0755)
			log.Printf("dump: enabled → %s", dumpsDir)
		}
	})
}

// Enabled returns whether dump capture is active.
func Enabled() bool { return enabled }

func timestamp() string {
	return time.Now().UTC().Format("2006-01-02T150405.000")
}

func dumpJSON(name string, data interface{}) string {
	path := filepath.Join(dumpsDir, name)
	b, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		log.Printf("dump: marshal error: %v", err)
		return ""
	}
	if err := os.WriteFile(path, b, 0644); err != nil {
		log.Printf("dump: write error: %v", err)
		return ""
	}
	return path
}

// TeeResponseWriter captures everything written to the underlying ResponseWriter.
// It implements http.ResponseWriter and http.Flusher for SSE streaming support.
type TeeResponseWriter struct {
	http.ResponseWriter
	buf        bytes.Buffer
	statusCode int
	headers    http.Header
}

func NewTeeResponseWriter(w http.ResponseWriter) *TeeResponseWriter {
	return &TeeResponseWriter{
		ResponseWriter: w,
		statusCode:     200,
		headers:        make(http.Header),
	}
}

func (t *TeeResponseWriter) WriteHeader(code int) {
	t.statusCode = code
	// Snapshot headers at WriteHeader time
	for k, v := range t.ResponseWriter.Header() {
		t.headers[k] = v
	}
	t.ResponseWriter.WriteHeader(code)
}

func (t *TeeResponseWriter) Write(b []byte) (int, error) {
	t.buf.Write(b)
	return t.ResponseWriter.Write(b)
}

func (t *TeeResponseWriter) Flush() {
	if f, ok := t.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// CapturedBytes returns all bytes written to the response.
func (t *TeeResponseWriter) CapturedBytes() []byte { return t.buf.Bytes() }

// CapturedStatus returns the HTTP status code.
func (t *TeeResponseWriter) CapturedStatus() int { return t.statusCode }

// CapturedHeaders returns snapshot of response headers.
func (t *TeeResponseWriter) CapturedHeaders() http.Header {
	// Also capture final headers if WriteHeader was never explicitly called
	if len(t.headers) == 0 {
		for k, v := range t.ResponseWriter.Header() {
			t.headers[k] = v
		}
	}
	return t.headers
}

// SaveRequest dumps the request body to a JSON file and returns the timestamp key.
func SaveRequest(body []byte) string {
	if !enabled {
		return ""
	}
	ts := timestamp()
	var reqJSON interface{}
	if err := json.Unmarshal(body, &reqJSON); err != nil {
		reqJSON = map[string]string{"_raw": string(body)}
	}
	path := dumpJSON(fmt.Sprintf("%s-req.json", ts), reqJSON)
	if path != "" {
		log.Printf("dump: REQ → %s", path)
	}
	return ts
}

// SaveResponse dumps the captured response to a JSON file.
func SaveResponse(ts string, tw *TeeResponseWriter) {
	if !enabled || ts == "" {
		return
	}

	raw := tw.CapturedBytes()
	status := tw.CapturedStatus()
	headers := tw.CapturedHeaders()

	// Convert headers to map[string]string for JSON
	headerMap := make(map[string]string)
	for k, v := range headers {
		headerMap[k] = strings.Join(v, ", ")
	}

	contentType := headers.Get("Content-Type")
	isSSE := strings.Contains(contentType, "text/event-stream")

	var resData interface{}
	if isSSE {
		// Parse SSE events
		events := parseSSEEvents(string(raw))
		resData = map[string]interface{}{
			"status":  status,
			"headers": headerMap,
			"events":  events,
		}
	} else {
		var bodyJSON interface{}
		if err := json.Unmarshal(raw, &bodyJSON); err != nil {
			bodyJSON = map[string]string{"_raw": string(raw)}
		}
		resData = map[string]interface{}{
			"status":  status,
			"headers": headerMap,
			"body":    bodyJSON,
		}
	}

	path := dumpJSON(fmt.Sprintf("%s-res.json", ts), resData)
	if path != "" {
		log.Printf("dump: RES ← %s", path)
	}
}

func parseSSEEvents(raw string) []interface{} {
	var events []interface{}
	for _, line := range strings.Split(raw, "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		data := line[6:]
		if strings.TrimSpace(data) == "[DONE]" {
			events = append(events, "[DONE]")
			continue
		}
		var parsed interface{}
		if err := json.Unmarshal([]byte(data), &parsed); err != nil {
			events = append(events, data)
		} else {
			events = append(events, parsed)
		}
	}
	return events
}
