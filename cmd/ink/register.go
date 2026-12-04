//go:build linux || darwin

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/wujinhjun/ink-commons/internal/execution"
	"github.com/wujinhjun/ink-commons/internal/ink"
)

func register(options *cliOptions) *cobra.Command {
	command := &cobra.Command{Use: "register [OWNER/REPO]", Short: "Register a repository"}
	flags := command.Flags()
	taskMode := flags.String("task-mode", "", "legacy or cooperative task handoff")
	remote := flags.String("remote", "origin", "Git remote to detect when OWNER/REPO is omitted")
	login := flags.String("github-login", "", "reviewer login (default: central global configuration)")
	githubCommand := flags.String("github-command", "", "reviewer GitHub CLI/App command (requires an effective reviewer route)")
	provider := flags.String("provider", "", "review execution provider")
	target := flags.String("target", "", "review execution target")
	parent := flags.String("parent", "", "parent for new reviewer sessions")
	session := flags.String("session", "", "existing reviewer session")
	developer := flags.String("developer", "", "human developer login")
	autoMerge := flags.Bool("auto-merge-after-approval", false, "automatically merge the approved head after checks pass")
	mergeMethod := flags.String("merge-method", "merge", "merge, squash or rebase (for automatic merge)")
	reuseReader := flags.Bool("reuse-reader-identity", false, "use the configured reader App for automatic merge")
	hook := flags.String("post-approval", "", "absolute path of post_approval executable; receives event JSON on stdin")
	closeHook := flags.String("post-close", "", "absolute path of post_close executable; receives event JSON on stdin")
	reuseThread := flags.Bool("reuse-development-thread", false, "reuse the development thread with an independent reviewer project")
	sameChannel := flags.Bool("require-same-channel", false, "require reviews to stay in the development channel")
	threadHistory := flags.Bool("thread-history", false, "allow reviewer access to original development thread messages")

	command.Args = cobra.MaximumNArgs(1)
	command.RunE = func(cmd *cobra.Command, args []string) error {
		hasRoute := flags.Changed("provider") || flags.Changed("target") || flags.Changed("parent") || flags.Changed("session")
		if hasRoute && (strings.TrimSpace(*provider) == "" || strings.TrimSpace(*target) == "") {
			return errors.New("--provider and --target are required for an execution route")
		}
		name := ""
		if len(args) == 1 {
			name = args[0]
		}
		if name == "" {
			output, err := exec.Command("git", "remote", "get-url", "--", *remote).Output()
			if err != nil {
				return errors.New("cannot read Git remote; run in a checkout or specify OWNER/REPO")
			}
			name = ink.GitHubRepository(string(output))
		}
		name = strings.ToLower(name)
		if !ink.ValidRepository(name) {
			return errors.New("expected a GitHub remote or OWNER/REPO")
		}
		repo := ink.Repository{TaskMode: *taskMode, Repo: name, ReviewerLogin: *login, ReviewerCommand: *githubCommand, HumanDeveloper: *developer}
		flags.Visit(func(f *pflag.Flag) {
			if f.Name == "reuse-development-thread" || f.Name == "thread-history" || f.Name == "require-same-channel" {
				repo.Review = &ink.ReviewFeatures{RequireSameChannel: *sameChannel, ReuseDevelopmentThread: *reuseThread, Context: ink.ReviewContextFeatures{ThreadHistory: *threadHistory}}
			}
			if f.Name == "auto-merge-after-approval" || f.Name == "merge-method" || f.Name == "reuse-reader-identity" {
				repo.AutoMerge = &ink.AutoMergeConfig{Enabled: *autoMerge, Method: *mergeMethod, ReuseReaderIdentity: *reuseReader}
			}
		})
		if *taskMode != "" && *taskMode != "legacy" && *taskMode != "cooperative" {
			return errors.New("--task-mode must be legacy or cooperative")
		}
		if err := repo.AutoMerge.Validate(); err != nil {
			return err
		}
		if hasRoute {
			repo.ReviewerRoute = &execution.Route{Provider: *provider, Target: *target, Parent: *parent, Session: *session}
		}
		if *hook != "" {
			repo.PostApproval = &ink.ApprovalHook{Command: []string{*hook}}
			if err := repo.PostApproval.Validate(); err != nil {
				return err
			}
		}
		if *closeHook != "" {
			repo.PostClose = &ink.CloseHook{Command: []string{*closeHook}}
			if err := repo.PostClose.Validate(); err != nil {
				return err
			}
		}
		var explicit map[string]json.RawMessage
		encoded, _ := json.Marshal(repo)
		_ = json.Unmarshal(encoded, &explicit)
		if *login == "" {
			delete(explicit, "reviewer_login")
		}
		var effective ink.Repository
		if err := options.request(cmd.Context(), http.MethodPost, "/v1/repositories", explicit, &effective); err != nil {
			return err
		}
		if options.json {
			return printJSON(effective)
		}
		fmt.Fprintf(os.Stdout, "Registered %s; polling starts on the next daemon cycle.\n", name)
		options.printReviewerRouteWarnings(cmd.Context(), effective)
		return nil
	}
	return command
}
