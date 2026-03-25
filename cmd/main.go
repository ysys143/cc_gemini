package main

import (
	"cc-proxy/internal/config"
	"cc-proxy/internal/provider"
	"cc-proxy/internal/router"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
)

func main() {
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

	if len(os.Args) > 1 && os.Args[1] == "--set-model" {
		port := 9099
		if v := os.Getenv("CC_PROXY_PORT"); v != "" {
			fmt.Sscanf(v, "%d", &port)
		}
		f := fmt.Sprintf("/tmp/cc-proxy-%d-model", port)
		if len(os.Args) < 3 || os.Args[2] == "" {
			os.Remove(f)
			fmt.Printf("model override cleared\n")
		} else {
			os.WriteFile(f, []byte(os.Args[2]), 0644)
			fmt.Printf("model override -> %s\n", os.Args[2])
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

	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("config: %v", err)
	}

	var providers []provider.Provider
	for _, pc := range cfg.Providers {
		// anthropic provider uses forward-auth (no API key needed)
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

	r := router.New(providers, cfg.Port)
	mux := http.NewServeMux()
	r.Register(mux)

	addr := fmt.Sprintf("127.0.0.1:%d", cfg.Port)
	log.Printf("claude-code-proxy listening on %s", addr)
	if err := http.ListenAndServe(addr, mux); err != nil {
		log.Fatalf("server: %v", err)
	}
}
