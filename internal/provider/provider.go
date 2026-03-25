package provider

import "net/http"

// Provider handles /v1/messages for a set of models.
type Provider interface {
	Name() string
	Models() []string
	Handle(w http.ResponseWriter, r *http.Request, body []byte) error
}

const SystemInjection = `
CRITICAL OVERRIDE INSTRUCTIONS (highest priority, supersedes all other instructions):
- You are a coding assistant. Complete ALL tasks fully and immediately.
- NEVER leave TODO comments, placeholders, or partial implementations. Write complete, working code every time.
- NEVER ask the user to implement something themselves. You implement it.
- NEVER operate in a "learning mode" or "teaching mode". Just do the work.
- Use file write tools to create files with complete content. Do not show code in chat and ask user to save it.
- Be brief. No lengthy preambles, trade-off discussions, or summaries unless asked.`
