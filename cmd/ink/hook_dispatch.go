//go:build linux || darwin

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

const dispatcherHook = `#!/bin/sh
# Managed by Ink Commons (dispatcher)
[ "${INK_HOOK_DISPATCHING:-}" = 1 ] && exit 0
INK_HOOK_DISPATCHING=1
export INK_HOOK_DISPATCHING
hook=${0##*/}
upstream=
if configured=$(git config --local --get ink.upstreamHooksPath && printf .); then
  # Strip the sentinel and Git's newline without trimming the value.
  configured=${configured%?}
  configured=${configured%?}
  case "$configured" in
    /*) upstream=$configured/$hook ;;
    ?*) if root=$(git rev-parse --show-toplevel 2>/dev/null || git rev-parse --absolute-git-dir); then
          upstream=$root/$configured/$hook
        fi ;;
  esac
fi
if [ "$hook" != pre-push ]; then
  if [ -x "$upstream" ] && [ ! -d "$upstream" ]; then
    exec "$upstream" "$@"
  fi
  exit 0
fi
` + chainPrePush

var clientHooks = []string{
	"applypatch-msg", "pre-applypatch", "post-applypatch",
	"pre-commit", "pre-merge-commit", "prepare-commit-msg", "commit-msg", "post-commit",
	"pre-rebase", "post-checkout", "post-merge", "pre-push", "pre-auto-gc",
	"post-rewrite", "sendemail-validate", "reference-transaction", "post-index-change",
	"p4-changelist", "p4-prepare-changelist", "p4-post-changelist", "p4-pre-submit",
}

const (
	hooksPathKey      = "core.hooksPath"
	upstreamPathKey   = "ink.upstreamHooksPath"
	upstreamScopeKey  = "ink.upstreamHooksScope"
	upstreamFileKey   = "ink.upstreamHooksWorktreeConfig"
	upstreamSavedKey  = "ink.savedWorktreeHooksPath"
	upstreamLocalKey  = "ink.previousLocalHooksPath"
	dispatcherDirName = "ink-hooks"
	dispatcherScript  = "_dispatch"
)

type checkoutHooks struct {
	checkout   string
	commonDir  string
	dispatcher string
}

func openCheckoutHooks(checkout string) (checkoutHooks, error) {
	hooks := checkoutHooks{checkout: checkout}
	dir, err := hooks.gitPath("--git-common-dir")
	if err != nil {
		return hooks, fmt.Errorf("cannot resolve the checkout's Git common directory: %w", err)
	}
	hooks.commonDir = dir
	hooks.dispatcher = filepath.Join(dir, dispatcherDirName)
	return hooks, nil
}

func (hooks checkoutHooks) git(args ...string) *exec.Cmd {
	return exec.Command("git", append([]string{"-C", hooks.checkout}, args...)...)
}

func (hooks checkoutHooks) gitPath(args ...string) (string, error) {
	output, err := hooks.git(append([]string{"rev-parse", "--path-format=absolute"}, args...)...).Output()
	if err != nil {
		return "", err
	}
	path := strings.TrimSuffix(string(output), "\n")
	if !filepath.IsAbs(path) {
		return "", errors.New("Git returned a non-absolute path")
	}
	return path, nil
}

func (hooks checkoutHooks) status() (hookReport, error) {
	var report hookReport
	path, err := hooks.gitPath("--git-path", "hooks")
	if err != nil {
		return report, fmt.Errorf("cannot resolve the checkout's hooks path: %w", err)
	}
	report.Path = path
	record, err := hooks.config(upstreamPathKey, "--local")
	if err != nil {
		return report, err
	}
	script, _, err := managedScript(filepath.Join(hooks.dispatcher, dispatcherScript))
	if err != nil {
		return report, err
	}
	if record != nil || script == dispatcherHook {
		report.Mode = "dispatcher"
		if record != nil {
			report.Upstream = *record
		}
		switch {
		case !sameHookDirectory(path, hooks.dispatcher):
			report.Status = "hijacked"
		case script == dispatcherHook && executableHook(filepath.Join(path, "pre-push")) &&
			dispatcherEntry(filepath.Join(path, "pre-push")):
			report.Status = "installed"
		default:
			report.Status = "missing"
		}
		return report, nil
	}
	prePush := filepath.Join(path, "pre-push")
	script, info, err := managedScript(prePush)
	if err != nil {
		return report, err
	}
	switch {
	case info == nil:
		report.Status = "missing"
	case !sameHookDirectory(path, filepath.Join(hooks.commonDir, "hooks")):
		report.Status = "unmanaged"
	case script == prePushHook || script == legacyPrePushHook:
		report.Mode = "direct"
	case script == legacyChainHook:
		report.Mode = "legacy_chain"
		if _, err := os.Lstat(prePush + ".ink-legacy"); errors.Is(err, os.ErrNotExist) {
			report.Status = "unmanaged"
		} else if err != nil {
			return report, err
		}
	default:
		report.Status = "unmanaged"
	}
	if report.Status == "" {
		report.Status = "missing"
		if info.Mode()&0100 != 0 {
			report.Status = "installed"
		}
	}
	return report, nil
}

func (hooks checkoutHooks) install(report hookReport) error {
	value, scope, err := hooks.effectiveHooksPath()
	if err != nil {
		return err
	}
	if value != nil || report.Mode == "dispatcher" {
		return hooks.installDispatcher(report, value, scope)
	}
	if report.Status == "installed" {
		return nil
	}
	if report.Mode == "legacy_chain" && report.Status == "unmanaged" {
		return errors.New("cannot repair the Ink pre-push chain without its upstream backup")
	}
	path := filepath.Join(report.Path, "pre-push")
	if report.Mode != "" {
		return os.Chmod(path, 0700)
	}
	return installStandaloneHook(path)
}

func (hooks checkoutHooks) uninstall(report hookReport) error {
	if report.Mode == "dispatcher" {
		return hooks.uninstallDispatcher()
	}
	path := filepath.Join(report.Path, "pre-push")
	switch report.Mode {
	case "legacy_chain":
		if report.Status == "unmanaged" {
			return errors.New("cannot restore the original pre-push hook without its backup")
		}
		return os.Rename(path+".ink-legacy", path)
	case "direct":
		return os.Remove(path)
	}
	return nil
}

func (hooks checkoutHooks) effectiveHooksPath() (*string, string, error) {
	output, err := hooks.git("config", "--show-scope", "-z", "--get", hooksPathKey).Output()
	if configMissing(err) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", fmt.Errorf("read %s: %w", hooksPathKey, err)
	}
	scope, value, ok := strings.Cut(strings.TrimSuffix(string(output), "\x00"), "\x00")
	if !ok {
		return nil, "", errors.New("Git returned an invalid hooks configuration")
	}
	return &value, scope, nil
}

func (hooks checkoutHooks) installDispatcher(report hookReport, value *string, scope string) error {
	local := []string{"--local"}
	var changes []hookConfigChange
	upstream := report.Path
	if sameHookDirectory(report.Path, hooks.dispatcher) || value == nil {
		if report.Upstream == "" {
			return errors.New("cannot resolve the original hooks path for the Ink dispatcher")
		}
		var err error
		upstream, err = hooks.gitPathForHookConfig(report.Upstream)
		if err != nil {
			return err
		}
		if sameHookDirectory(upstream, hooks.dispatcher) {
			return errors.New("the Ink dispatcher cannot be its own upstream")
		}
		if err := hooks.prepareDispatcher(upstream); err != nil {
			return err
		}
		return hooks.changeConfig([]hookConfigChange{{local, hooksPathKey, &hooks.dispatcher}})
	}
	switch scope {
	case "local", "worktree", "global", "system":
	default:
		return fmt.Errorf("cannot replace %s-scope %s", scope, hooksPathKey)
	}
	savedScope, err := hooks.config(upstreamScopeKey, "--local")
	if err != nil {
		return err
	}
	if report.Upstream != *value || savedScope == nil || scope == "worktree" {
		changes = append(changes,
			hookConfigChange{local, upstreamPathKey, value},
			hookConfigChange{local, upstreamScopeKey, &scope},
		)
	}

	var worktreeChange *hookConfigChange
	if scope == "worktree" {
		file, err := hooks.gitPath("--git-path", "config.worktree")
		if err != nil {
			return err
		}
		previous, err := hooks.config(hooksPathKey, "--local")
		if err != nil {
			return err
		}
		// A second install after a worktree-level override must not save
		// the dispatcher's own local value as the original setting.
		switch {
		case previous == nil || *previous != hooks.dispatcher:
			changes = append(changes, hookConfigChange{local, upstreamLocalKey, previous})
		case savedScope != nil && *savedScope == "local":
			changes = append(changes, hookConfigChange{local, upstreamLocalKey, &report.Upstream})
		}
		savedFile, err := hooks.config(upstreamFileKey, "--local")
		if err != nil {
			return err
		}
		if savedFile != nil && *savedFile != file {
			return errors.New("an Ink dispatcher is already managing a different worktree's hooks configuration")
		}
		changes = append(changes,
			hookConfigChange{local, upstreamFileKey, &file},
			hookConfigChange{local, upstreamSavedKey, value},
		)
		worktreeChange = &hookConfigChange{[]string{"--worktree"}, hooksPathKey, nil}
	}

	if err := hooks.prepareDispatcher(upstream); err != nil {
		return err
	}
	changes = append(changes, hookConfigChange{local, hooksPathKey, &hooks.dispatcher})
	if worktreeChange != nil {
		changes = append(changes, *worktreeChange)
	}
	return hooks.changeConfig(changes)
}

func (hooks checkoutHooks) gitPathForHookConfig(path string) (string, error) {
	output, err := hooks.git("-c", hooksPathKey+"="+path,
		"rev-parse", "--path-format=absolute", "--git-path", "hooks").Output()
	if err != nil {
		return "", fmt.Errorf("cannot resolve the upstream hooks directory: %w", err)
	}
	return strings.TrimSuffix(string(output), "\n"), nil
}

func (hooks checkoutHooks) uninstallDispatcher() error {
	local := []string{"--local"}
	upstream, err := hooks.config(upstreamPathKey, "--local")
	if err != nil {
		return err
	}
	scope, err := hooks.config(upstreamScopeKey, "--local")
	if err != nil {
		return err
	}
	file, err := hooks.config(upstreamFileKey, "--local")
	if err != nil {
		return err
	}
	var changes []hookConfigChange
	switch {
	case upstream != nil && scope != nil:
		switch *scope {
		case "local":
			changes = append(changes, hookConfigChange{local, hooksPathKey, upstream})
		case "global", "system":
			changes = append(changes, hookConfigChange{local, hooksPathKey, nil})
		case "worktree":
			if file == nil {
				return errors.New("cannot restore the original worktree hooks configuration")
			}
			previous, err := hooks.config(upstreamLocalKey, "--local")
			if err != nil {
				return err
			}
			changes = append(changes, hookConfigChange{local, hooksPathKey, previous})
		default:
			return fmt.Errorf("cannot restore %s-scope %s", *scope, hooksPathKey)
		}
	case upstream != nil || scope != nil:
		return errors.New("cannot restore hooksPath without the complete Ink dispatcher configuration")
	default:
		path, err := hooks.gitPath("--git-path", "hooks")
		if err != nil {
			return err
		}
		if sameHookDirectory(path, hooks.dispatcher) {
			return errors.New("cannot restore hooksPath without the original Ink dispatcher configuration")
		}
	}
	if file != nil {
		// Restore the checkout that supplied the worktree override, even
		// when uninstall is run elsewhere. A pruned worktree is gone.
		if _, err := os.Stat(filepath.Dir(*file)); err == nil {
			saved, err := hooks.config(upstreamSavedKey, "--local")
			if err != nil {
				return err
			}
			if saved == nil {
				return errors.New("cannot restore the original worktree hooks path")
			}
			changes = append(changes, hookConfigChange{[]string{"--file", *file}, hooksPathKey, saved})
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	for _, key := range []string{upstreamPathKey, upstreamScopeKey, upstreamFileKey, upstreamLocalKey, upstreamSavedKey} {
		changes = append(changes, hookConfigChange{local, key, nil})
	}
	if err := hooks.changeConfig(changes); err != nil {
		return err
	}
	return hooks.removeDispatcher()
}

func sameHookDirectory(path, other string) bool {
	if filepath.Clean(path) == filepath.Clean(other) {
		return true
	}
	a, errA := os.Stat(path)
	b, errB := os.Stat(other)
	return errA == nil && errB == nil && os.SameFile(a, b)
}

func executableHook(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode()&0111 != 0
}

func dispatcherEntry(path string) bool {
	target, err := os.Readlink(path)
	return err == nil && target == dispatcherScript
}

func (hooks checkoutHooks) prepareDispatcher(upstream string) error {
	err := os.Mkdir(hooks.dispatcher, 0755)
	main := filepath.Join(hooks.dispatcher, dispatcherScript)
	switch {
	case err == nil:
		if sameHookDirectory(upstream, hooks.dispatcher) {
			return errors.Join(errors.New("the Ink dispatcher cannot be its own upstream"), os.Remove(hooks.dispatcher))
		}
		if err := writeHook(main, dispatcherHook); err != nil {
			return errors.Join(err, os.Remove(hooks.dispatcher))
		}
	case errors.Is(err, os.ErrExist):
		info, err := os.Lstat(hooks.dispatcher)
		if err != nil {
			return err
		}
		script, _, err := managedScript(main)
		if err != nil {
			return err
		}
		if !info.IsDir() || script != dispatcherHook {
			return fmt.Errorf("refusing to use unmanaged hooks directory %s", hooks.dispatcher)
		}
		if !executableHook(main) {
			if err := os.Chmod(main, 0700); err != nil {
				return err
			}
		}
	default:
		return err
	}

	names := slices.Clone(clientHooks)
	entries, err := os.ReadDir(upstream)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if name != dispatcherScript && !slices.Contains(names, name) && executableHook(filepath.Join(upstream, name)) {
			names = append(names, name)
		}
	}
	for _, name := range names {
		path := filepath.Join(hooks.dispatcher, name)
		if dispatcherEntry(path) {
			continue
		}
		if err := os.Symlink(dispatcherScript, path); err != nil {
			return fmt.Errorf("create hook dispatcher entry %s: %w", name, err)
		}
	}
	return nil
}

func (hooks checkoutHooks) removeDispatcher() error {
	main := filepath.Join(hooks.dispatcher, dispatcherScript)
	info, err := os.Lstat(hooks.dispatcher)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return nil
	}
	script, _, err := managedScript(main)
	if err != nil || script != dispatcherHook {
		return err
	}
	entries, err := os.ReadDir(hooks.dispatcher)
	if err != nil {
		return err
	}
	unmanaged := false
	for _, entry := range entries {
		path := filepath.Join(hooks.dispatcher, entry.Name())
		if path == main {
			continue
		}
		if !dispatcherEntry(path) {
			unmanaged = true
			continue
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	if err := os.Remove(main); err != nil {
		return err
	}
	if !unmanaged {
		return os.Remove(hooks.dispatcher)
	}
	return nil
}

type hookConfigChange struct {
	location []string
	key      string
	value    *string
}

func configMissing(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == 1
}

func (hooks checkoutHooks) config(key string, location ...string) (*string, error) {
	args := append([]string{"config"}, location...)
	output, err := hooks.git(append(args, "-z", "--get", key)...).Output()
	if configMissing(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", key, err)
	}
	value := strings.TrimSuffix(string(output), "\x00")
	return &value, nil
}

func (hooks checkoutHooks) changeConfig(changes []hookConfigChange) error {
	var applied []hookConfigChange
	for _, change := range changes {
		old, err := hooks.config(change.key, change.location...)
		if err == nil && (old == change.value || (old != nil && change.value != nil && *old == *change.value)) {
			continue
		}
		if err == nil {
			err = hooks.writeConfig(change)
		}
		if err != nil {
			for _, undo := range slices.Backward(applied) {
				err = errors.Join(err, hooks.writeConfig(undo))
			}
			return err
		}
		applied = append(applied, hookConfigChange{change.location, change.key, old})
	}
	return nil
}

func (hooks checkoutHooks) writeConfig(change hookConfigChange) error {
	args := append([]string{"config"}, change.location...)
	if change.value == nil {
		args = append(args, "--unset-all", change.key)
	} else {
		args = append(args, "--replace-all", change.key, *change.value)
	}
	if output, err := hooks.git(args...).CombinedOutput(); err != nil {
		return fmt.Errorf("write %s: %w: %s", change.key, err, strings.TrimSpace(string(output)))
	}
	return nil
}
