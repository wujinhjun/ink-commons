//go:build linux || darwin

package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/wujinhjun/ink-commons/internal/execution"
	"github.com/wujinhjun/ink-commons/internal/ink"
)

func review(options *cliOptions) *cobra.Command {
	command := &cobra.Command{Use: "review PR_URL|OWNER/REPO#NUMBER", Short: "Submit a pull request for review", Args: cobra.ExactArgs(1)}
	type assigneeInput struct {
		ink.Assignee
		Human bool `json:"human,omitempty"`
	}
	var change struct {
		assigneeInput
		Developer       *assigneeInput   `json:"developer,omitempty"`
		DeveloperOrigin *execution.Route `json:"developer_origin,omitempty"`
	}
	var reviewerRoute, developerRoute execution.Route
	var developer assigneeInput
	assigneeFlags(command, &change.Assignee, &reviewerRoute, &change.Human, false, true, "")
	assigneeFlags(command, &developer.Assignee, &developerRoute, &developer.Human, true, true, "developer-")

	command.RunE = func(cmd *cobra.Command, args []string) error {
		path, err := workPath(args[0])
		if err != nil {
			return err
		}
		var reviewerSet, developerSet bool
		cmd.Flags().Visit(func(flag *pflag.Flag) {
			switch flag.Name {
			case "human", "github-login", "github-command", "provider", "target", "session", "parent":
				reviewerSet = true
			default:
				developerSet = developerSet || strings.HasPrefix(flag.Name, "developer-")
			}
		})
		if reviewerSet {
			if err := validateAssigneeFlags(cmd, &change.Assignee, reviewerRoute, change.Human, false, true); err != nil {
				return err
			}
		}
		if developerSet {
			if err := validateAssignee(&developer.Assignee, developerRoute, developer.Human, true, false, "developer-"); err != nil {
				return err
			}
			change.Developer = &developer
		} else if origin := routeFromEnv(os.Getenv); origin.Valid(false) {
			change.DeveloperOrigin = &origin
		}
		var work ink.Work
		if err := options.request(cmd.Context(), http.MethodPost, path+"/review", change, &work); err != nil {
			return err
		}
		if options.json {
			return printJSON(work)
		}
		fmt.Printf("Assigned %s to %s#%d (%s).\n", work.Reviewer.GitHubLogin, work.Repo, work.Pull.Number, work.Phase)
		return nil
	}
	return command
}

func prURLWorkPath(value string) (string, error) {
	u, err := url.Parse(value)
	if err == nil && u.Scheme == "https" && strings.EqualFold(u.Host, "github.com") && u.User == nil {
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) == 4 && parts[2] == "pull" {
			repo := strings.ToLower(parts[0] + "/" + parts[1])
			number, err := strconv.Atoi(parts[3])
			if ink.ValidRepository(repo) && err == nil && number > 0 {
				return fmt.Sprintf("/v1/work/%s/%d", repo, number), nil
			}
		}
	}
	return "", errors.New("expected a GitHub PR URL such as https://github.com/owner/repository/pull/42")
}
