package provider

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const codexRefreshEndpoint = "https://auth.openai.com/oauth/token"

// codexAuthFile matches the structure of ~/.codex/auth.json
type codexAuthFile struct {
	OPENAIAPIKey *string `json:"OPENAI_API_KEY"`
	Tokens       struct {
		IDToken      string `json:"id_token"`
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		AccountID    string `json:"account_id"`
	} `json:"tokens"`
	LastRefresh string `json:"last_refresh"`
}

// OAuthTokenManager loads and auto-refreshes a codex OAuth token.
type OAuthTokenManager struct {
	mu       sync.Mutex
	filePath string
	token    string    // current access_token
	expiry   time.Time // expiry parsed from JWT
}

func NewOAuthTokenManager(authFile string) *OAuthTokenManager {
	expanded := expandHome(authFile)
	m := &OAuthTokenManager{filePath: expanded}
	if err := m.load(); err != nil {
		log.Printf("oauth: load %s failed: %v", expanded, err)
	}
	return m
}

// AccountID extracts the chatgpt_account_id from the stored access token JWT.
func (m *OAuthTokenManager) AccountID() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	claims, err := jwtPayload(m.token)
	if err != nil {
		return ""
	}
	auth, _ := claims["https://api.openai.com/auth"].(map[string]interface{})
	id, _ := auth["chatgpt_account_id"].(string)
	return id
}

func (m *OAuthTokenManager) Token() (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	// Refresh if expiring within 5 minutes
	if time.Now().Add(5 * time.Minute).After(m.expiry) {
		log.Printf("oauth: token expiring at %s, refreshing", m.expiry.Format(time.RFC3339))
		if err := m.refresh(); err != nil {
			// Refresh failed: try reloading from disk (user may have re-authed)
			log.Printf("oauth: refresh failed (%v), reloading from disk", err)
			if err2 := m.load(); err2 != nil {
				return "", fmt.Errorf("oauth: token expired and refresh failed: %w", err)
			}
			// Re-check after reload
			if time.Now().Add(5 * time.Minute).After(m.expiry) {
				return "", fmt.Errorf("oauth: token still expired after reload")
			}
		}
	}
	return m.token, nil
}

func (m *OAuthTokenManager) load() error {
	data, err := os.ReadFile(m.filePath)
	if err != nil {
		return err
	}
	var auth codexAuthFile
	if err := json.Unmarshal(data, &auth); err != nil {
		return fmt.Errorf("parse: %w", err)
	}
	if auth.Tokens.AccessToken == "" {
		return fmt.Errorf("access_token empty")
	}
	expiry, err := jwtExpiry(auth.Tokens.AccessToken)
	if err != nil {
		return fmt.Errorf("jwt expiry: %w", err)
	}
	m.token = auth.Tokens.AccessToken
	m.expiry = expiry
	log.Printf("oauth: loaded token from %s (expires %s)", m.filePath, expiry.Format(time.RFC3339))
	return nil
}

func (m *OAuthTokenManager) refresh() error {
	data, err := os.ReadFile(m.filePath)
	if err != nil {
		return err
	}
	var auth codexAuthFile
	if err := json.Unmarshal(data, &auth); err != nil {
		return err
	}
	if auth.Tokens.RefreshToken == "" {
		return fmt.Errorf("no refresh_token")
	}

	// Extract client_id from access_token JWT payload
	clientID, err := jwtClaim(auth.Tokens.AccessToken, "client_id")
	if err != nil {
		return fmt.Errorf("extract client_id: %w", err)
	}

	resp, err := http.PostForm(codexRefreshEndpoint, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {auth.Tokens.RefreshToken},
		"client_id":     {clientID},
	})
	if err != nil {
		return fmt.Errorf("refresh request: %w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		return fmt.Errorf("refresh %d: %s", resp.StatusCode, body)
	}

	var result struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		IDToken      string `json:"id_token"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return err
	}
	if result.AccessToken == "" {
		return fmt.Errorf("empty access_token in refresh response")
	}

	expiry, err := jwtExpiry(result.AccessToken)
	if err != nil {
		return err
	}

	// Persist updated tokens to disk
	auth.Tokens.AccessToken = result.AccessToken
	if result.RefreshToken != "" {
		auth.Tokens.RefreshToken = result.RefreshToken
	}
	if result.IDToken != "" {
		auth.Tokens.IDToken = result.IDToken
	}
	auth.LastRefresh = time.Now().UTC().Format(time.RFC3339Nano)

	updated, _ := json.MarshalIndent(auth, "", "    ")
	_ = os.WriteFile(m.filePath, updated, 0600)

	m.token = result.AccessToken
	m.expiry = expiry
	log.Printf("oauth: token refreshed (expires %s)", expiry.Format(time.RFC3339))
	return nil
}

// ─── JWT helpers ──────────────────────────────────────────────────────────────

func jwtPayload(token string) (map[string]interface{}, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("invalid JWT format")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("base64 decode: %w", err)
	}
	var claims map[string]interface{}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, err
	}
	return claims, nil
}

func jwtExpiry(token string) (time.Time, error) {
	claims, err := jwtPayload(token)
	if err != nil {
		return time.Time{}, err
	}
	exp, ok := claims["exp"].(float64)
	if !ok {
		return time.Time{}, fmt.Errorf("exp claim missing")
	}
	return time.Unix(int64(exp), 0), nil
}

func jwtClaim(token, key string) (string, error) {
	claims, err := jwtPayload(token)
	if err != nil {
		return "", err
	}
	v, ok := claims[key].(string)
	if !ok {
		return "", fmt.Errorf("claim %q not found or not string", key)
	}
	return v, nil
}

func expandHome(path string) string {
	if strings.HasPrefix(path, "~/") {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, path[2:])
	}
	return path
}
