//go:build linux || darwin

package main

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wujinhjun/ink-commons/internal/ink"
)

func TestHookStatusMatchesActualGitHubPushURLs(t *testing.T) {
	dir := newHookCheckout(t)
	git := func(args ...string) {
		t.Helper()
		if output, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git: %s %v", output, err)
		}
	}
	git("remote", "add", "origin", "ssh://git@github.com/Acme/Upstream.git")
	if err := run([]string{"hook", "install", "--checkout", dir}); err != nil {
		t.Fatal(err)
	}
	status := func(repo, want string) {
		t.Helper()
		reader, writer, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
		old := os.Stdout
		os.Stdout = writer
		err = run([]string{"hook", "status", "--checkout", dir, "--repo", repo})
		os.Stdout = old
		writer.Close()
		if err != nil {
			t.Fatal(err)
		}
		output, err := io.ReadAll(reader)
		if err != nil || strings.TrimSpace(string(output)) != want {
			t.Fatalf("status %s = %q, %v; want %q", repo, output, err, want)
		}
	}

	status("acme/upstream", "installed")
	git("config", "--add", "remote.origin.pushurl", "git@github.com:fork-owner/fork.git")
	status("acme/upstream", "unknown")
	status("fork-owner/fork", "installed")
	git("config", "--add", "remote.origin.pushurl", "https://github.com/acme/upstream.git")
	status("acme/upstream", "installed")
}

func TestInstalledHookInvokesInkFromPathAndEnv(t *testing.T) {
	dir := newHookCheckout(t)
	if err := run([]string{"hook", "install", "--checkout", dir}); err != nil {
		t.Fatal(err)
	}
	hookPath := filepath.Join(dir, ".git", "hooks", "pre-push")

	fakeBinDir := t.TempDir()
	logFile := filepath.Join(t.TempDir(), "invocations.log")
	fakeInk := filepath.Join(fakeBinDir, "ink")
	script := "#!/bin/sh\nprintf '%s|%s\\n' \"$*\" \"$(cat)\" >> " + logFile + "\n"
	if err := os.WriteFile(fakeInk, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}

	isolatedHome := t.TempDir()
	runHook := func(env []string, stdin string) {
		t.Helper()
		cmd := exec.Command(hookPath, "origin", "https://github.com/acme/project.git")
		cmd.Env = env
		cmd.Stdin = strings.NewReader(stdin)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("hook execution failed: %s %v", output, err)
		}
	}

	// Release-style install: ink available on PATH with an isolated HOME.
	runHook([]string{
		"HOME=" + isolatedHome,
		"PATH=" + fakeBinDir + ":/usr/bin:/bin",
	}, "refs/heads/main aaaa refs/heads/main bbbb")

	// Source-build install: ink not on PATH, resolved via INK_BIN.
	sourceBin := filepath.Join(t.TempDir(), "custom-ink")
	if err := os.WriteFile(sourceBin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	runHook([]string{
		"HOME=" + isolatedHome,
		"PATH=/usr/bin:/bin",
		"INK_BIN=" + sourceBin,
	}, "refs/heads/feat cccc refs/heads/feat dddd")

	data, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 hook invocations, got %d: %q", len(lines), string(data))
	}
	if lines[0] != "pre-push https://github.com/acme/project.git|refs/heads/main aaaa refs/heads/main bbbb" {
		t.Fatalf("unexpected PATH invocation: %q", lines[0])
	}
	if lines[1] != "pre-push https://github.com/acme/project.git|refs/heads/feat cccc refs/heads/feat dddd" {
		t.Fatalf("unexpected INK_BIN invocation: %q", lines[1])
	}

	// Legacy hook installations remain recognized as installed.
	if err := os.WriteFile(hookPath, []byte(legacyPrePushHook), 0700); err != nil {
		t.Fatal(err)
	}
	if report := hookCLI(t, "status", dir); report.Status != "installed" || report.Mode != "direct" {
		t.Fatalf("legacy hook status = %+v; want installed in direct mode", report)
	}
}

func newHookCheckout(t *testing.T) string {
	t.Helper()
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_CONFIG_COUNT", "0")
	dir := t.TempDir()
	hookGit(t, dir, "init", "-q", "-b", "main")
	return dir
}

func hookGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	output, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
	return strings.TrimSuffix(string(output), "\n")
}

func hookCLI(t *testing.T, action, dir string) hookReport {
	t.Helper()
	var result hookReport
	data := captureOperationsOutput(t, []string{"hook", action, "--checkout", dir, "--json"})
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatalf("decode hook %s response: %v (%s)", action, err, data)
	}
	return result
}

func writeTestHook(t *testing.T, path, script string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), mode); err != nil {
		t.Fatal(err)
	}
}

func requireAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be absent, got %v", path, err)
	}
}

func TestDirectHookInstallAndUninstall(t *testing.T) {
	dir := newHookCheckout(t)
	path := filepath.Join(dir, ".git", "hooks", "pre-push")
	for range 2 {
		if result := hookCLI(t, "install", dir); result.Status != "installed" || result.Mode != "direct" {
			t.Fatalf("unexpected installation: %+v", result)
		}
	}
	if result := hookCLI(t, "uninstall", dir); result.Status != "uninstalled" {
		t.Fatalf("unexpected uninstall: %+v", result)
	}
	requireAbsent(t, path)
	if result := hookCLI(t, "status", dir); result.Status != "missing" {
		t.Fatalf("unexpected status: %+v", result)
	}

	if err := os.WriteFile(path, []byte(legacyPrePushHook), 0700); err != nil {
		t.Fatal(err)
	}
	hookCLI(t, "uninstall", dir)
	requireAbsent(t, path)
}

const logUpstreamPush = `printf 'upstream|%s|%s\n' "$1" "$2" >> "$HOOK_LOG"
cat >> "$HOOK_LOG"
exit "${UPSTREAM_EXIT:-0}"
`

func hookLog(t *testing.T) string {
	t.Helper()
	log := filepath.Join(t.TempDir(), "hook log")
	fakeInk := filepath.Join(t.TempDir(), "test ink")
	writeTestHook(t, fakeInk, `printf 'ink|%s|%s\n' "$1" "$2" >> "$HOOK_LOG"
cat >> "$HOOK_LOG"
exit 42
`, 0700)
	t.Setenv("INK_BIN", fakeInk)
	t.Setenv("HOOK_LOG", log)
	t.Setenv("UPSTREAM_EXIT", "0")
	t.Setenv("INK_HOOK_DISPATCHING", "")
	return log
}

func readHookLog(t *testing.T, log string) string {
	t.Helper()
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestLegacyHookChainsRealPushAndRestoresOriginal(t *testing.T) {
	for _, symlink := range []bool{false, true} {
		name := "executable"
		if symlink {
			name = "symlink"
		}
		t.Run(name, func(t *testing.T) {
			dir := newHookCheckout(t)
			log := hookLog(t)
			path := filepath.Join(dir, ".git", "hooks", "pre-push")
			target := path
			if symlink {
				target = filepath.Join(filepath.Dir(path), "upstream hook")
				if err := os.Symlink(filepath.Base(target), path); err != nil {
					t.Fatal(err)
				}
			}
			writeTestHook(t, target, logUpstreamPush, 0751)
			original, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			hookGit(t, dir, "-c", "user.name=Hook Test", "-c", "user.email=hook@example.com", "commit", "--allow-empty", "-qm", "start")
			sha := hookGit(t, dir, "rev-parse", "HEAD")
			hookGit(t, dir, "branch", "topic")
			remote := filepath.Join(t.TempDir(), "receive.git")
			hookGit(t, dir, "init", "--bare", "-q", remote)
			hookGit(t, dir, "remote", "add", "origin", remote)
			for range 2 {
				if result := hookCLI(t, "install", dir); result.Status != "installed" || result.Mode != "legacy_chain" {
					t.Fatalf("unexpected installation: %+v", result)
				}
			}
			backup, err := os.Lstat(path + ".ink-legacy")
			if err != nil || !os.SameFile(original, backup) || original.Mode() != backup.Mode() {
				t.Fatalf("backup did not preserve original file: %v, %v", backup, err)
			}

			refs := "refs/heads/main " + sha + " refs/heads/main " + strings.Repeat("0", len(sha)) + "\n" +
				"refs/heads/topic " + sha + " refs/heads/topic " + strings.Repeat("0", len(sha)) + "\n"
			upstream := "upstream|origin|" + remote + "\n" + refs
			inkEntry := "ink|pre-push|" + remote + "\n" + refs
			t.Setenv("UPSTREAM_EXIT", "17")
			push := exec.Command("git", "-C", dir, "push", "origin", "main", "topic")
			if output, err := push.CombinedOutput(); err == nil {
				t.Fatalf("upstream rejection did not block git push: %s", output)
			}
			if got := readHookLog(t, log); got != upstream {
				t.Fatalf("rejected push invoked wrong chain: %q", got)
			}

			execute := func(want int, wantLog string) {
				t.Helper()
				cmd := exec.Command(path, "origin", remote)
				cmd.Stdin = strings.NewReader(refs)
				output, err := cmd.CombinedOutput()
				if want == 0 && err != nil {
					t.Fatalf("hook exit: %v (%s)", err, output)
				}
				if want != 0 {
					if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != want {
						t.Fatalf("expected hook exit %d, got %v (%s)", want, err, output)
					}
				}
				if got := readHookLog(t, log); got != wantLog {
					t.Fatalf("unexpected hook log: %q", got)
				}
			}
			execute(17, upstream)
			t.Setenv("UPSTREAM_EXIT", "0")
			t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
			execute(0, upstream)
			t.Setenv("TMPDIR", t.TempDir())

			hookGit(t, dir, "push", "origin", "main", "topic")
			if got := readHookLog(t, log); got != upstream+inkEntry {
				t.Fatalf("successful push invoked wrong chain: %q", got)
			}

			hookCLI(t, "uninstall", dir)
			restored, err := os.Lstat(path)
			if err != nil || !os.SameFile(original, restored) || original.Mode() != restored.Mode() {
				t.Fatalf("uninstall did not restore original file: %v, %v", restored, err)
			}
			requireAbsent(t, path+".ink-legacy")

			writeTestHook(t, path+".ink-legacy", "exit 0\n", 0700)
			if err := run([]string{"hook", "install", "--checkout", dir}); err == nil || !strings.Contains(err.Error(), "backup already exists") {
				t.Fatalf("expected backup collision, got %v", err)
			}
			if got, _ := os.Lstat(path); !os.SameFile(original, got) {
				t.Fatal("backup collision changed the original hook")
			}
		})
	}
}

func TestHuskyDispatcherSharesHooksAndRepairsHijack(t *testing.T) {
	dir := newHookCheckout(t)
	log := hookLog(t)
	upstream := filepath.Join(dir, ".husky", "_")
	writeTestHook(t, filepath.Join(upstream, "pre-commit"), `printf 'main commit|%s\n' "$*" >> "$HOOK_LOG"`+"\n", 0700)
	writeTestHook(t, filepath.Join(upstream, "pre-push"), logUpstreamPush, 0700)
	writeTestHook(t, filepath.Join(upstream, "custom-hook"), `printf 'custom|%s\n' "$*" >> "$HOOK_LOG"
cat >> "$HOOK_LOG"
exit 29
`, 0700)
	commit := filepath.Join(upstream, "pre-commit")
	before, err := os.ReadFile(commit)
	if err != nil {
		t.Fatal(err)
	}
	hookGit(t, dir, "add", ".husky")
	hookGit(t, dir, "-c", "user.name=Hook Test", "-c", "user.email=hook@example.com", "commit", "-qm", "start")
	hookGit(t, dir, "config", "--local", "core.hooksPath", ".husky/_")
	dispatcher := filepath.Join(hookGit(t, dir, "rev-parse", "--path-format=absolute", "--git-common-dir"), "ink-hooks")
	want := hookReport{Status: "installed", Mode: "dispatcher", Path: dispatcher, Upstream: ".husky/_"}
	if got := hookCLI(t, "install", dir); got != want {
		t.Fatalf("unexpected dispatcher install: %+v", got)
	}
	if got := hookGit(t, dir, "status", "--porcelain"); got != "" {
		t.Fatalf("dispatcher modified checked-out files: %s", got)
	}
	hookGit(t, dir, "hook", "run", "pre-commit", "--", "main", "an arg")
	if got := readHookLog(t, log); got != "main commit|main an arg\n" {
		t.Fatalf("main pre-commit invocation: %q", got)
	}
	custom := exec.Command(filepath.Join(dispatcher, "custom-hook"), "one arg")
	custom.Dir = dir
	custom.Stdin = strings.NewReader("custom input\n")
	if err := custom.Run(); err == nil || err.(*exec.ExitError).ExitCode() != 29 {
		t.Fatalf("custom hook exit: %v", err)
	}
	if got := readHookLog(t, log); got != "custom|one arg\ncustom input\n" {
		t.Fatalf("custom hook invocation: %q", got)
	}
	loop := filepath.Join(upstream, "pre-rebase")
	if err := os.Symlink(filepath.Join(dispatcher, "pre-rebase"), loop); err != nil {
		t.Fatal(err)
	}
	hookGit(t, dir, "hook", "run", "pre-rebase")
	if err := os.Remove(loop); err != nil {
		t.Fatal(err)
	}

	remote := filepath.Join(t.TempDir(), "receive.git")
	hookGit(t, dir, "init", "--bare", "-q", remote)
	hookGit(t, dir, "push", remote, "main")
	sha := hookGit(t, dir, "rev-parse", "HEAD")
	ref := "refs/heads/main " + sha + " refs/heads/main " + strings.Repeat("0", len(sha)) + "\n"
	if got := readHookLog(t, log); got != "upstream|"+remote+"|"+remote+"\n"+ref+"ink|pre-push|"+remote+"\n"+ref {
		t.Fatalf("dispatcher pre-push invocation: %q", got)
	}

	linked := filepath.Join(t.TempDir(), "linked checkout")
	hookGit(t, dir, "worktree", "add", "-qb", "linked", linked)
	writeTestHook(t, filepath.Join(linked, ".husky", "_", "pre-commit"),
		`printf 'linked commit|%s\n' "$*" >> "$HOOK_LOG"`+"\n", 0700)
	if got := hookCLI(t, "status", linked); got != want {
		t.Fatalf("unexpected linked worktree hook status: %+v", got)
	}
	hookGit(t, linked, "hook", "run", "pre-commit", "--", "linked")
	if got := readHookLog(t, log); got != "linked commit|linked\n" {
		t.Fatalf("linked pre-commit invocation: %q", got)
	}

	hookGit(t, dir, "config", "--local", "core.hooksPath", ".husky/_")
	if got := hookCLI(t, "status", linked); got.Status != "hijacked" || got.Upstream != ".husky/_" {
		t.Fatalf("Husky overwrite was not detected: %+v", got)
	}
	hookGit(t, dir, "config", "--local", "core.hooksPath", ".new hooks")
	for range 2 {
		if got := hookCLI(t, "install", linked); got.Status != "installed" || got.Path != dispatcher || got.Upstream != ".new hooks" {
			t.Fatalf("unexpected dispatcher repair: %+v", got)
		}
	}
	hookGit(t, dir, "config", "--local", "--unset", "core.hooksPath")
	if got := hookCLI(t, "install", dir); got.Status != "installed" || got.Upstream != ".new hooks" {
		t.Fatalf("repair after unset: %+v", got)
	}
	hookGit(t, dir, "config", "--local", "core.hooksPath", ".husky/_")
	hookCLI(t, "install", dir)
	alias := filepath.Join(dir, "dispatcher-alias")
	if err := os.Symlink(dispatcher, alias); err != nil {
		t.Fatal(err)
	}
	hookGit(t, dir, "config", "--local", "core.hooksPath", "dispatcher-alias")
	if got := hookCLI(t, "install", dir); got != want {
		t.Fatalf("dispatcher alias replaced upstream record: %+v", got)
	}
	hookCLI(t, "uninstall", linked)
	if got := hookGit(t, dir, "config", "--local", "--get", "core.hooksPath"); got != ".husky/_" {
		t.Fatalf("uninstall restored %q", got)
	}
	requireAbsent(t, dispatcher)
	if got, err := os.ReadFile(commit); err != nil || string(got) != string(before) {
		t.Fatalf("Husky hook modified: %q, %v", got, err)
	}
	if result := hookCLI(t, "status", dir); result.Status != "unmanaged" || result.Upstream != "" {
		t.Fatalf("unexpected status after uninstall: %+v", result)
	}
}

func TestDispatcherRestoresInheritedAndWorktreeConfiguration(t *testing.T) {
	t.Run("global", func(t *testing.T) {
		dir := newHookCheckout(t)
		log := hookLog(t)
		upstream := filepath.Join(t.TempDir(), "global hooks")
		writeTestHook(t, filepath.Join(upstream, "pre-commit"), `printf 'global\n' >> "$HOOK_LOG"`+"\n", 0700)
		hookGit(t, dir, "config", "--global", "core.hooksPath", upstream)
		installed := hookCLI(t, "install", dir)
		if got := hookGit(t, dir, "config", "--local", "--get", "ink.upstreamHooksScope"); got != "global" {
			t.Fatalf("unexpected recorded scope: %q", got)
		}
		hookGit(t, dir, "hook", "run", "pre-commit")
		if got := readHookLog(t, log); got != "global\n" {
			t.Fatalf("global hook invocation: %q", got)
		}
		// An external tool setting the very same value locally must not
		// turn the original inherited setting into a local one on uninstall.
		hookGit(t, dir, "config", "--local", "core.hooksPath", upstream)
		hookCLI(t, "install", dir)
		hookCLI(t, "uninstall", dir)
		if got := hookGit(t, dir, "config", "--show-scope", "--get", "core.hooksPath"); got != "global\t"+upstream {
			t.Fatalf("configuration did not fall back to global: %q", got)
		}
		requireAbsent(t, installed.Path)
	})

	t.Run("worktree", func(t *testing.T) {
		dir := newHookCheckout(t)
		log := hookLog(t)
		hookGit(t, dir, "-c", "user.name=Hook Test", "-c", "user.email=hook@example.com", "commit", "--allow-empty", "-qm", "start")
		linked := filepath.Join(t.TempDir(), "linked")
		hookGit(t, dir, "worktree", "add", "-qb", "linked", linked)
		hookGit(t, dir, "config", "--local", "extensions.worktreeConfig", "true")
		hookGit(t, dir, "config", "--local", "core.hooksPath", ".local-hooks")
		hookGit(t, linked, "config", "--worktree", "core.hooksPath", ".worktree-hooks")
		writeTestHook(t, filepath.Join(dir, ".local-hooks", "pre-commit"), `printf 'main\n' >> "$HOOK_LOG"`+"\n", 0700)
		writeTestHook(t, filepath.Join(linked, ".worktree-hooks", "pre-commit"), `printf 'linked\n' >> "$HOOK_LOG"`+"\n", 0700)
		checkHooks := func() {
			t.Helper()
			hookGit(t, dir, "hook", "run", "pre-commit")
			hookGit(t, linked, "hook", "run", "pre-commit")
			if got := readHookLog(t, log); got != "main\nlinked\n" {
				t.Fatalf("checkouts ran the wrong hooks: %q", got)
			}
		}

		installed := hookCLI(t, "install", linked)
		if installed.Status != "installed" || installed.Upstream != ".worktree-hooks" {
			t.Fatalf("wrong worktree dispatcher: %+v", installed)
		}
		if got := hookGit(t, dir, "config", "--show-scope", "--get", "core.hooksPath"); got != "local\t.local-hooks" {
			t.Fatalf("linked installation changed main config: %q", got)
		}
		checkHooks()
		shared := hookCLI(t, "install", dir)
		if shared.Status != "installed" || shared.Upstream != ".local-hooks" || shared.Path == installed.Path {
			t.Fatalf("wrong shared dispatcher: %+v", shared)
		}
		checkHooks()

		hookCLI(t, "uninstall", linked)
		if got := hookGit(t, linked, "config", "--show-scope", "--get", "core.hooksPath"); got != "worktree\t.worktree-hooks" {
			t.Fatalf("worktree override was not restored: %q", got)
		}
		requireAbsent(t, installed.Path)
		if got := hookCLI(t, "status", dir); got != shared {
			t.Fatalf("worktree uninstall affected shared dispatcher: %+v", got)
		}
		checkHooks()
		hookCLI(t, "uninstall", dir)
		requireAbsent(t, shared.Path)
	})
}

func TestDispatcherExpandsHomeInUpstreamPath(t *testing.T) {
	dir := newHookCheckout(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	log := hookLog(t)
	const configured = "~/home hooks"
	writeTestHook(t, filepath.Join(home, "home hooks", "pre-commit"),
		`printf 'home hook\n' >> "$HOOK_LOG"`+"\n", 0700)
	hookGit(t, dir, "config", "--local", "core.hooksPath", configured)

	checkHook := func(stage string) {
		t.Helper()
		hookGit(t, dir, "hook", "run", "pre-commit")
		if got, err := os.ReadFile(log); err != nil || string(got) != "home hook\n" {
			t.Fatalf("%s: expected home hook, got %q (%v)", stage, got, err)
		}
		if err := os.Remove(log); err != nil {
			t.Fatal(err)
		}
	}
	checkHook("before install")
	if got := hookCLI(t, "install", dir); got.Status != "installed" || got.Upstream != configured {
		t.Fatalf("unexpected dispatcher state: %+v", got)
	}
	checkHook("after install")
	hookCLI(t, "uninstall", dir)
	if got := hookGit(t, dir, "config", "--local", "--get", "core.hooksPath"); got != configured {
		t.Fatalf("uninstall did not restore the original path: %q", got)
	}
	checkHook("after uninstall")
}

func TestUninstallDisplacedDispatcherPreservesReplacement(t *testing.T) {
	for _, scope := range []string{"local", "worktree"} {
		t.Run(scope, func(t *testing.T) {
			dir := newHookCheckout(t)
			log := hookLog(t)
			if scope == "worktree" {
				hookGit(t, dir, "config", "--local", "extensions.worktreeConfig", "true")
			}
			location := "--" + scope
			hookGit(t, dir, "config", location, "core.hooksPath", ".original")
			installed := hookCLI(t, "install", dir)
			writeTestHook(t, filepath.Join(dir, ".replacement", "pre-commit"),
				`printf 'replacement\n' >> "$HOOK_LOG"`+"\n", 0700)
			hookGit(t, dir, "config", location, "core.hooksPath", ".replacement")
			if got := hookCLI(t, "status", dir); got.Status != "hijacked" {
				t.Fatalf("expected hijacked dispatcher: %+v", got)
			}
			hookCLI(t, "uninstall", dir)
			hookGit(t, dir, "hook", "run", "pre-commit")
			if got := readHookLog(t, log); got != "replacement\n" {
				t.Fatalf("uninstall did not preserve replacement hook: %q", got)
			}
			if got := hookGit(t, dir, "config", "--show-scope", "--get", "core.hooksPath"); got != scope+"\t.replacement" {
				t.Fatalf("uninstall changed newer setting: %q", got)
			}
			requireAbsent(t, installed.Path)
			if got := hookCLI(t, "status", dir); got.Mode != "" || got.Upstream != "" {
				t.Fatalf("uninstall did not remove metadata: %+v", got)
			}
		})
	}
}

func TestDoctorCheckoutReportsHookHealth(t *testing.T) {
	dir := newHookCheckout(t)
	data := t.TempDir()
	if err := ink.InitializeState(data); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", filepath.Join(data, "ink.sock"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(data, "ink.sock"), 0600); err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			io.WriteString(w, `{"status":"ok","gate":"open"}`)
		case "/v1/self-check":
			io.WriteString(w, `{"status":"ok"}`)
		case "/v1/repositories":
			io.WriteString(w, `[]`)
		default:
			http.NotFound(w, r)
		}
	})}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })
	check := func(want, state string) {
		t.Helper()
		output := captureOperationsOutput(t, []string{"doctor", "--checkout", dir, "--data", data, "--json"})
		var result struct {
			OK     bool
			Checks []doctorCheck
		}
		if err := json.Unmarshal(output, &result); err != nil || !result.OK {
			t.Fatalf("unexpected doctor report: %s", output)
		}
		for _, check := range result.Checks {
			if check.Name != "hook" {
				continue
			}
			if check.Status != want || (state != "" && (!strings.Contains(check.Message, state) ||
				!strings.Contains(check.Message, "ink hook install"))) {
				t.Fatalf("unexpected hook check: %+v", check)
			}
			return
		}
		t.Fatal("doctor did not check hooks")
	}
	check("warning", "missing")
	hookGit(t, dir, "config", "--local", "core.hooksPath", ".husky/_")
	writeTestHook(t, filepath.Join(dir, ".husky", "_", "pre-push"), "exit 0\n", 0700)
	check("warning", "unmanaged")
	hookCLI(t, "install", dir)
	check("ok", "")
	hookGit(t, dir, "config", "--local", "core.hooksPath", ".husky/_")
	check("warning", "hijacked")
}
