package ccp

import (
	"os"
	"path/filepath"
)

// Home returns the CCP home directory (~/.ccp by default).
func Home() string {
	if v := os.Getenv("CCP_HOME"); v != "" {
		return v
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".ccp")
}

// SessionDir returns the directory for a specific session.
func SessionDir(sessionID string) string {
	return filepath.Join(Home(), "sessions", sessionID)
}

// ModelFile returns the model override file path for a session.
func ModelFile(sessionID string) string {
	return filepath.Join(SessionDir(sessionID), "model")
}

// DumpsDir returns the dumps directory for a session.
func DumpsDir(sessionID string) string {
	return filepath.Join(SessionDir(sessionID), "dumps")
}

// LogDir returns the shared log directory.
func LogDir() string {
	return filepath.Join(Home(), "logs")
}

// ConfigFile returns the config file path.
func ConfigFile() string {
	return filepath.Join(Home(), "config.json")
}

// SourceFile returns the path to the source pointer file.
func SourceFile() string {
	return filepath.Join(Home(), "source")
}

// BinDir returns the binary directory.
func BinDir() string {
	return filepath.Join(Home(), "bin")
}

// Init creates the ~/.ccp/ directory structure and records the source path.
func Init(sourceDir string) error {
	dirs := []string{
		Home(),
		filepath.Join(Home(), "sessions"),
		LogDir(),
		BinDir(),
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0755); err != nil {
			return err
		}
	}
	if sourceDir != "" {
		if err := os.WriteFile(SourceFile(), []byte(sourceDir), 0644); err != nil {
			return err
		}
	}
	return nil
}

// EnsureSessionDir creates the session directory structure.
func EnsureSessionDir(sessionID string) {
	os.MkdirAll(DumpsDir(sessionID), 0755)
}
