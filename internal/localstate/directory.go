package localstate

import (
	"os"
	"path/filepath"
)

// Directory resolves the daemon data path shared by its local clients.
func Directory(override string) (string, error) {
	if override != "" {
		return filepath.Abs(override)
	}
	if path := os.Getenv("INK_DATA_DIR"); path != "" {
		return filepath.Abs(path)
	}
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, "ink-commons"), nil
}
