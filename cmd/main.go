package main

import (
	"cc-proxy/internal/ccp"
	"cc-proxy/internal/config"
	"cc-proxy/internal/dump"
	"cc-proxy/internal/provider"
	"cc-proxy/internal/router"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	// --init: create ~/.ccp/ directory structure
	if len(os.Args) > 1 && os.Args[1] == "--init" {
		sourceDir, _ := os.Getwd()
		if len(os.Args) > 2 {
			sourceDir = os.Args[2]
		}
		// Resolve to absolute path
		if abs, err := filepath.Abs(sourceDir); err == nil {
			sourceDir = abs
		}
		if err := ccp.Init(sourceDir); err != nil {
			fmt.Fprintf(os.Stderr, "init: %v\n", err)
			os.Exit(1)
		}
		// Copy providers.json → ~/.ccp/config.json if not exists
		ccpCfg := ccp.ConfigFile()
		if _, err := os.Stat(ccpCfg); os.IsNotExist(err) {
			src := filepath.Join(sourceDir, "providers.json")
			if data, err := os.ReadFile(src); err == nil {
				os.WriteFile(ccpCfg, data, 0644)
				fmt.Printf("config: %s → %s\n", src, ccpCfg)
			}
		}
		fmt.Printf("initialized %s\n", ccp.Home())
		return
	}

	if len(os.Args) > 1 && os.Args[1] == "--model-for" {
		if len(os.Args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: --model-for <flag>")
			os.Exit(1)
		}
		cfg, err := config.Load()
		if err != nil {
			fmt.Fprintf(os.Stderr, "config: %v\n", err)
			os.Exit(1)
		}
		flag := strings.TrimLeft(os.Args[2], "-")
		for _, pc := range cfg.Providers {
			if model, ok := pc.Flags[flag]; ok {
				fmt.Println(model)
				return
			}
		}
		fmt.Fprintf(os.Stderr, "unknown flag: %s\n", flag)
		os.Exit(1)
	}

	// --set-model <session-id> <model-name>
	if len(os.Args) > 1 && os.Args[1] == "--set-model" {
		if len(os.Args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: --set-model <session-id> [model-name]")
			os.Exit(1)
		}
		sessionID := os.Args[2]
		ccp.EnsureSessionDir(sessionID)
		f := ccp.ModelFile(sessionID)
		if len(os.Args) < 4 || os.Args[3] == "" {
			os.Remove(f)
			fmt.Printf("model override cleared for session %s\n", sessionID)
		} else {
			os.WriteFile(f, []byte(os.Args[3]), 0644)
			fmt.Printf("model override → %s (session %s)\n", os.Args[3], sessionID)
		}
		return
	}

	if len(os.Args) > 1 && os.Args[1] == "--models" {
		cfg, err := config.Load()
		if err != nil {
			fmt.Fprintf(os.Stderr, "config: %v\n", err)
			os.Exit(1)
		}
		for _, pc := range cfg.Providers {
			for _, m := range pc.Models {
				fmt.Printf("%s\t%s\n", m, pc.Name)
			}
		}
		return
	}

	// --analyze <session-id>: manually generate HTML for a session
	if len(os.Args) > 1 && os.Args[1] == "--analyze" {
		if len(os.Args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: --analyze <session-id>")
			os.Exit(1)
		}
		sessionID := os.Args[2]
		dumpsDir := ccp.DumpsDir(sessionID)
		htmlPath := filepath.Join(ccp.SessionDir(sessionID), "message.html")
		if err := dump.GenerateHTML(dumpsDir, htmlPath); err != nil {
			fmt.Fprintf(os.Stderr, "analyze: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("generated %s\n", htmlPath)
		return
	}

	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("config: %v", err)
	}

	var providers []provider.Provider
	for _, pc := range cfg.Providers {
		if pc.Type == "anthropic" {
			providers = append(providers, provider.NewPassthroughForwardAuth(pc.Name, pc.BaseURL, pc.Models))
			log.Printf("registered anthropic provider (forward-auth): %s (%d models)", pc.Name, len(pc.Models))
			continue
		}
		apiKey := os.Getenv(pc.APIKeyEnv)
		if apiKey == "" {
			log.Printf("warning: %s not set, skipping provider %s", pc.APIKeyEnv, pc.Name)
			continue
		}
		switch pc.Type {
		case "gemini":
			providers = append(providers, provider.NewGemini(pc.Name, pc.BaseURL, apiKey, pc.Models))
			log.Printf("registered gemini provider: %s (%d models)", pc.Name, len(pc.Models))
		case "passthrough":
			providers = append(providers, provider.NewPassthrough(pc.Name, pc.BaseURL, apiKey, pc.Models))
			log.Printf("registered passthrough provider: %s (%d models)", pc.Name, len(pc.Models))
		case "openai":
			if pc.AuthFile != "" {
				providers = append(providers, provider.NewOpenAIWithOAuth(pc.Name, pc.BaseURL, apiKey, pc.AuthFile, pc.Models))
				log.Printf("registered openai provider (oauth): %s (%d models)", pc.Name, len(pc.Models))
			} else {
				providers = append(providers, provider.NewOpenAI(pc.Name, pc.BaseURL, apiKey, pc.Models))
				log.Printf("registered openai provider: %s (%d models)", pc.Name, len(pc.Models))
			}
		default:
			log.Printf("unknown provider type %q, skipping", pc.Type)
		}
	}

	if len(providers) == 0 {
		log.Fatal("no providers configured — set at least one API key (GEMINI_API_KEY, ZHIPU_API_KEY, ALIBABA_API_KEY)")
	}

	// Start dump cleanup loop
	dump.StartCleanupLoop()

	r := router.New(providers, cfg.Port)
	mux := http.NewServeMux()
	r.Register(mux)

	addr := fmt.Sprintf("127.0.0.1:%d", cfg.Port)
	log.Printf("claude-code-proxy listening on %s", addr)
	if err := http.ListenAndServe(addr, mux); err != nil {
		log.Fatalf("server: %v", err)
	}
}
