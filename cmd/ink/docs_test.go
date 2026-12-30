//go:build linux || darwin

package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/pflag"
	"github.com/wujinhjun/ink-commons/skills"
)

func TestDocumentedAssignmentsIdentifyAgentOrHuman(t *testing.T) {
	example := regexp.MustCompile("(?m)(?:^|`)ink (?:review|work (?:link|assign)) [^\n`]+")
	files := []string{
		"README.md", "README.zh-CN.md",
		"docs/cli.md", "docs/handoff.md", "docs/adapters.md", "docs/migration.md", "docs/deployment.md",
		"skills/ink-commons-review/SKILL.md",
	}
	check := func(source, markdown string) {
		t.Helper()
		markdown = strings.ReplaceAll(markdown, "\\\n", " ")
		for _, command := range example.FindAllString(markdown, -1) {
			command = strings.TrimSpace(strings.TrimPrefix(command, "`"))
			if command == "ink review PR_URL|OWNER/REPO#NUMBER" || (command == "ink work assign --role reviewer" || command == "ink work assign --role developer") {
				continue // Syntax and references to other commands.
			}
			flags := strings.Fields(command)
			if strings.HasPrefix(command, "ink review ") && len(flags) == 3 {
				continue // Repository reviewer and recorded or environment developer.
			}
			if slices.Contains(flags, "--human") {
				if !slices.Contains(flags, "--github-login") || slices.Contains(flags, "--provider") {
					t.Errorf("%s: incomplete human assignment %q", source, command)
				}
			} else if !slices.Contains(flags, "--provider") || !slices.Contains(flags, "--target") ||
				(strings.HasPrefix(command, "ink work link ") && !slices.Contains(flags, "--session")) {
				t.Errorf("%s: incomplete agent route in %q", source, command)
			}
		}
	}
	for _, file := range files {
		data, err := os.ReadFile(filepath.Join("..", "..", file))
		if err != nil {
			t.Fatal(err)
		}
		check(file, string(data))
	}
	check("bundled workflow skill", string(skills.Workflow))
}

func TestDocumentedTaskFlagsMatchCLI(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "cli.md"))
	if err != nil {
		t.Fatal(err)
	}
	flag := regexp.MustCompile(`--([a-z][a-z-]*)`)
	for _, action := range []string{"claim", "status", "submit", "retry"} {
		row := regexp.MustCompile("(?m)^\\| `ink task " + action + " .*").Find(data)
		if row == nil {
			t.Fatalf("missing CLI reference for task %s", action)
		}
		cmd := taskCommand(&cliOptions{}, action)
		var flags []string
		for _, match := range flag.FindAllSubmatch(row, -1) {
			name := string(match[1])
			if cmd.Flags().Lookup(name) == nil {
				t.Errorf("task %s documents unknown --%s", action, name)
			}
			flags = append(flags, name)
		}
		cmd.Flags().VisitAll(func(f *pflag.Flag) {
			if !slices.Contains(flags, f.Name) {
				t.Errorf("task %s omits --%s from the CLI reference", action, f.Name)
			}
		})
	}
}
