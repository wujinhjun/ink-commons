//go:build linux || darwin

package web

import (
	"slices"
	"time"
)

type timelineEvent struct {
	At         time.Time `json:"at"`
	Kind       string    `json:"kind"`
	State      string    `json:"state"`
	SHA        string    `json:"sha,omitempty"`
	Role       string    `json:"role,omitempty"`
	Actor      string    `json:"actor,omitempty"`
	TaskID     string    `json:"task_id,omitempty"`
	AttemptID  string    `json:"attempt_id,omitempty"`
	EventID    string    `json:"event_id,omitempty"`
	ReviewID   int64     `json:"review_id,omitempty"`
	Method     string    `json:"method,omitempty"`
	MergeSHA   string    `json:"merge_sha,omitempty"`
	Event      string    `json:"event,omitempty"`
	Attempts   int       `json:"attempts,omitempty"`
	RetryAt    time.Time `json:"retry_at,omitzero"`
	RequireACK bool      `json:"require_ack,omitempty"`
	HasError   bool      `json:"has_error,omitempty"`
	Active     bool      `json:"active,omitempty"`
	targetSHA  string
}

type timelineRound struct {
	Number  int             `json:"number"`
	Head    string          `json:"head_sha,omitempty"`
	Current bool            `json:"current"`
	Events  []timelineEvent `json:"events"`
}

func (w workInput) events() ([]timelineEvent, time.Time) {
	events := make([]timelineEvent, 0, len(w.History)+len(w.Reviews)+len(w.Alerts))
	activity := w.Pull.UpdatedAt
	w.eachEvent(func(event timelineEvent) {
		events = append(events, event)
		activity = later(activity, event.At)
	})
	return events, activity
}

func (w workInput) eachEvent(add func(timelineEvent)) {
	for _, task := range w.History {
		if task != nil {
			task.events(add)
		}
	}
	if w.Task != nil {
		w.Task.events(add)
	}
	for _, review := range w.Reviews {
		add(timelineEvent{At: review.At, Kind: "review", State: review.State, SHA: review.SHA,
			Role: "reviewer", Actor: review.User.Login, ReviewID: review.ID})
	}
	for _, group := range []struct {
		kind string
		runs []operation
	}{{"auto_merge", w.AutoMerges}, {"notification", w.Notifications}, {"post_approval", w.Approvals}} {
		for _, run := range group.runs {
			add(timelineEvent{At: later(run.Start, later(run.End, run.Updated)), Kind: group.kind, State: run.State,
				SHA: run.SHA, ReviewID: run.ReviewID, EventID: run.EventID, Method: run.Method, MergeSHA: run.MergeSHA, Event: run.Event,
				Attempts: run.Attempts, RetryAt: run.RetryAt, RequireACK: run.RequireACK, HasError: run.Error != ""})
		}
	}
	for _, notice := range w.Alerts {
		add(timelineEvent{At: notice.At, Kind: "alert", State: notice.Code, Active: notice.Active,
			TaskID: notice.TaskID, AttemptID: notice.AttemptID, ReviewID: notice.ReviewID, EventID: notice.EventID, targetSHA: notice.TargetSHA})
	}
	if w.MergeConflict != nil {
		add(timelineEvent{At: w.MergeConflict.Since, Kind: "conflict", State: "observed", SHA: w.Pull.Head.SHA})
	}
}

func (t taskInput) events(add func(timelineEvent)) {
	event := timelineEvent{At: t.At, Kind: "task", State: t.State, SHA: t.SHA, Role: t.Role,
		TaskID: t.TaskID, ReviewID: t.Review, Attempts: t.Tries, RetryAt: t.RetryAt, HasError: t.Error != ""}
	if t.Conflict != nil {
		event.Kind = "conflict_task"
	}
	add(event)
	for _, run := range t.Runs {
		add(timelineEvent{At: later(run.At, run.End), Kind: "attempt", State: run.State,
			SHA: t.SHA, Role: t.Role, TaskID: t.TaskID, ReviewID: t.Review, AttemptID: run.ID, Attempts: run.Number})
	}
	if h := t.Handoff; h != nil {
		for _, step := range []struct {
			state string
			at    time.Time
		}{{"claimed", h.ClaimedAt}, {"submitted", h.SubmittedAt}, {h.State, h.FinishedAt}} {
			if !step.at.IsZero() {
				add(timelineEvent{At: step.at, Kind: "handoff", State: step.state, SHA: t.SHA,
					Role: t.Role, TaskID: t.TaskID, ReviewID: t.Review})
			}
		}
		if !h.Wake.AcceptedAt.IsZero() {
			add(timelineEvent{At: h.Wake.AcceptedAt, Kind: "wake", State: "accepted", SHA: t.SHA, Role: t.Role, TaskID: t.TaskID})
		}
		if h.Notice != nil {
			state := "pending"
			if !h.Notice.SentAt.IsZero() {
				state = "sent"
			}
			add(timelineEvent{At: later(h.Notice.SentAt, h.FinishedAt), Kind: "blocked_notice", State: state, SHA: t.SHA,
				Role: t.Role, TaskID: t.TaskID, Attempts: h.Notice.Attempts, RetryAt: h.Notice.RetryAt, HasError: h.Notice.Error != ""})
		}
	}
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// A head revision starts a round. Reviews, developer rework and side
// effects remain attached to the head they refer to, even after a new push.
func rounds(events []timelineEvent, head string) []timelineRound {
	slices.SortStableFunc(events, func(a, b timelineEvent) int { return a.At.Compare(b.At) })
	reviewHeads := make(map[int64]string)
	taskHeads := make(map[string]string)
	attemptHeads := make(map[string]string)
	eventHeads := make(map[string]string)
	for _, event := range events {
		if event.Kind == "review" && event.ReviewID != 0 {
			reviewHeads[event.ReviewID] = event.SHA
		}
		switch event.Kind {
		case "task", "conflict_task":
			if event.TaskID != "" {
				taskHeads[event.TaskID] = event.SHA
			}
		case "attempt":
			if event.AttemptID != "" {
				attemptHeads[event.AttemptID] = event.SHA
			}
		case "notification":
			if event.EventID != "" {
				eventHeads[event.EventID] = event.SHA
			}
		}
	}
	groups := []timelineRound{}
	byHead := make(map[string]int)
	index := func(sha string) int {
		if position, exists := byHead[sha]; exists {
			return position
		}
		position := len(groups)
		byHead[sha] = position
		groups = append(groups, timelineRound{Number: position + 1, Head: sha, Current: sha != "" && sha == head, Events: []timelineEvent{}})
		return position
	}
	for _, event := range events {
		sha := event.SHA
		if event.Kind == "alert" {
			// The legacy alert SHA represented the head when the alert was raised,
			// even when the source belonged to an older revision.
			sha = attemptHeads[event.AttemptID]
			if sha == "" {
				sha = taskHeads[event.TaskID]
			}
			if sha == "" {
				sha = eventHeads[event.EventID]
			}
		}
		if sha == "" {
			sha = reviewHeads[event.ReviewID]
		}
		if sha == "" {
			sha = event.targetSHA
		}
		i := index(sha)
		groups[i].Events = append(groups[i].Events, event)
	}
	if head != "" {
		index(head)
	}
	return groups
}
