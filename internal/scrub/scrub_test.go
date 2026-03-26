package scrub

import (
	"os"
	"testing"
)

func newReg() *Registry {
	return &Registry{forward: make(map[string]string), reverse: make(map[string]string)}
}

func TestScrubRestore(t *testing.T) {
	r := newReg()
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

// TestRealisticKeys simulates a user pasting real-looking API keys in a message.
func TestRealisticKeys(t *testing.T) {
	cases := []struct {
		name string
		key  string
	}{
		{"GEMINI_API_KEY", "FAKE-AIzaSyD-abc123def456ghi789jklmno0123-TEST"},
		{"OPENAI_API_KEY", "FAKE-openai-proj-abc123XYZdef456uvwxyz789-TEST"},
		{"ANTHROPIC_API_KEY", "FAKE-ant-api03-abc123def456ghi789jklmno0123-TEST"},
		{"GITHUB_TOKEN", "FAKE-ghp-abc123def456ghi789jklmnopqrstuv-TEST"},
		{"AWS_SECRET_ACCESS_KEY", "FAKE-wJalrXUtnFEMI-K7MDENG-bPxRfiCY-TEST"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newReg()
			r.Register(c.name, c.key) // register directly, no env scan

			msg := "내 키는 " + c.key + " 이거야. 이걸로 API 호출해줘."
			scrubbed := string(r.Scrub([]byte(msg)))
			t.Logf("in:  %s", msg)
			t.Logf("out: %s", scrubbed)

			if scrubbed == msg {
				t.Errorf("key not scrubbed for %s (len=%d)", c.name, len(c.key))
			}
			restored := string(r.Restore([]byte(scrubbed)))
			if restored != msg {
				t.Errorf("restore failed:\n  got:  %s\n  want: %s", restored, msg)
			}
		})
	}
}

// TestRegisterAllFromEnv verifies pattern-based env var discovery.
func TestRegisterAllFromEnv(t *testing.T) {
	r := newReg()
	os.Setenv("_TEST_SCRUB_API_KEY", "test-api-key-value-abcdefgh12345678")
	os.Setenv("_TEST_SCRUB_TOKEN", "test-bearer-token-abcdefgh12345678")
	os.Setenv("_TEST_SCRUB_SHORT", "tiny") // should be skipped (< 16 chars)
	defer func() {
		os.Unsetenv("_TEST_SCRUB_API_KEY")
		os.Unsetenv("_TEST_SCRUB_TOKEN")
		os.Unsetenv("_TEST_SCRUB_SHORT")
	}()

	r.RegisterAllFromEnv()

	if r.forward["test-api-key-value-abcdefgh12345678"] == "" {
		t.Error("_TEST_SCRUB_API_KEY not registered")
	}
	if r.forward["test-bearer-token-abcdefgh12345678"] == "" {
		t.Error("_TEST_SCRUB_TOKEN not registered")
	}
	if r.forward["tiny"] != "" {
		t.Error("short value should not be registered")
	}
}
