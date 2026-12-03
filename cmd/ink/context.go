//go:build linux || darwin

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"time"

	"github.com/spf13/cobra"
	"github.com/wujinhjun/ink-commons/internal/execution"
)

var gitSHA = regexp.MustCompile(`^[a-f0-9]{40}$`)

func readContext(options *cliOptions) *cobra.Command {
	command := &cobra.Command{Use: "context PR_URL|OWNER/REPO#NUMBER", Short: "Read review conversation context", Args: cobra.ExactArgs(1)}
	flags := command.Flags()
	sha := flags.String("sha", "", "current PR head SHA supplied by the reviewer task (required)")
	before := flags.String("before", "", "review cutoff or next_before from the previous page")

	_ = command.MarkFlagRequired("sha")

	command.RunE = func(_ *cobra.Command, args []string) error {
		if !gitSHA.MatchString(*sha) {
			return errors.New("--sha must be a 40-character lowercase hexadecimal SHA")
		}
		path, err := workPath(args[0])
		if err != nil {
			return err
		}
		dir, err := options.directory()
		if err != nil {
			return err
		}
		query := url.Values{"sha": {*sha}}
		if *before != "" {
			query.Set("before", *before)
		}
		res, err := localClient(dir, 30*time.Second).Get("http://ink" + path + "/context?" + query.Encode())
		if err != nil {
			return errors.New("daemon unavailable while reading context")
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			var problem struct {
				Error string `json:"error"`
			}
			_ = json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&problem)
			return daemonProblem(res.StatusCode, problem.Error)
		}
		var page execution.ConversationPage
		if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&page); err != nil {
			return fmt.Errorf("invalid context response")
		}
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(page)
	}
	return command
}
