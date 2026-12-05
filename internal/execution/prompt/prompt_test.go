package prompt

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/wujinhjun/ink-commons/internal/execution"
)

func TestDeliver(t *testing.T) {
	task := execution.Delivery{
		Role: "reviewer", SHA: "abc", GitHubLogin: "reviewer[bot]", GitHubCommand: "review-cli",
		URL: "https://github.com/acme/project/pull/42", Feedback: "previous review was for another SHA",
	}
	p := Deliver(task)
	requireText(t, p.Instructions, "abc", "reviewer[bot]", "review-cli", "Verify", "formal APPROVED or CHANGES_REQUESTED", task.Feedback)
	if p.Commands != nil || strings.Contains(p.Instructions, "ink context") {
		t.Fatal("included history without a cutoff")
	}
	task.ContextBefore = "2026-12-04T00:00:00Z"
	p = Deliver(task)
	requireText(t, p.Instructions, p.Commands.ContextCommand, "next_before", "background only", "Report a blocker")
	checkCommand(t, p.Commands.ContextCommand, "", "context", "--sha", task.SHA, "--before", task.ContextBefore, task.URL)

	task.Role, task.ReviewURL = "developer", task.URL+"#pullrequestreview-9"
	p = Deliver(task)
	requireText(t, p.Instructions, task.ReviewURL, "Verify the PR head", "push the new SHA")
	if p.Commands != nil {
		t.Fatal("developer delivery included reviewer commands")
	}
}

func TestWakeTask(t *testing.T) {
	route := execution.Route{Provider: "provider's", Target: "a target", Session: "session:$(printf altered)"}
	task := execution.Delivery{TaskID: "task'1", Role: "reviewer"}
	p := WakeTask(route, task)
	checkCommand(t, p.Commands.ClaimCommand, "", "task", "claim", "--task", task.TaskID, "--provider", route.Provider, "--target", route.Target, "--session", route.Session)
	checkCommand(t, p.Commands.StatusCommand, "", "task", "status", "--task", task.TaskID)
	checkCommand(t, p.Commands.SubmitCommand, "request_id=req; review_id=42; outcome=APPROVED", "task", "submit", "--task", task.TaskID, "--handoff", "--request-id", "req", "--review-id", "42", "--outcome", "APPROVED")
	checkCommand(t, p.Commands.BlockedSubmitCommand, "request_id=req; reason='missing credentials'", "task", "submit", "--task", task.TaskID, "--handoff", "--request-id", "req", "--outcome", "blocked", "--reason", "missing credentials")
	requireText(t, p.Instructions, "first=true", "first=false", "exact claimed SHA", "assigned GitHub identity", "same request ID and evidence", "After handoff, perform no more work", p.Commands.ClaimCommand)

	task.Role, task.ConflictBaseRef, task.ConflictBaseSHA = "developer", "main", "base-sha"
	p = WakeTask(route, task)
	requireText(t, p.Instructions, "Target branch: main", "conflict_base_ref", "conflict_base_sha", "both claimed SHAs", "try merging the two commits locally", "trial merge succeeds", "blocked handoff")
	checkCommand(t, p.Commands.SubmitCommand, "request_id=req; new_sha=def", "task", "submit", "--task", task.TaskID, "--handoff", "--request-id", "req", "--new-sha", "def")

	route.Session = ""
	checkCommand(t, WakeTask(route, task).Commands.ClaimCommand, "", "task", "claim", "--task", task.TaskID)
}

func TestNotify(t *testing.T) {
	n := execution.Notification{
		EventID: "event'$(printf altered)", Event: "review_approved", SHA: "exact-sha",
		Merge: &execution.MergeStatus{State: "merged", MergeSHA: "merge-sha"},
	}
	p := Notify(n, true)
	checkCommand(t, p.Commands.ACKCommand, "", "notification", "ack", "--event", n.EventID)
	checkCommand(t, p.Commands.StatusCommand, "", "notification", "status", "--event", n.EventID)
	requireText(t, p.Instructions, "formally approved", "exact-sha", "merge-sha", "first=true", "first=false",
		"receipt failure", "Query once", "merged", "waiting", "blocked", "unknown", "disabled", "closed", "superseded", "not_approved",
		"current status is unavailable", "Do not poll or infer deployment")

	n.Event = "pr_merged"
	p = Notify(n, false)
	requireText(t, p.Instructions, "confirmed the automatic merge", "merge-sha", "not a fix task")
	if p.Commands != nil || strings.Contains(p.Instructions, "ink notification") {
		t.Fatal("notification without ACK contained receipt commands")
	}
}

func TestBlockedNotice(t *testing.T) {
	task := execution.Delivery{TaskID: "task'$(printf altered)"}
	reason := strings.Repeat("阻", 650)
	p := BlockedNotice(task, " "+reason+"隐去 ")
	requireText(t, p.Instructions, "Reason: "+reason+"…", p.Commands.RetryCommand, "--claim-file")
	if strings.Contains(p.Instructions, "隐去") {
		t.Fatal("displayed reason past the Unicode limit")
	}
	checkCommand(t, p.Commands.RetryCommand, "", "task", "retry", "--task", task.TaskID)

	p = BlockedNotice(task, reason+"; use ink work assign")
	if p.Commands != nil {
		t.Fatal("a reassignment notice advertised task retry")
	}
	requireText(t, p.Instructions, "Reason: "+reason+"…", "Use ink work assign to bind an available session.")
}

func requireText(t *testing.T, text string, fragments ...string) {
	t.Helper()
	for _, fragment := range fragments {
		if !strings.Contains(text, fragment) {
			t.Errorf("missing %q in %q", fragment, text)
		}
	}
}

func checkCommand(t *testing.T, command, setup string, args ...string) {
	t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("requires a POSIX shell")
	}
	script := "ink() { printf '%s\\n' \"$@\"; }\n" + setup + "\n" + command
	got, err := exec.Command(sh, "-c", script).CombinedOutput()
	if want := strings.Join(args, "\n") + "\n"; err != nil || string(got) != want {
		t.Errorf("%s produced %q (%v), want %q", command, got, err, want)
	}
}
