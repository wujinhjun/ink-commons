//go:build linux || darwin

package main

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestCLIParseErrorsHonorJSONFlag(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		json bool
	}{
		{"unknown command", []string{"bogus", "--json"}, true},
		{"unknown flag", []string{"repo", "list", "--nonesuch", "--json"}, true},
		{"explicit true", []string{"repo", "list", "--nonesuch", "--json=true"}, true},
		{"explicit false", []string{"repo", "list", "--json", "--nonesuch", "--json=false"}, false},
		{"literal after delimiter", []string{"repo", "list", "--", "--json"}, false},
		{"flag argument", []string{"repo", "update", "--values", "--json", "--nonesuch"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			if status := executeCLI(tc.args, &stderr); status != 1 {
				t.Fatalf("exit status %d, stderr %s", status, &stderr)
			}
			if !tc.json {
				if !strings.HasPrefix(stderr.String(), "ink: ") {
					t.Fatalf("expected text diagnostics: %s", &stderr)
				}
				return
			}
			var problem map[string]string
			if err := json.Unmarshal(stderr.Bytes(), &problem); err != nil || problem["error"] == "" || len(problem) != 1 {
				t.Fatalf("expected a JSON error object: %s", &stderr)
			}
		})
	}
}

func TestTaskHelpShowsOnlyItsOwnFlags(t *testing.T) {
	for _, tc := range []struct {
		action string
		flags  string
	}{
		{"status", "task"},
		{"retry", "claim-file task"},
		{"claim", "claim-file github-login provider replace-route session target task"},
		{"submit", "claim-file handoff new-sha outcome reason request-id review-id task"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			_, root := cli()
			var help bytes.Buffer
			root.SetOut(&help)
			root.SetArgs([]string{"task", tc.action, "--help"})
			if err := root.Execute(); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, line := range strings.Split(help.String(), "\n") {
				// Only inspect flag definitions. Help text can mention other flags.
				fields := strings.Fields(line)
				if len(fields) > 0 && strings.HasPrefix(fields[0], "--") {
					name := strings.TrimPrefix(fields[0], "--")
					if name != "data" && name != "json" {
						got = append(got, name)
					}
				}
			}
			if strings.Join(got, " ") != tc.flags {
				t.Fatalf("help flags = %v, want %s\n%s", got, tc.flags, &help)
			}
		})
	}
}

func TestOperationalCommandsHaveShortDescriptions(t *testing.T) {
	_, root := cli()
	for _, group := range root.Commands() {
		switch group.Name() {
		case "work", "repo", "task", "notification", "hook", "workspace":
			for _, command := range group.Commands() {
				if command.Short == "" {
					t.Errorf("%s has no short description", command.CommandPath())
				}
			}
		}
	}
}

func TestCLIRequiredFlagsAndGroupsInJSONDiagnostics(t *testing.T) {
	const ref = "acme/project#42"
	const id = "adc7cce5-be48-4feb-8420-a7684b4d8ff1"
	submit := []string{"task", "submit", "--task", id, "--handoff", "--request-id", "stable"}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"task", "status"}, `required flag(s) "task"`},
		{[]string{"task", "retry"}, `required flag(s) "task"`},
		{[]string{"task", "claim"}, `required flag(s) "task"`},
		{[]string{"task", "submit", "--handoff", "--request-id", "stable"}, `required flag(s) "task"`},
		{[]string{"task", "submit", "--task", id}, `required flag(s) "handoff", "request-id"`},
		{[]string{"task", "status", "--claim-file", "custom"}, "invalid flags; see ink task status --help"},
		{[]string{"task", "claim", "--task", id, "--target", "review"}, "group [provider target session]"},
		{[]string{"task", "claim", "--task", id, "--replace-route"}, "--replace-route requires --provider, --target and --session"},
		{[]string{"task", "claim", "--task", id, "--provider=p", "--target=t", "--session=s", "--github-login=human"}, "none of the others can be"},
		{append(slices.Clone(submit), "--new-sha", "sha", "--review-id", "42"), "none of the others can be"},
		{append(slices.Clone(submit), "--new-sha", "sha", "--outcome", "blocked"), "none of the others can be"},
		{append(slices.Clone(submit), "--new-sha", "sha", "--reason", "blocked"), "none of the others can be"},
		{append(slices.Clone(submit), "--outcome", "blocked", "--reason= "), "--outcome blocked requires --reason"},
		{append(slices.Clone(submit), "--outcome", "blocked", "--review-id", "42"), "--review-id cannot be used with --outcome blocked"},
		{append(slices.Clone(submit), "--outcome", "APPROVED"), "requires a positive --review-id"},
		{append(slices.Clone(submit), "--review-id", "42"), "use --review-id with --outcome"},
		{append(slices.Clone(submit), "--outcome", "COMMENTED", "--review-id", "42"), "use --review-id with --outcome"},
		{append(slices.Clone(submit), "--outcome", "blocked", "--reason", "missing input", "--handoff=false"), "--handoff must be true"},
		{[]string{"context", ref}, `required flag(s) "sha"`},
		{[]string{"notification", "ack"}, `required flag(s) "event"`},
		{[]string{"notification", "status"}, `required flag(s) "event"`},
		{[]string{"workspace", "acquire"}, `required flag(s) "request-id"`},
		{[]string{"workspace", "release"}, `required flag(s) "id"`},
		{[]string{"workspace", "remove"}, `required flag(s) "id"`},
		{[]string{"work", "link", ref, "--provider", "executor"}, "group [provider target session]"},
		{[]string{"work", "assign", ref, "--role", "reviewer", "--human", "--github-command=cli"}, "none of the others can be"},
		{[]string{"review", ref, "--github-login=human", "--human", "--parent=channel"}, "none of the others can be"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			var stderr bytes.Buffer
			if status := executeCLI(append(tc.args, "--json"), &stderr); status != 1 {
				t.Fatalf("exit status %d", status)
			}
			var problem map[string]string
			if err := json.Unmarshal(stderr.Bytes(), &problem); err != nil || !strings.Contains(problem["error"], tc.want) {
				t.Fatalf("got %s, want JSON error containing %q", &stderr, tc.want)
			}
		})
	}
}
