//go:build linux || darwin

package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
	"github.com/wujinhjun/ink-commons/internal/execution"
	"github.com/wujinhjun/ink-commons/internal/ink"
)

type taskCredential struct {
	TaskID    string           `json:"task_id"`
	Token     string           `json:"token"`
	Route     *execution.Route `json:"route,omitempty"`
	Login     string           `json:"github_login,omitempty"`
	Rejected  bool             `json:"rejected,omitempty"`
	AttemptID string           `json:"attempt_id,omitempty"`
}

func taskCommand(options *cliOptions, action string) *cobra.Command {
	short := map[string]string{
		"status": "Show task and verification status",
		"retry":  "Retry a blocked task with its original credential",
		"claim":  "Claim a task as its assigned agent or human",
		"submit": "Hand off a task with result evidence or a blocker",
	}
	command := &cobra.Command{Use: action, Short: short[action], Args: cobra.NoArgs}
	flags := command.Flags()
	taskID := flags.String("task", "", "task ID from the wake or work API (required)")
	_ = command.MarkFlagRequired("task")

	var claimFile, login string
	var route execution.Route
	var replaceRoute bool
	var submission ink.HandoffSubmission
	if action != "status" {
		flags.StringVar(&claimFile, "claim-file", "", "private credential file (default: state directory/claims/TASK.json)")
	}
	switch action {
	case "claim":
		flags.StringVar(&login, "github-login", "", "assigned human login (exclusive with explicit route flags)")
		flags.StringVar(&route.Provider, "provider", "", "assigned execution provider (requires --target and --session)")
		flags.StringVar(&route.Target, "target", "", "assigned execution target (requires --provider and --session)")
		flags.StringVar(&route.Session, "session", "", "assigned execution session (requires --provider and --target)")
		flags.BoolVar(&replaceRoute, "replace-route", false, "replace a saved route after a confirmed rejected claim (requires --provider, --target and --session)")
		command.MarkFlagsRequiredTogether("provider", "target", "session")
		for _, name := range []string{"provider", "target", "session", "replace-route"} {
			command.MarkFlagsMutuallyExclusive("github-login", name)
		}
	case "submit":
		flags.StringVar(&submission.RequestID, "request-id", "", "stable idempotency key for this submission (required)")
		flags.BoolVar(&submission.Handoff, "handoff", false, "confirm all task tools and writes have finished (required)")
		flags.StringVar(&submission.NewSHA, "new-sha", "", "pushed developer result SHA (exclusive with reviewer or blocked evidence)")
		flags.Int64Var(&submission.ReviewID, "review-id", 0, "formal GitHub review ID (requires --outcome APPROVED or CHANGES_REQUESTED)")
		flags.StringVar(&submission.Outcome, "outcome", "", "APPROVED or CHANGES_REQUESTED with --review-id, or blocked with --reason")
		flags.StringVar(&submission.Reason, "reason", "", "reason (required with --outcome blocked)")
		_ = command.MarkFlagRequired("request-id")
		_ = command.MarkFlagRequired("handoff")
		for _, name := range []string{"review-id", "outcome", "reason"} {
			command.MarkFlagsMutuallyExclusive("new-sha", name)
		}
		command.MarkFlagsMutuallyExclusive("review-id", "reason")
		command.MarkFlagsOneRequired("new-sha", "review-id", "outcome")
	}

	command.RunE = func(_ *cobra.Command, _ []string) error {
		if _, err := uuid.Parse(*taskID); err != nil {
			return errors.New("--task must be a task UUID")
		}
		var claimRoute execution.Route
		switch action {
		case "claim":
			login = strings.TrimSpace(login)
			switch {
			case flags.Changed("github-login"):
				if login == "" {
					return errors.New("--github-login must name the assigned human")
				}
			case flags.Changed("provider"):
				if !route.Valid(false) {
					return errors.New("--provider, --target and --session must all be nonempty")
				}
				claimRoute = route
			case flags.Changed("replace-route"):
				return errors.New("--replace-route requires --provider, --target and --session")
			default:
				claimRoute = routeFromEnv(os.Getenv)
			}
		case "submit":
			if err := validateTaskSubmission(flags.Changed("new-sha"), flags.Changed("review-id"), submission); err != nil {
				return err
			}
		}
		dir, err := options.directory()
		if err != nil {
			return err
		}
		path := "http://ink/v1/tasks/" + *taskID
		method := http.MethodGet
		var body io.Reader
		credentialPath := ""
		claimToken := ""
		claimAttemptID := ""
		if action != "status" {
			file := claimFile
			if file == "" {
				folder := filepath.Join(dir, "claims")
				if err := os.MkdirAll(folder, 0700); err != nil {
					return err
				}
				info, err := os.Lstat(folder)
				if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
					return errors.New("claims directory must be a private real directory")
				}
				file = filepath.Join(folder, *taskID+".json")
			}
			lock, err := lockTaskCredential(file)
			if err != nil {
				return err
			}
			defer unlockTaskCredential(lock)
			credentialPath = file
			credential, err := readTaskCredential(file)
			if errors.Is(err, os.ErrNotExist) && action == "claim" {
				credential = taskCredential{TaskID: *taskID, Login: login}
				if claimRoute.Valid(false) {
					credential.Route = &claimRoute
				} else if login == "" {
					return errors.New("claim requires the assigned agent route environment or --github-login for a human task")
				}
				token := make([]byte, 32)
				if _, err := rand.Read(token); err != nil {
					return err
				}
				credential.Token = hex.EncodeToString(token)
				data, _ := json.Marshal(credential)
				// Persist before sending so an ambiguous response can be recovered without
				// minting another identity. O_EXCL prevents competing wakes replacing it.
				if err := writeTaskCredential(file, append(data, '\n')); err != nil {
					if !errors.Is(err, os.ErrExist) {
						return err
					}
					credential, err = readTaskCredential(file)
					if err != nil {
						return err
					}
				}
			} else if err != nil {
				return fmt.Errorf("read private claim credential: %w", err)
			}
			if credential.TaskID != *taskID || len(credential.Token) < 32 {
				return errors.New("claim file does not belong to this task")
			}
			if action == "claim" {
				switch {
				case replaceRoute:
					credential.Route = &claimRoute
					credential.Login = ""
					credential.Rejected = false
				case credential.Rejected:
					switch {
					case claimRoute.Valid(false):
						credential.Route = &claimRoute
						credential.Login = ""
					case login != "":
						credential.Route = nil
						credential.Login = login
					default:
						return errors.New("previous claim was rejected; supply the assigned route with --provider/--target/--session or --github-login")
					}
					credential.Rejected = false
				case credential.Route != nil && (claimRoute.Provider != credential.Route.Provider || claimRoute.Target != credential.Route.Target || claimRoute.Session != credential.Route.Session):
					return errors.New("claim file belongs to another agent route; after a confirmed 403 retry with --replace-route and the assigned route")
				}
				attemptID, err := newAttemptID()
				if err != nil {
					return err
				}
				credential.AttemptID = attemptID
				if err := replaceTaskCredential(file, credential); err != nil {
					return fmt.Errorf("record claim attempt: %w", err)
				}
				claimToken = credential.Token
				claimAttemptID = credential.AttemptID
			}
			input := struct {
				Token      string                 `json:"token"`
				Route      *execution.Route       `json:"route,omitempty"`
				Login      string                 `json:"github_login,omitempty"`
				Submission *ink.HandoffSubmission `json:"submission,omitempty"`
			}{Token: credential.Token, Route: credential.Route, Login: credential.Login}
			if action == "submit" {
				input.Submission = &submission
			}
			data, err := json.Marshal(input)
			if err != nil {
				return err
			}
			body = bytes.NewReader(data)
			method = http.MethodPost
			path += "/" + action
		}
		req, err := http.NewRequest(method, path, body)
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := localClient(dir, 10*time.Second).Do(req)
		if err != nil {
			return errors.New("daemon unavailable; keep the claim file and retry the same request, do not repeat code work")
		}
		defer res.Body.Close()
		data, err := io.ReadAll(io.LimitReader(res.Body, (1<<20)+1))
		if err != nil {
			return err
		}
		if len(data) > 1<<20 {
			return errors.New("task response too large")
		}
		if res.StatusCode != 200 {
			var problem struct {
				Error string `json:"error"`
			}
			_ = json.Unmarshal(data, &problem)
			if action == "claim" && res.StatusCode == http.StatusForbidden {
				if credentialPath != "" {
					if err := markTaskCredentialRejected(credentialPath, *taskID, claimToken, claimAttemptID); err != nil {
						return fmt.Errorf("%v; failed to record rejected claim: %w", daemonProblem(res.StatusCode, problem.Error), err)
					}
				}
				return fmt.Errorf("%v; the claim was rejected and can be retried with the assigned route or --github-login", daemonProblem(res.StatusCode, problem.Error))
			}
			return daemonProblem(res.StatusCode, problem.Error)
		}
		if options.json {
			if !json.Valid(data) {
				return errors.New("invalid JSON task response")
			}
			return printJSON(json.RawMessage(data))
		}
		_, err = os.Stdout.Write(data)
		return err
	}
	return command
}

func validateTaskSubmission(newSHA, reviewID bool, submission ink.HandoffSubmission) error {
	if strings.TrimSpace(submission.RequestID) == "" || len(submission.RequestID) > 200 {
		return errors.New("--request-id must be nonempty and at most 200 bytes")
	}
	if !submission.Handoff {
		return errors.New("--handoff must be true after all task work has stopped")
	}
	if newSHA {
		if !gitSHA.MatchString(submission.NewSHA) || strings.Trim(submission.NewSHA, "0") == "" {
			return errors.New("--new-sha must be a valid pushed commit SHA")
		}
		return nil
	}
	switch submission.Outcome {
	case "blocked":
		if reviewID {
			return errors.New("--review-id cannot be used with --outcome blocked")
		}
		if strings.TrimSpace(submission.Reason) == "" {
			return errors.New("--outcome blocked requires --reason")
		}
	case "APPROVED", "CHANGES_REQUESTED":
		if submission.ReviewID <= 0 {
			return errors.New("--outcome APPROVED or CHANGES_REQUESTED requires a positive --review-id")
		}
	default:
		return errors.New("use --review-id with --outcome APPROVED or CHANGES_REQUESTED, or use --outcome blocked with --reason")
	}
	return nil
}

func markTaskCredentialRejected(path, taskID, token, attemptID string) error {
	credential, err := readTaskCredential(path)
	if err != nil {
		return err
	}
	if credential.TaskID != taskID || len(credential.Token) < 32 {
		return errors.New("claim file does not belong to this task")
	}
	if token == "" || credential.Token != token || attemptID == "" || credential.AttemptID != attemptID {
		// A delayed rejection belongs to an older attempt; a newer route may
		// already own this credential. Never let it overwrite the newer state.
		return nil
	}
	credential.Rejected = true
	return replaceTaskCredential(path, credential)
}

func newAttemptID() (string, error) {
	value := make([]byte, 16)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return hex.EncodeToString(value), nil
}

func lockTaskCredential(path string) (*os.File, error) {
	// O_NOFOLLOW prevents a custom --claim-file sidecar from redirecting the
	// lock to an unrelated file. Never chmod an existing lock: only accept a
	// private regular file that was created with the expected mode.
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	info, err := lock.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		lock.Close()
		return nil, errors.New("claim lock must be a private regular file")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return lock, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			lock.Close()
			return nil, err
		}
		if time.Now().After(deadline) {
			lock.Close()
			return nil, errors.New("claim credential is locked by another attempt")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func unlockTaskCredential(lock *os.File) {
	_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	_ = lock.Close()
}

func replaceTaskCredential(path string, credential taskCredential) error {
	data, err := json.Marshal(credential)
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-")
	if err != nil {
		return err
	}
	name := temp.Name()
	defer os.Remove(name)
	if err := temp.Chmod(0600); err != nil {
		temp.Close()
		return err
	}
	if _, err := temp.Write(append(data, '\n')); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

func readTaskCredential(path string) (taskCredential, error) {
	var c taskCredential
	info, err := os.Lstat(path)
	if err != nil {
		return c, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 8192 {
		return c, errors.New("claim credential must be a private regular file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	err = json.Unmarshal(data, &c)
	return c, err
}

func writeTaskCredential(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		return err
	}
	return f.Sync()
}
