package main

import (
	"cc-proxy/internal/ccp"
	"cc-proxy/internal/config"
	"cc-proxy/internal/dump"
	"cc-proxy/internal/provider"
	"cc-proxy/internal/router"
	"cc-proxy/internal/scrub"
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Injected at build time via -ldflags
var (
	Version   = "dev"
	GitCommit = "unknown"
)

func main() {
	// --version
	if len(os.Args) > 1 && (os.Args[1] == "--version" || os.Args[1] == "-v") {
		fmt.Printf("claude-code-proxy %s (%s)\n", Version, GitCommit)
		return
	}

	// --init: create ~/.ccp/ directory structure
	if len(os.Args) > 1 && os.Args[1] == "--init" {
		sourceDir, _ := os.Getwd()
		if len(os.Args) > 2 {
			sourceDir = os.Args[2]
		}
		if abs, err := filepath.Abs(sourceDir); err == nil {
			sourceDir = abs
		}
		if err := ccp.Init(sourceDir); err != nil {
			fmt.Fprintf(os.Stderr, "init: %v\n", err)
			os.Exit(1)
		}
		ccpCfg := ccp.ConfigFile()
		if _, err := os.Stat(ccpCfg); os.IsNotExist(err) {
			src := filepath.Join(sourceDir, "providers.json")
			if data, err := os.ReadFile(src); err == nil {
				os.WriteFile(ccpCfg, data, 0644)
				fmt.Printf("config: %s → %s\n", src, ccpCfg)
			}
		}
		// Install launcher: symlink claude-code-proxy.sh → ~/.ccp/bin/claude-code-proxy
		wrapperSrc := filepath.Join(sourceDir, "claude-code-proxy.sh")
		wrapperDst := filepath.Join(ccp.BinDir(), "claude-code-proxy")
		if _, err := os.Stat(wrapperSrc); err == nil {
			os.Chmod(wrapperSrc, 0755)
			os.Remove(wrapperDst)
			if err := os.Symlink(wrapperSrc, wrapperDst); err != nil {
				fmt.Printf("warning: could not install launcher: %v\n", err)
			} else {
				fmt.Printf("launcher: %s → %s\n", wrapperDst, wrapperSrc)
			}
		}
		// Remove old claude symlink if present
		oldClaude := filepath.Join(ccp.BinDir(), "claude")
		if _, err := os.Lstat(oldClaude); err == nil {
			os.Remove(oldClaude)
			fmt.Printf("removed: %s\n", oldClaude)
		}
		fmt.Printf("initialized %s\n", ccp.Home())
		return
	}

	// --info-for <model-name>: output provider type, base_url, api_key_env for a given model
	if len(os.Args) > 1 && os.Args[1] == "--info-for" {
		if len(os.Args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: --info-for <model-name>")
			os.Exit(1)
		}
		modelName := os.Args[2]
		cfg, err := config.Load()
		if err != nil {
			fmt.Fprintf(os.Stderr, "config: %v\n", err)
			os.Exit(1)
		}
		for _, pc := range cfg.Providers {
			for _, m := range pc.Models {
				if m == modelName {
					fmt.Printf("CCP_TYPE=%s\n", pc.Type)
					fmt.Printf("CCP_BASE_URL=%s\n", pc.BaseURL)
					fmt.Printf("CCP_KEY_ENV=%s\n", pc.APIKeyEnv)
					return
				}
			}
		}
		fmt.Printf("CCP_TYPE=unknown\n")
		os.Exit(1)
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

	// Validate config before starting
	if err := cfg.Validate(); err != nil {
		log.Fatalf("config validation: %v", err)
	}

	// Initialize providers via registry
	var providers []provider.Provider
	for _, pc := range cfg.Providers {
		// Resolve API key (anthropic type doesn't need one)
		apiKey := ""
		if pc.APIKeyEnv != "" {
			apiKey = os.Getenv(pc.APIKeyEnv)
			if apiKey == "" && pc.Type != "anthropic" {
				log.Printf("warning: %s not set, skipping provider %s", pc.APIKeyEnv, pc.Name)
				continue
			}
		}

		p, err := provider.Create(pc.Type, pc, apiKey)
		if err != nil {
			log.Printf("warning: %v, skipping provider %s", err, pc.Name)
			continue
		}
		providers = append(providers, p)
		log.Printf("registered %s provider: %s (%d models)", pc.Type, pc.Name, len(pc.Models))
	}

	if len(providers) == 0 {
		log.Fatal("no providers configured — set at least one API key (GEMINI_API_KEY, ZHIPU_API_KEY, ALIBABA_API_KEY)")
	}

	// Register secrets in scrub registry so they are redacted from request bodies
	// and restored in responses before reaching the client.
	for _, pc := range cfg.Providers {
		if pc.APIKeyEnv != "" {
			scrub.Global.RegisterEnv(pc.APIKeyEnv)
		}
		if pc.AuthFile != "" {
			if err := scrub.Global.RegisterFromFile(pc.Name, pc.AuthFile); err != nil {
				log.Printf("scrub: could not read auth_file for %s: %v", pc.Name, err)
			}
		}
	}
	// Scan all env vars matching *_KEY, *_TOKEN, *_SECRET, etc.
	scrub.Global.RegisterAllFromEnv()
	log.Printf("scrub: registered %d secret(s)", scrub.Global.Len())

	// Start dump cleanup loop
	dump.StartCleanupLoop()

	r := router.New(providers, cfg.Port)
	mux := http.NewServeMux()
	r.Register(mux)

	// Graceful shutdown
	addr := fmt.Sprintf("127.0.0.1:%d", cfg.Port)
	server := &http.Server{Addr: addr, Handler: mux}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go func() {
		log.Printf("claude-code-proxy %s listening on %s", Version, addr)
		if err := server.ListenAndServe(); err != http.ErrServerClosed {
			log.Fatalf("server: %v", err)
		}
	}()

	<-ctx.Done()
	log.Println("shutting down gracefully...")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		log.Printf("shutdown error: %v", err)
	}
	log.Println("stopped")
}
