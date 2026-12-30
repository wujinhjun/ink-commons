//go:build linux || darwin

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/wujinhjun/ink-commons/internal/ink"
)

type doctorCheck struct {
	Name         string `json:"name"`
	Status       string `json:"status"`
	Message      string `json:"message,omitempty"`
	Revision     string `json:"revision,omitempty"`
	Gate         string `json:"gate,omitempty"`
	LastPoll     string `json:"last_poll,omitempty"`
	LastGitHubOK string `json:"last_github_ok,omitempty"`
}

func doctorCommand(options *cliOptions) *cobra.Command {
	command := &cobra.Command{Use: "doctor", Short: "Check local state, configuration and daemon health", Args: cobra.NoArgs}
	path := command.Flags().String("config", "config.json", "static configuration file to diagnose")
	checkout := command.Flags().String("checkout", "", "Git checkout whose hooks to check")
	command.RunE = func(cmd *cobra.Command, _ []string) error {
		summary := struct {
			OK     bool          `json:"ok"`
			Checks []doctorCheck `json:"checks"`
		}{OK: true}
		record := func(check doctorCheck, err error) {
			if err != nil {
				check.Status, check.Message = "failed", cliDiagnostic(err)
				summary.OK = false
			}
			summary.Checks = append(summary.Checks, check)
		}
		dir, err := options.directory()
		if err == nil {
			err = ink.CheckState(dir)
		}
		record(doctorCheck{Name: "state", Status: "ok"}, err)
		if _, err := os.Stat(*path); errors.Is(err, os.ErrNotExist) && !cmd.Flags().Changed("config") {
			record(doctorCheck{Name: "config", Status: "skipped", Message: "pass --config to check the daemon's static configuration"}, nil)
		} else {
			_, _, err := readConfig(*path, false)
			record(doctorCheck{Name: "config", Status: "ok"}, err)
		}
		var health struct {
			Status       string `json:"status"`
			Revision     string `json:"revision"`
			Gate         string `json:"gate"`
			LastPoll     string `json:"last_poll"`
			LastGitHubOK string `json:"last_github_ok"`
		}
		err = options.request(cmd.Context(), http.MethodGet, "/healthz", nil, &health)
		if err == nil && (health.Status != "ok" || (health.Gate != "open" && health.Gate != "closed")) {
			err = errors.New("unexpected health response")
		}
		record(doctorCheck{Name: "healthz", Status: "ok", Revision: health.Revision, Gate: health.Gate, LastPoll: health.LastPoll, LastGitHubOK: health.LastGitHubOK}, err)
		var self struct {
			Status string `json:"status"`
		}
		err = options.request(cmd.Context(), http.MethodGet, "/v1/self-check", nil, &self)
		if err == nil && self.Status != "ok" {
			err = errors.New("unexpected self-check response")
		}
		record(doctorCheck{Name: "self_check", Status: "ok"}, err)

		var repos []ink.Repository
		err = options.request(cmd.Context(), http.MethodGet, "/v1/repositories", nil, &repos)
		switch {
		case err != nil:
			record(doctorCheck{Name: "reviewer_route", Status: "warning", Message: "could not check registered repository routes: " + cliDiagnostic(err)}, nil)
		default:
			warnings := options.reviewerRouteWarnings(cmd.Context(), repos...)
			for _, message := range warnings {
				record(doctorCheck{Name: "reviewer_route", Status: "warning", Message: message}, nil)
			}
			if len(warnings) == 0 {
				record(doctorCheck{Name: "reviewer_route", Status: "ok"}, nil)
			}
		}
		if cmd.Flags().Changed("checkout") {
			check := doctorCheck{Name: "hook", Status: "ok"}
			hooks, err := openCheckoutHooks(*checkout)
			if err == nil {
				var report hookReport
				report, err = hooks.status()
				if err == nil && report.Status != "installed" {
					check.Status = "warning"
					check.Message = fmt.Sprintf("Git hook is %s. Run ink hook install --checkout %q.", report.Status, *checkout)
				}
			}
			record(check, err)
		}
		if options.json {
			if err := printJSON(summary); err != nil {
				return err
			}
		} else {
			for _, check := range summary.Checks {
				fmt.Printf("%s\t%s", check.Name, check.Status)
				if check.Gate != "" {
					fmt.Printf("\tgate=%s", check.Gate)
				}
				if check.Message != "" {
					fmt.Printf("\t%s", check.Message)
				}
				fmt.Println()
			}
		}
		if !summary.OK {
			return errors.New("one or more doctor checks failed")
		}
		return nil
	}
	return command
}

func (options *cliOptions) reviewerRouteWarnings(ctx context.Context, repos ...ink.Repository) []string {
	var warnings []string
	var parentless map[string]bool
	for _, repo := range repos {
		if repo.TaskMode != "cooperative" {
			continue
		}
		route := repo.ReviewerRoute
		if route == nil {
			warnings = append(warnings, repo.Repo+": cooperative repository has no reviewer_route; configure --provider and --target (with --session or --parent if required by the provider), or assign a human reviewer")
			continue
		}
		if strings.TrimSpace(route.Session) != "" || strings.TrimSpace(route.Parent) != "" ||
			(repo.Review != nil && (repo.Review.ReuseDevelopmentThread || repo.Review.RequireSameChannel)) {
			continue
		}
		if parentless == nil {
			parentless = options.parentlessReviewerProviders(ctx)
		}
		if !parentless[route.Provider] {
			warnings = append(warnings, repo.Repo+": cooperative reviewer_route has neither session nor parent; use a provider that declares stateless prepare without placement, or specify --session or --parent")
		}
	}
	return warnings
}

func (options *cliOptions) parentlessReviewerProviders(ctx context.Context) map[string]bool {
	var runtime struct {
		Providers []struct {
			Name         string   `json:"name"`
			Capabilities []string `json:"capabilities"`
		} `json:"providers"`
	}
	parentless := make(map[string]bool)
	if err := options.request(ctx, http.MethodGet, "/v1/runtime", nil, &runtime); err != nil {
		return parentless
	}
	for _, provider := range runtime.Providers {
		caps := provider.Capabilities
		// The dispatcher checks placement before preparing an unresolved route.
		parentless[provider.Name] = slices.Contains(caps, "prepare") &&
			slices.Contains(caps, "prepare_stateless") && !slices.Contains(caps, "placement")
	}
	return parentless
}

func (options *cliOptions) printReviewerRouteWarnings(ctx context.Context, repo ink.Repository) {
	for _, message := range options.reviewerRouteWarnings(ctx, repo) {
		fmt.Fprintf(os.Stderr, "ink: warning: %s\n", message)
	}
}
