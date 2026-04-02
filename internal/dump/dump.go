package dump

import (
	"bytes"
	"cc-proxy/internal/ccp"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var enabled bool

func init() {
	enabled = os.Getenv("CC_PROXY_DUMP") == "1"
	if enabled {
		log.Printf("dump: enabled")
	}
}

// Enabled returns whether dump capture is active.
func Enabled() bool { return enabled }

// ExtractSessionID extracts the session ID from the x-api-key header.
// New format:    "sk-ant-api03-ccp-{session-id}-{padding}" → returns session-id.
// Legacy format: "ccp:{session-id}"                        → returns session-id.
// Falls back to "_default" if no ccp prefix found.
func ExtractSessionID(r *http.Request) string {
	key := r.Header.Get("X-Api-Key")
	if key == "" {
		key = r.Header.Get("Authorization")
		key = strings.TrimPrefix(key, "Bearer ")
	}
	// New format: sk-ant-api03-ccp-{SESSION_ID}-{padding}
	const newPrefix = "sk-ant-api03-ccp-"
	if strings.HasPrefix(key, newPrefix) {
		rest := key[len(newPrefix):]
		if idx := strings.Index(rest, "-"); idx > 0 {
			return rest[:idx]
		}
		return rest
	}
	// Legacy format: ccp:{session-id}
	if strings.HasPrefix(key, "ccp:") {
		return key[4:]
	}
	return "_default"
}

func timestamp() string {
	return time.Now().UTC().Format("2006-01-02T150405.000")
}

func dumpJSON(dir, name string, data interface{}) string {
	path := filepath.Join(dir, name)
	b, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		log.Printf("dump: marshal error: %v", err)
		return ""
	}
	if err := atomicWrite(path, b); err != nil {
		log.Printf("dump: write error: %v", err)
		return ""
	}
	return path
}

// atomicWrite writes data to a temp file then renames it to the target path.
// Prevents half-written files on crash.
func atomicWrite(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, path)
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

func (t *TeeResponseWriter) CapturedBytes() []byte    { return t.buf.Bytes() }
func (t *TeeResponseWriter) CapturedStatus() int      { return t.statusCode }
func (t *TeeResponseWriter) CapturedHeaders() http.Header {
	if len(t.headers) == 0 {
		for k, v := range t.ResponseWriter.Header() {
			t.headers[k] = v
		}
	}
	return t.headers
}

// SaveRequest dumps the request body to a session-specific dumps directory.
func SaveRequest(sessionID string, body []byte) string {
	if !enabled {
		return ""
	}
	ccp.EnsureSessionDir(sessionID)
	dir := ccp.DumpsDir(sessionID)

	ts := timestamp()
	var reqJSON interface{}
	if err := json.Unmarshal(body, &reqJSON); err != nil {
		reqJSON = map[string]string{"_raw": string(body)}
	}
	path := dumpJSON(dir, fmt.Sprintf("%s-req.json", ts), reqJSON)
	if path != "" {
		log.Printf("dump: REQ → %s", filepath.Base(path))
	}
	return ts
}

// SaveResponse dumps the captured response and triggers HTML generation.
func SaveResponse(sessionID, ts string, tw *TeeResponseWriter) {
	if !enabled || ts == "" {
		return
	}

	dir := ccp.DumpsDir(sessionID)
	raw := tw.CapturedBytes()
	status := tw.CapturedStatus()
	headers := tw.CapturedHeaders()

	headerMap := make(map[string]string)
	for k, v := range headers {
		headerMap[k] = strings.Join(v, ", ")
	}

	contentType := headers.Get("Content-Type")
	isSSE := strings.Contains(contentType, "text/event-stream")

	var resData interface{}
	if isSSE {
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

	path := dumpJSON(dir, fmt.Sprintf("%s-res.json", ts), resData)
	if path != "" {
		log.Printf("dump: RES ← %s", filepath.Base(path))
	}

	// Auto-generate HTML viewer
	htmlPath := filepath.Join(ccp.SessionDir(sessionID), "message.html")
	if err := GenerateHTML(dir, htmlPath); err != nil {
		log.Printf("dump: html generation error: %v", err)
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
