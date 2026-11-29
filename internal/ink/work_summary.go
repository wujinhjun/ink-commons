//go:build linux || darwin

package ink

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"net/http"
	"time"

	"github.com/wujinhjun/ink-commons/internal/ink/statedb"
)

// This derived table can be recreated from the v7 ledger. Opening a database
// written by an older daemon rebuilds missing or outdated projections.
//
//go:embed sql/work_summaries.sql
var workSummarySchema string

type workSummary struct {
	Repo         string    `json:"repo"`
	Number       int       `json:"number"`
	Title        string    `json:"title"`
	Phase        string    `json:"phase"`
	Workflow     string    `json:"workflow"`
	Conflict     bool      `json:"conflict"`
	AlertCodes   []string  `json:"alert_codes"`
	LastActivity time.Time `json:"last_activity_at,omitzero"`
}

func (w *Work) summarize() workSummary {
	item := workSummary{
		Repo: w.Repo, Number: w.Pull.Number, Title: w.Pull.Title, Phase: w.Phase, Workflow: w.Workflow.State,
		Conflict:   w.MergeConflict != nil || w.Pull.MergeableState == "dirty" || (w.Task != nil && w.Task.ConflictBase != nil),
		AlertCodes: []string{},
	}
	// Keep these activity sources in sync with the dashboard's detail timeline.
	add := func(times ...time.Time) {
		for _, at := range times {
			if at.After(item.LastActivity) {
				item.LastActivity = at.UTC()
			}
		}
	}
	if w.Pull.UpdatedAt != nil {
		add(*w.Pull.UpdatedAt)
	}
	if w.MergeConflict != nil {
		add(w.MergeConflict.Since)
	}
	for _, task := range w.executionTasks() {
		if task == nil {
			continue
		}
		add(task.CreatedAt)
		for _, run := range task.Runs {
			add(run.CreatedAt, run.EndedAt)
		}
		if h := task.Handoff; h != nil {
			add(h.ClaimedAt, h.SubmittedAt, h.FinishedAt)
			if h.Wake.AcceptedAt != nil {
				add(*h.Wake.AcceptedAt)
			}
			if h.BlockedNotice != nil {
				add(h.BlockedNotice.SentAt)
			}
		}
	}
	for _, review := range w.Reviews {
		add(review.SubmittedAt)
	}
	for _, run := range w.AutoMerges {
		add(run.UpdatedAt)
	}
	for _, run := range w.Notifications {
		add(run.StartedAt, run.FinishedAt)
	}
	for _, run := range w.Approvals {
		add(run.StartedAt, run.FinishedAt)
	}
	seen := make(map[string]bool)
	for _, alert := range w.Alerts {
		add(alert.CreatedAt)
		if alert.Active && !seen[alert.Code] {
			seen[alert.Code] = true
			item.AlertCodes = append(item.AlertCodes, alert.Code)
		}
	}
	return item
}

func writeWorkSummary(tx *sql.Tx, work *Work, revision int64) error {
	payload, err := json.Marshal(work.summarize())
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO work_summaries(work_id, revision, payload) VALUES (?, ?, ?)
		ON CONFLICT(work_id) DO UPDATE SET revision = excluded.revision, payload = excluded.payload`,
		keyForWork(work), revision, string(payload))
	return err
}

func (s *stateStore) initializeWorkSummaries() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(workSummarySchema); err != nil {
		return err
	}
	rows, err := tx.Query(`SELECT w.id FROM work_items w LEFT JOIN work_summaries b ON b.work_id = w.id
		WHERE b.revision IS NULL OR b.revision <> w.revision`)
	if err != nil {
		return err
	}
	var missing []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		missing = append(missing, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	q := statedb.New(tx)
	for _, id := range missing {
		row, err := q.LoadWork(context.Background(), id)
		work, err := decodeWork(row.Revision, row.Payload, err)
		if err != nil {
			return err
		}
		if err := writeWorkSummary(tx, work, row.Revision); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *stateStore) listWorkSummaries(ctx context.Context) ([]workSummary, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT payload FROM work_summaries ORDER BY work_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	summaries := []workSummary{}
	for rows.Next() {
		var item workSummary
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(payload, &item); err != nil {
			return nil, err
		}
		summaries = append(summaries, item)
	}
	return summaries, rows.Err()
}

func (s *Service) listWorkSummaries(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.listWorkSummaries(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	reply(w, http.StatusOK, items)
}
