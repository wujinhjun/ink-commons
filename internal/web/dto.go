//go:build linux || darwin

package web

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// These types are the browser contract. Upstream objects are decoded into
// these fields or projected explicitly below. Never expose upstream payloads.
type health struct {
	Status       string `json:"status"`
	Gate         string `json:"gate"`
	LastPoll     string `json:"last_poll"`
	LastGitHubOK string `json:"last_github_ok"`
}

type provider struct {
	Name         string   `json:"name"`
	Capabilities []string `json:"capabilities"`
	Managed      bool     `json:"managed"`
	RequireACK   bool     `json:"require_ack"`
}

type runtimeInfo struct {
	Version            string     `json:"version"`
	Revision           string     `json:"revision"`
	PollSeconds        int        `json:"poll_seconds"`
	ConfigOnly         bool       `json:"config_only"`
	PollGateOpen       bool       `json:"poll_gate_open"`
	WorkspaceFullSlots int        `json:"workspace_full_slots"`
	DeliveringCount    int        `json:"delivering_count"`
	Providers          []provider `json:"providers"`
}

type routeInput struct {
	Provider string `json:"provider"`
	Target   string `json:"target"`
	Session  string `json:"session"`
}

type route struct {
	Provider  string `json:"provider"`
	Target    string `json:"target"`
	SessionID string `json:"session_id,omitempty"`
}

var routeLabel = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:@-]{0,127}$`)

func (s *Server) route(r *routeInput) *route {
	if r == nil {
		return nil
	}
	result := &route{Provider: r.Provider, Target: r.Target}
	if !routeLabel.MatchString(r.Provider) {
		result.Provider = "[redacted]"
	}
	if !routeLabel.MatchString(r.Target) {
		result.Target = "[redacted]"
	}
	if r.Session != "" {
		mac := hmac.New(sha256.New, s.redactionKey[:])
		fmt.Fprintf(mac, "%s\x00%s\x00%s", r.Provider, r.Target, r.Session)
		result.SessionID = hex.EncodeToString(mac.Sum(nil)[:8])
	}
	return result
}

type autoMergePolicy struct {
	Enabled             bool   `json:"enabled"`
	Method              string `json:"method,omitempty"`
	ReuseReaderIdentity bool   `json:"reuse_reader_identity,omitempty"`
}

type repository struct {
	Name           string           `json:"repo"`
	ReviewerLogin  string           `json:"reviewer_login"`
	HumanDeveloper string           `json:"human_developer,omitempty"`
	TaskMode       string           `json:"task_mode,omitempty"`
	AutoMerge      *autoMergePolicy `json:"auto_merge,omitempty"`
}

type configInput struct {
	Values   map[string]json.RawMessage `json:"values"`
	Sources  map[string]string          `json:"sources"`
	Revision int64                      `json:"revision"`
}

type configView struct {
	Repo      string            `json:"repo,omitempty"`
	Effective bool              `json:"effective"`
	Values    map[string]any    `json:"values"`
	Sources   map[string]string `json:"sources"`
	Revision  int64             `json:"revision"`
}

func (s *Server) config(input configInput, repo string, effective bool) configView {
	view := configView{repo, effective, map[string]any{}, map[string]string{}, input.Revision}
	for key, raw := range input.Values {
		var dest any
		switch key {
		case "reviewer_login", "human_developer", "task_mode":
			dest = new(string)
		case "execution.result_seconds", "execution.ack_seconds", "execution.heartbeat_seconds",
			"execution.execution_seconds", "execution.backoff_seconds", "execution.max_attempts":
			dest = new(int)
		case "auto_merge":
			dest = new(autoMergePolicy)
		case "reviewer_route":
			dest = new(routeInput)
		case "task_blocked":
			dest = new(struct {
				Route *routeInput `json:"route"`
			})
		case "post_approval":
			dest = new(struct {
				TimeoutSeconds int `json:"timeout_seconds"`
			})
		case "review":
			dest = new(struct {
				RequireSameChannel     bool `json:"require_same_channel"`
				ReuseDevelopmentThread bool `json:"reuse_development_thread"`
				Context                struct {
					ThreadHistory bool `json:"thread_history"`
				} `json:"context"`
			})
		case "reviewer_command":
			var command string
			if json.Unmarshal(raw, &command) == nil {
				view.Values[key] = map[string]bool{"configured": command != ""}
			}
		}
		if dest != nil && json.Unmarshal(raw, dest) == nil {
			switch value := dest.(type) {
			case *routeInput:
				view.Values[key] = s.route(value)
			case *struct {
				Route *routeInput `json:"route"`
			}:
				view.Values[key] = map[string]*route{"route": s.route(value.Route)}
			default:
				view.Values[key] = dest
			}
			if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
				view.Values[key] = nil
			}
		}
		if source := input.Sources[key]; source == "builtin" || source == "global" || source == "repository" {
			if _, ok := view.Values[key]; ok {
				view.Sources[key] = source
			}
		}
	}
	return view
}

type workspace struct {
	ID         string `json:"id"`
	Repository string `json:"repository,omitempty"`
	Kind       string `json:"kind"`
	State      string `json:"state"`
	Ref        string `json:"ref,omitempty"`
	Branch     string `json:"branch,omitempty"`
	Head       string `json:"head"`
	TaskID     string `json:"task_id,omitempty"`
	Provider   string `json:"provider,omitempty"`
}

type workspaces struct {
	FullSlots   int         `json:"full_slots"`
	Allocations []workspace `json:"allocations"`
}

type push struct {
	Repo     string    `json:"repo"`
	Ref      string    `json:"ref"`
	SHA      string    `json:"sha"`
	At       time.Time `json:"at"`
	Provider string    `json:"provider,omitempty"`
}

type pullInput struct {
	Number         int       `json:"number"`
	Title          string    `json:"title"`
	UpdatedAt      time.Time `json:"updated_at"`
	MergeableState string    `json:"mergeable_state"`
	Head           struct {
		SHA string `json:"sha"`
		Ref string `json:"ref"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

type workflowInput struct {
	State string `json:"state"`
}

type workInput struct {
	Repo          string        `json:"repo"`
	Pull          pullInput     `json:"pull_request"`
	Phase         string        `json:"phase"`
	Workflow      workflowInput `json:"workflow"`
	TaskMode      string        `json:"task_mode"`
	MergeConflict *conflict     `json:"merge_conflict"`
	Developer     assigneeInput `json:"developer"`
	Reviewer      assigneeInput `json:"reviewer"`
	Task          *taskInput    `json:"task"`
	History       []*taskInput  `json:"execution_history"`
	Reviews       []reviewInput `json:"reviews"`
	AutoMerges    []operation   `json:"auto_merges"`
	Notifications []operation   `json:"notifications"`
	Approvals     []operation   `json:"post_approval"`
	Alerts        []alert       `json:"alerts"`
}

type assigneeInput struct {
	Login string      `json:"github_login"`
	Route *routeInput `json:"route"`
}

type assignee struct {
	Login string `json:"github_login"`
	Route *route `json:"route,omitempty"`
}

type conflict struct {
	Since time.Time `json:"since"`
}

type diagnostic struct {
	At      time.Time `json:"created_at"`
	Role    string    `json:"role"`
	SHA     string    `json:"sha"`
	Review  int64     `json:"review_id,omitempty"`
	TaskID  string    `json:"task_id,omitempty"`
	State   string    `json:"delivery"`
	Tries   int       `json:"attempts"`
	RetryAt time.Time `json:"retry_at,omitzero"`
	Stopped bool      `json:"attempts_exhausted,omitempty"`
	Invalid bool      `json:"preparation_invalid,omitempty"`
}

type taskInput struct {
	diagnostic
	Error       string        `json:"error"`
	Handoff     *handoffInput `json:"handoff"`
	Preparation *wakeInput    `json:"preparation"`
	Conflict    *struct{}     `json:"conflict_base"`
	Runs        []struct {
		ID     string    `json:"attempt_id"`
		At     time.Time `json:"created_at"`
		End    time.Time `json:"ended_at"`
		State  string    `json:"state"`
		Number int       `json:"number"`
	} `json:"runs"`
}

type handoffInput struct {
	State        string    `json:"state"`
	Verification string    `json:"verification"`
	ClaimedAt    time.Time `json:"claimed_at"`
	SubmittedAt  time.Time `json:"submitted_at"`
	FinishedAt   time.Time `json:"finished_at"`
	Wake         wakeInput `json:"wake"`
	Notice       *struct {
		Attempts int       `json:"attempts"`
		SentAt   time.Time `json:"sent_at"`
		RetryAt  time.Time `json:"retry_at"`
		Error    string    `json:"error"`
	} `json:"blocked_notice"`
}

type wakeInput struct {
	Preparation         string      `json:"preparation"`
	PreparationAttempts int         `json:"preparation_attempts"`
	RecoveryAttempts    int         `json:"recovery_attempts"`
	Attempts            int         `json:"attempts"`
	AcceptedAt          time.Time   `json:"accepted_at,omitzero"`
	RetryAt             time.Time   `json:"retry_at,omitzero"`
	Error               string      `json:"error"`
	AllocationError     string      `json:"allocation_error"`
	Route               *routeInput `json:"route"`
}

type wakeView struct {
	Preparation         string    `json:"preparation,omitempty"`
	PreparationAttempts int       `json:"preparation_attempts"`
	RecoveryAttempts    int       `json:"recovery_attempts"`
	Attempts            int       `json:"attempts"`
	AcceptedAt          time.Time `json:"accepted_at,omitzero"`
	RetryAt             time.Time `json:"retry_at,omitzero"`
	HasError            bool      `json:"has_error"`
	Route               *route    `json:"route,omitempty"`
}

type taskView struct {
	diagnostic
	HasError     bool      `json:"has_error"`
	HandoffState string    `json:"handoff_state,omitempty"`
	Verification string    `json:"verification,omitempty"`
	ClaimedAt    time.Time `json:"claimed_at,omitzero"`
	SubmittedAt  time.Time `json:"submitted_at,omitzero"`
	FinishedAt   time.Time `json:"finished_at,omitzero"`
	Wake         *wakeView `json:"wake,omitempty"`
	Conflict     bool      `json:"conflict"`
}

func (s *Server) task(task *taskInput) *taskView {
	if task == nil {
		return nil
	}
	view := &taskView{diagnostic: task.diagnostic, HasError: task.Error != "", Conflict: task.Conflict != nil}
	wake := task.Preparation
	if handoff := task.Handoff; handoff != nil {
		view.HandoffState = handoff.State
		switch handoff.Verification {
		case "waiting for GitHub verification", "waiting for GitHub PR observation",
			"waiting for GitHub to observe submitted new_sha", "waiting for the specified GitHub review and identity",
			"GitHub verification unavailable; retrying on the next poll",
			"PR closed or moved to Draft; handoff recorded without claiming completion",
			"submitted SHA was superseded by another head",
			"reviewed head has changed; handoff recorded for the old task":
			view.Verification = handoff.Verification
		default:
			if handoff.Verification != "" {
				view.Verification = "See daemon diagnostics for verification details"
			}
		}
		view.ClaimedAt, view.SubmittedAt, view.FinishedAt = handoff.ClaimedAt, handoff.SubmittedAt, handoff.FinishedAt
		wake = &handoff.Wake
	}
	if wake != nil {
		view.Wake = &wakeView{wake.Preparation, wake.PreparationAttempts, wake.RecoveryAttempts, wake.Attempts,
			wake.AcceptedAt, wake.RetryAt, wake.Error != "" || wake.AllocationError != "", s.route(wake.Route)}
	}
	return view
}

type reviewInput struct {
	At    time.Time `json:"submitted_at"`
	SHA   string    `json:"commit_id"`
	State string    `json:"state"`
	ID    int64     `json:"id"`
	User  struct {
		Login string `json:"login"`
	} `json:"user"`
}

type operation struct {
	EventID    string    `json:"event_id"`
	State      string    `json:"state"`
	SHA        string    `json:"sha"`
	ReviewID   int64     `json:"review_id"`
	Event      string    `json:"event"`
	Method     string    `json:"method"`
	MergeSHA   string    `json:"merge_sha"`
	Attempts   int       `json:"attempts"`
	RequireACK bool      `json:"require_ack"`
	RetryAt    time.Time `json:"retry_at"`
	Start      time.Time `json:"started_at"`
	End        time.Time `json:"finished_at"`
	Updated    time.Time `json:"updated_at"`
	Error      string    `json:"error"`
}

type alertTarget struct {
	TaskID    string `json:"task_id,omitempty"`
	AttemptID string `json:"attempt_id,omitempty"`
	ReviewID  int64  `json:"review_id,omitempty"`
	EventID   string `json:"event_id,omitempty"`
	TargetSHA string `json:"target_sha,omitempty"`
}

type alert struct {
	alertTarget
	Code   string    `json:"code"`
	SHA    string    `json:"sha"`
	Active bool      `json:"active"`
	At     time.Time `json:"created_at"`
}

type workSummary struct {
	Repo       string    `json:"repo"`
	Number     int       `json:"number"`
	Title      string    `json:"title"`
	Phase      string    `json:"phase"`
	Workflow   string    `json:"workflow"`
	Bucket     string    `json:"bucket"`
	Activity   time.Time `json:"activity_at,omitzero"`
	AlertCodes []string  `json:"alert_codes"`
	Conflict   bool      `json:"conflict"`
}

func (w workInput) summary(activity time.Time) workSummary {
	result := workSummary{
		Repo: w.Repo, Number: w.Pull.Number, Title: w.Pull.Title, Phase: w.Phase,
		Workflow: w.Workflow.State, AlertCodes: []string{}, Activity: activity,
		Conflict: w.MergeConflict != nil || w.Pull.MergeableState == "dirty" ||
			(w.Task != nil && w.Task.Conflict != nil),
	}
	seen := make(map[string]bool)
	for _, notice := range w.Alerts {
		if notice.Active && !seen[notice.Code] {
			seen[notice.Code] = true
			result.AlertCodes = append(result.AlertCodes, notice.Code)
		}
	}
	result.Bucket = result.bucket()
	return result
}

type summaryInput struct {
	workSummary
	LastActivity time.Time `json:"last_activity_at"`
}

type overviewInput struct {
	Repo          string          `json:"repo"`
	Pull          *pullInput      `json:"pull_request"`
	Number        int             `json:"number"`
	Title         string          `json:"title"`
	Phase         string          `json:"phase"`
	Workflow      json.RawMessage `json:"workflow"`
	AlertCodes    []string        `json:"alert_codes"`
	Conflict      bool            `json:"conflict"`
	LastActivity  time.Time       `json:"last_activity_at"`
	MergeConflict *conflict       `json:"merge_conflict"`
	Task          *taskInput      `json:"task"`
	History       []*taskInput    `json:"execution_history"`
	Reviews       []reviewInput   `json:"reviews"`
	AutoMerges    []operation     `json:"auto_merges"`
	Notifications []operation     `json:"notifications"`
	Approvals     []operation     `json:"post_approval"`
	Alerts        []alert         `json:"alerts"`
}

func projectWorkSummary(data []byte) (workSummary, error) {
	var input overviewInput
	if err := json.NewDecoder(bytes.NewReader(data)).Decode(&input); err != nil {
		return workSummary{}, err
	}
	// Older daemons ignore view=summary and return full Work records.
	if input.Pull != nil {
		var wf workflowInput
		if len(input.Workflow) > 0 {
			if err := json.Unmarshal(input.Workflow, &wf); err != nil {
				return workSummary{}, err
			}
		}
		legacy := workInput{
			Repo: input.Repo, Pull: *input.Pull, Phase: input.Phase, Workflow: wf,
			MergeConflict: input.MergeConflict, Task: input.Task, History: input.History,
			Reviews: input.Reviews, AutoMerges: input.AutoMerges, Notifications: input.Notifications,
			Approvals: input.Approvals, Alerts: input.Alerts,
		}
		activity := legacy.Pull.UpdatedAt
		legacy.eachEvent(func(event timelineEvent) {
			activity = later(activity, event.At)
		})
		return legacy.summary(activity), nil
	}
	var wf string
	if len(input.Workflow) > 0 {
		if err := json.Unmarshal(input.Workflow, &wf); err != nil {
			return workSummary{}, err
		}
	}
	compact := summaryInput{
		workSummary: workSummary{
			Repo: input.Repo, Number: input.Number, Title: input.Title, Phase: input.Phase,
			Workflow: wf, AlertCodes: input.AlertCodes, Conflict: input.Conflict,
		},
		LastActivity: input.LastActivity,
	}
	return compact.summary(), nil
}

func (w summaryInput) summary() workSummary {
	result := w.workSummary
	result.Activity = w.LastActivity
	if result.AlertCodes == nil {
		result.AlertCodes = []string{}
	}
	result.Bucket = result.bucket()
	return result
}

func (w workSummary) bucket() string {
	switch {
	case w.Workflow == "needs_attention" || len(w.AlertCodes) != 0:
		return "attention"
	case w.Phase == "merged" || w.Phase == "closed" || w.Phase == "draft" || w.Phase == "unclaimed":
		return "inactive"
	case w.Conflict || w.Phase == "changes_requested":
		return "dev"
	case w.Phase == "approved":
		return "merge"
	case w.Phase == "review_pending":
		return "review"
	default:
		return "inactive"
	}
}

type workDetail struct {
	workSummary
	Head      string          `json:"head_sha"`
	HeadRef   string          `json:"head_ref"`
	BaseRef   string          `json:"base_ref"`
	TaskMode  string          `json:"task_mode"`
	Developer assignee        `json:"developer"`
	Reviewer  assignee        `json:"reviewer"`
	Task      *taskView       `json:"task,omitempty"`
	Rounds    []timelineRound `json:"rounds"`
	Alerts    []alert         `json:"alerts"`
}

func (s *Server) detail(w workInput) workDetail {
	events, activity := w.events()
	return workDetail{
		workSummary: w.summary(activity),
		Head:        w.Pull.Head.SHA, HeadRef: w.Pull.Head.Ref, BaseRef: w.Pull.Base.Ref, TaskMode: w.TaskMode,
		Developer: assignee{w.Developer.Login, s.route(w.Developer.Route)},
		Reviewer:  assignee{w.Reviewer.Login, s.route(w.Reviewer.Route)},
		Task:      s.task(w.Task), Rounds: rounds(events, w.Pull.Head.SHA), Alerts: w.Alerts,
	}
}

func compareSummary(a, b workSummary) int {
	if (a.Bucket == "attention") != (b.Bucket == "attention") {
		if a.Bucket == "attention" {
			return -1
		}
		return 1
	}
	if order := b.Activity.Compare(a.Activity); order != 0 {
		return order
	}
	if order := strings.Compare(a.Repo, b.Repo); order != 0 {
		return order
	}
	return b.Number - a.Number
}
