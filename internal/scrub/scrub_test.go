package scrub

import (
	"os"
	"testing"
)

func TestScrubRestore(t *testing.T) {
	r := &Registry{
		forward: make(map[string]string),
		reverse: make(map[string]string),
	}

	os.Setenv("GEMINI_API_KEY", "AIzaSy-real-gemini-key-xyz")
	os.Setenv("MY_CUSTOM_TOKEN", "sk-custom-bearer-token-abcdef1234")
	os.Setenv("CC_PROXY_SCRUB_ENVS", "MY_CUSTOM_TOKEN")

	r.RegisterEnv("GEMINI_API_KEY")
	n := r.RegisterAllFromEnv()
	t.Logf("registered %d total, %d from env scan", r.Len(), n)

	body := []byte(`{"messages":[{"content":"key AIzaSy-real-gemini-key-xyz token sk-custom-bearer-token-abcdef1234"}]}`)
	scrubbed := r.Scrub(body)
	t.Logf("scrubbed: %s", scrubbed)

	if string(scrubbed) == string(body) {
		t.Error("scrub had no effect")
	}

	restored := r.Restore(scrubbed)
	if string(restored) != string(body) {
		t.Errorf("restore mismatch:\n  got:  %s\n  want: %s", restored, body)
	}
	t.Logf("restored: %s", restored)
}
