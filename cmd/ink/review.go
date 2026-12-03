//go:build linux || darwin

package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/wujinhjun/ink-commons/internal/execution"
	"github.com/wujinhjun/ink-commons/internal/ink"
)

func review(options *cliOptions) *cobra.Command {
	command := &cobra.Command{Use: "review PR_URL|OWNER/REPO#NUMBER", Short: "Assign a reviewer", Args: cobra.ExactArgs(1)}
	change := struct {
		ink.Assignee
		Human bool   `json:"human,omitempty"`
		Role  string `json:"role"`
	}{Role: "reviewer"}
	var route execution.Route
	assigneeFlags(command, &change.Assignee, &route, &change.Human, false)
	command.Flags().Lookup("github-login").Usage = "reviewer GitHub login (required)"
	_ = command.MarkFlagRequired("github-login")

	command.RunE = func(cmd *cobra.Command, args []string) error {
		path, err := workPath(args[0])
		if err != nil {
			return err
		}
		if err := validateAssigneeFlags(cmd, &change.Assignee, route, change.Human, false, true); err != nil {
			return err
		}
		var work ink.Work
		if err := options.request(cmd.Context(), http.MethodPost, path+"/assign", change, &work); err != nil {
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
