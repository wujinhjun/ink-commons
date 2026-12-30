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

const dispatcherHook = dispatcherPrefix + "--local" + dispatcherSuffix
const worktreeDispatcherHook = dispatcherPrefix + "--worktree" + dispatcherSuffix

const dispatcherPrefix = `#!/bin/sh
# Managed by Ink Commons (dispatcher)
[ "${INK_HOOK_DISPATCHING:-}" = 1 ] && exit 0
INK_HOOK_DISPATCHING=1
export INK_HOOK_DISPATCHING
hook=${0##*/}
upstream=
if configured=$(git config `
const dispatcherSuffix = ` --type=path --get ink.upstreamHooksPath && printf .); then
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
	hooksPathKey     = "core.hooksPath"
	upstreamPathKey  = "ink.upstreamHooksPath"
	upstreamScopeKey = "ink.upstreamHooksScope"
	dispatcherScript = "_dispatch"
)

type checkoutHooks struct {
	checkout  string
	commonDir string
	local     hookDispatcher
	worktree  hookDispatcher
}

type hookDispatcher struct {
	dir      string
	location []string
	script   string
}

func openCheckoutHooks(checkout string) (checkoutHooks, error) {
	hooks := checkoutHooks{checkout: checkout}
	common, err := hooks.gitPath("--git-common-dir")
	if err != nil {
		return hooks, fmt.Errorf("cannot resolve the checkout's Git common directory: %w", err)
	}
	worktree, err := hooks.gitPath("--git-dir")
	if err != nil {
		return hooks, fmt.Errorf("cannot resolve the checkout's Git directory: %w", err)
	}
	hooks.commonDir = common
	hooks.local = hookDispatcher{filepath.Join(common, "ink-hooks"), []string{"--local"}, dispatcherHook}
	// Use Git's own per-worktree config file. With the worktree extension
	// disabled, git config --worktree would fall back to shared config.
	hooks.worktree = hookDispatcher{
		filepath.Join(worktree, "ink-worktree-hooks"),
		[]string{"--file", filepath.Join(worktree, "config.worktree")},
		worktreeDispatcherHook,
	}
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
	// A checkout with its own dispatcher owns only that installation.
	for _, dispatcher := range []hookDispatcher{hooks.worktree, hooks.local} {
		record, err := hooks.config(upstreamPathKey, dispatcher.location...)
		if err != nil {
			return report, err
		}
		script, _, err := managedScript(filepath.Join(dispatcher.dir, dispatcherScript))
		if err != nil {
			return report, err
		}
		if record == nil && script != dispatcher.script {
			continue
		}
		report.Mode = "dispatcher"
		report.dispatcher = &dispatcher
		if record != nil {
			report.Upstream = *record
		}
		switch {
		case !sameHookDirectory(path, dispatcher.dir):
			report.Status = "hijacked"
		case script == dispatcher.script && executableHook(filepath.Join(path, "pre-push")) &&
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
		return hooks.uninstallDispatcher(*report.dispatcher)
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
	dispatcher := hooks.local
	switch scope {
	case "worktree":
		dispatcher = hooks.worktree
	case "", "local", "global", "system":
		if report.dispatcher != nil && report.dispatcher.dir == hooks.worktree.dir {
			dispatcher = hooks.worktree
			enabled, err := hooks.git("config", "--local", "--type=bool", "--get", "extensions.worktreeConfig").Output()
			if err != nil || string(enabled) != "true\n" {
				return errors.New("cannot reattach Ink's worktree dispatcher while extensions.worktreeConfig is disabled")
			}
		}
	default:
		return fmt.Errorf("cannot replace %s-scope %s", scope, hooksPathKey)
	}
	location := dispatcher.location
	saved, err := hooks.config(upstreamPathKey, location...)
	if err != nil {
		return err
	}
	savedScope, err := hooks.config(upstreamScopeKey, location...)
	if err != nil {
		return err
	}
	upstream := report.Path
	var changes []hookConfigChange
	switch {
	case value == nil || hooks.isDispatcherPath(upstream) || (dispatcher.dir == hooks.worktree.dir && scope != "worktree"):
		if saved == nil || savedScope == nil {
			return errors.New("cannot resolve the original hooks path for the Ink dispatcher")
		}
		upstream, err = hooks.gitPathForHookConfig(*saved)
		if err != nil {
			return err
		}
	case saved == nil || savedScope == nil || *saved != *value:
		changes = append(changes,
			hookConfigChange{location, upstreamPathKey, value},
			hookConfigChange{location, upstreamScopeKey, &scope},
		)
	}
	if hooks.isDispatcherPath(upstream) {
		return errors.New("the Ink dispatcher cannot be its own upstream")
	}
	if err := dispatcher.prepare(upstream); err != nil {
		return err
	}
	return hooks.changeConfig(append(changes, hookConfigChange{location, hooksPathKey, &dispatcher.dir}))
}

func (hooks checkoutHooks) isDispatcherPath(path string) bool {
	return sameHookDirectory(path, hooks.local.dir) || sameHookDirectory(path, hooks.worktree.dir)
}

func (hooks checkoutHooks) gitPathForHookConfig(path string) (string, error) {
	output, err := hooks.git("-c", hooksPathKey+"="+path,
		"rev-parse", "--path-format=absolute", "--git-path", "hooks").Output()
	if err != nil {
		return "", fmt.Errorf("cannot resolve the upstream hooks directory: %w", err)
	}
	return strings.TrimSuffix(string(output), "\n"), nil
}

func (hooks checkoutHooks) uninstallDispatcher(dispatcher hookDispatcher) error {
	location := dispatcher.location
	active, err := hooks.config(hooksPathKey, location...)
	if err != nil {
		return err
	}
	var changes []hookConfigChange
	if active != nil && *active != "" {
		path, err := hooks.gitPathForHookConfig(*active)
		if err != nil {
			return err
		}
		if sameHookDirectory(path, dispatcher.dir) {
			upstream, err := hooks.config(upstreamPathKey, location...)
			if err != nil {
				return err
			}
			scope, err := hooks.config(upstreamScopeKey, location...)
			if err != nil {
				return err
			}
			if upstream == nil || scope == nil {
				return errors.New("cannot restore hooksPath without the original Ink dispatcher configuration")
			}
			switch *scope {
			case "local", "worktree":
				changes = append(changes, hookConfigChange{location, hooksPathKey, upstream})
			case "global", "system":
				changes = append(changes, hookConfigChange{location, hooksPathKey, nil})
			default:
				return fmt.Errorf("cannot restore %s-scope %s", *scope, hooksPathKey)
			}
		}
	}
	changes = append(changes,
		hookConfigChange{location, upstreamPathKey, nil},
		hookConfigChange{location, upstreamScopeKey, nil},
	)
	if err := hooks.changeConfig(changes); err != nil {
		return err
	}
	return dispatcher.remove()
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

func (dispatcher hookDispatcher) prepare(upstream string) error {
	err := os.Mkdir(dispatcher.dir, 0755)
	main := filepath.Join(dispatcher.dir, dispatcherScript)
	switch {
	case err == nil:
		if sameHookDirectory(upstream, dispatcher.dir) {
			return errors.Join(errors.New("the Ink dispatcher cannot be its own upstream"), os.Remove(dispatcher.dir))
		}
		if err := writeHook(main, dispatcher.script); err != nil {
			return errors.Join(err, os.Remove(dispatcher.dir))
		}
	case errors.Is(err, os.ErrExist):
		info, err := os.Lstat(dispatcher.dir)
		if err != nil {
			return err
		}
		script, _, err := managedScript(main)
		if err != nil {
			return err
		}
		if !info.IsDir() || script != dispatcher.script {
			return fmt.Errorf("refusing to use unmanaged hooks directory %s", dispatcher.dir)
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
		path := filepath.Join(dispatcher.dir, name)
		if dispatcherEntry(path) {
			continue
		}
		if err := os.Symlink(dispatcherScript, path); err != nil {
			return fmt.Errorf("create hook dispatcher entry %s: %w", name, err)
		}
	}
	return nil
}

func (dispatcher hookDispatcher) remove() error {
	main := filepath.Join(dispatcher.dir, dispatcherScript)
	info, err := os.Lstat(dispatcher.dir)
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
	if err != nil || script != dispatcher.script {
		return err
	}
	entries, err := os.ReadDir(dispatcher.dir)
	if err != nil {
		return err
	}
	unmanaged := false
	for _, entry := range entries {
		path := filepath.Join(dispatcher.dir, entry.Name())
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
		return os.Remove(dispatcher.dir)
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
