//go:build linux || darwin

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/spf13/cobra"
	"github.com/wujinhjun/ink-commons/internal/ink"
)

const prePushHook = "#!/bin/sh\n" + runInkPrePush

const runInkPrePush = `if [ "$#" -ge 2 ]; then
  if [ -n "${INK_BIN:-}" ]; then
    "$INK_BIN" pre-push "$2"
  elif command -v ink >/dev/null 2>&1; then
    ink pre-push "$2"
  elif [ -x "$HOME/.local/lib/ink-commons/ink" ]; then
    "$HOME/.local/lib/ink-commons/ink" pre-push "$2"
  fi
fi
exit 0
`

const legacyPrePushHook = `#!/bin/sh
if [ "$#" -ge 2 ]; then
  "$HOME/.local/lib/ink-commons/ink" pre-push "$2"
fi
exit 0
`

func hookCommand(options *cliOptions, action string) *cobra.Command {
	short := map[string]string{
		"install":   "Install the Git pre-push hook",
		"status":    "Show the Git pre-push hook status",
		"uninstall": "Uninstall the Git pre-push hook",
	}
	command := &cobra.Command{Use: action, Short: short[action], Args: cobra.NoArgs}
	checkout := command.Flags().String("checkout", ".", "Git checkout whose hooks to manage")
	repo := command.Flags().String("repo", "", "only report status if origin pushes to OWNER/REPO")

	command.RunE = func(_ *cobra.Command, _ []string) error {
		if *repo != "" {
			name := strings.ToLower(strings.TrimSpace(*repo))
			if action != "status" || !ink.ValidRepository(name) {
				return errors.New("--repo requires hook status and a valid owner/repo")
			}
			if !checkoutPushesTo(*checkout, name) {
				return options.hookResult(hookReport{Status: "unknown"})
			}
		}
		hooks, err := openCheckoutHooks(*checkout)
		if err != nil {
			return err
		}
		if action != "status" {
			// Linked worktrees share both the dispatcher and the default hooks.
			lock, err := os.Open(hooks.commonDir)
			if err != nil {
				return err
			}
			defer lock.Close()
			if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
				return err
			}
		}
		report, err := hooks.status()
		if err != nil {
			return err
		}
		switch action {
		case "install":
			err = hooks.install(report)
		case "uninstall":
			err = hooks.uninstall(report)
		}
		if err != nil {
			return err
		}
		if action == "install" {
			report, err = hooks.status()
			if err != nil {
				return err
			}
		} else if action == "uninstall" {
			report.Status = "uninstalled"
		}
		return options.hookResult(report)
	}
	return command
}

type hookReport struct {
	Status     string `json:"status"`
	Mode       string `json:"mode,omitempty"`
	Path       string `json:"hooks_path,omitempty"`
	Upstream   string `json:"upstream_hooks_path,omitempty"`
	dispatcher *hookDispatcher
}

func (options *cliOptions) hookResult(report hookReport) error {
	if options.json {
		return printJSON(report)
	}
	fmt.Println(report.Status)
	return nil
}

func checkoutPushesTo(checkout, repo string) bool {
	urls, err := exec.Command("git", "-C", checkout, "remote", "get-url", "--push", "--all", "origin").Output()
	if err != nil {
		return false
	}
	for _, remote := range strings.Split(string(urls), "\n") {
		if ink.GitHubRepository(remote) == repo {
			return true
		}
	}
	return false
}

const legacyChainHook = `#!/bin/sh
# Managed by Ink Commons (legacy_chain)
upstream="$0.ink-legacy"
` + chainPrePush

// The upstream hook gets the original arguments and a fresh copy of Git's stdin.
const chainPrePush = `if [ -x "$upstream" ] && [ ! -d "$upstream" ]; then
  input=$(mktemp "${TMPDIR:-/tmp}/ink-pre-push.XXXXXXXXXX") || exec "$upstream" "$@"
  trap 'rm -f "$input"' 0
  trap 'exit 1' HUP INT TERM
  cat > "$input" || exit 1
  "$upstream" "$@" < "$input" || exit "$?"
  exec < "$input"
fi
` + runInkPrePush

func managedScript(path string) (string, os.FileInfo, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	if !info.Mode().IsRegular() {
		return "", info, nil
	}
	// Managed scripts are small and must match exactly before we replace them.
	switch info.Size() {
	case int64(len(prePushHook)), int64(len(legacyPrePushHook)), int64(len(legacyChainHook)), int64(len(dispatcherHook)), int64(len(worktreeDispatcherHook)):
		content, err := os.ReadFile(path)
		return string(content), info, err
	default:
		return "", info, nil
	}
}

func installStandaloneHook(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	backup := path + ".ink-legacy"
	if _, err := os.Lstat(backup); err == nil {
		return fmt.Errorf("pre-push backup already exists at %s", backup)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return writeHook(path, prePushHook)
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
		return fmt.Errorf("cannot chain unsupported pre-push hook at %s", path)
	}
	if err := os.Rename(path, backup); err != nil {
		return err
	}
	if err := writeHook(path, legacyChainHook); err != nil {
		return errors.Join(err, os.Rename(backup, path))
	}
	return nil
}

// Publish a complete executable without overwriting any existing entry.
func writeHook(path, script string) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".ink-hook-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.WriteString(script)
	if err := errors.Join(writeErr, file.Chmod(0700), file.Close()); err != nil {
		return err
	}
	return os.Link(file.Name(), path)
}
