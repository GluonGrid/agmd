package integration

import (
	"strings"
	"testing"
	"time"
)

// mr.opened takes back a task its own job completed: in the usual flow the
// worker completes its task, then opens its request, and the change is live
// only after the merge.

const takeBackJob = "20261130-1"

var takenBack = ruleTaskState{Status: "in_progress", Workflow: "in-review-agents-mr84",
	Comments: []string{"In review: https://forge/mr/84 (taken back from completed: job 20261130-1 completed it before its request)"}}

// openedBy is mr.opened of !84 reported for job jid; extra: more data fields.
func openedBy(jid, extra string) []string {
	return []string{"--ref", "mr:agents!84", "--data", `{"url":"https://forge/mr/84","job":"` + jid + `"` + extra + `}`}
}

// completedByJob: job.queued claims a, the worker completes it.
func completedByJob(t *testing.T, w *journalWatch) {
	t.Helper()
	mustEvent(t, "job.queued", "--ref", "job:"+takeBackJob)
	w.next("task.claimed", "job.queued")
	run(t, "task", "status", "a", "completed", "--project", "p")
	w.next("task.status")
}

func TestLogRules_MROpenedTakesBackItsJobsTask(t *testing.T) {
	_, w := ruleSetup(t)
	completedByJob(t, w)

	out := mustEvent(t, "mr.opened", openedBy(takeBackJob, "")...)
	if !strings.Contains(out, `a: completed -> in_progress; claim "" -> in-review-agents-mr84`) {
		t.Fatalf("output = %q", out)
	}
	recs := w.next("task.reopened", "mr.opened")
	requireChange(t, recs[0], "a", "status", "completed", "in_progress")
	if recs[0].Data["event"] != recs[1].ID {
		t.Fatalf("task.reopened data.event = %v, want %s", recs[0].Data["event"], recs[1].ID)
	}
	requireState(t, takenBack)
	if show := run(t, "task", "show", "a", "--project", "p", "--json"); strings.Contains(show, "completed_at") {
		t.Fatalf("completed_at kept after the take-back:\n%s", show)
	}

	// Twice (another key): nothing more.
	mustEvent(t, "mr.opened", append(openedBy(takeBackJob, ""), "--key", "mr.opened:agents!84:again")...)
	w.next("mr.opened")
	requireState(t, takenBack)

	// The job's end comes after: the request holds the task, not the job.
	mustEvent(t, "job.ended", "--ref", "job:"+takeBackJob, "--data", `{"status":"done"}`)
	w.next("job.ended")
	requireState(t, takenBack)

	// The merge completes it.
	mustEvent(t, "mr.merged", mrRef...)
	w.next("task.status", "mr.merged")
	if st := ruleState(t, "p", "a"); st.Status != "completed" || st.Workflow != "" {
		t.Fatalf("after the merge a = %s", st)
	}
}

// No review due: merge-wait; the job's end before the open changes nothing.
func TestLogRules_MROpenedTakesBackAfterTheJobsEnd(t *testing.T) {
	_, w := ruleSetup(t)
	completedByJob(t, w)
	mustEvent(t, "job.ended", "--ref", "job:"+takeBackJob, "--data", `{"status":"done"}`)
	w.next("job.ended")
	mustEvent(t, "mr.opened", openedBy(takeBackJob, `,"review":false`)...)
	w.next("task.reopened", "mr.opened")
	requireState(t, ruleTaskState{Status: "in_progress", Workflow: "merge-wait-agents-mr84",
		Comments: []string{"Waits for the merge: https://forge/mr/84 (taken back from completed: job 20261130-1 completed it before its request)"}})
}

func TestLogRules_MROpenedRefusesAnotherCompletion(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, w *journalWatch)
		args  []string
		why   string
	}{
		{"no job in the event", completedByJob, mrRef, "names no job"},
		{"another job", completedByJob, openedBy("20261130-9", ""), "not completed by job 20261130-9 (job-20261130-1)"},
		{"completed without a claim", func(t *testing.T, w *journalWatch) {
			run(t, "task", "status", "a", "completed", "--project", "p")
			w.next("task.status")
		}, openedBy(takeBackJob, ""), "(no claim)"},
		{"long ago", completedByJob,
			openedBy(takeBackJob, `,"at":"`+time.Now().UTC().Add(25*time.Hour).Format(time.RFC3339)+`"`), "more than 24h0m0s"},
		{"a dependent built on it", func(t *testing.T, w *journalWatch) {
			completedByJob(t, w)
			run(t, "task", "new", "d", "--project", "p", "--content", "x", "--depends-on", "a")
			w.next("task.created")
			run(t, "task", "status", "d", "in_progress", "--project", "p")
			w.next("task.status")
		}, openedBy(takeBackJob, ""), "dependent task 'd' is in progress"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, w := ruleSetup(t)
			c.setup(t, w)
			out, err := event(t, "mr.opened", c.args...)
			requireCode(t, err, "rule_refused", 5)
			if !strings.Contains(out, "refused: a: task is completed: ") || !strings.Contains(out, c.why) {
				t.Fatalf("output = %q, want %q", out, c.why)
			}
			w.next("mr.opened", "rule.refused")
			if st := ruleState(t, "p", "a"); st.Status != "completed" || len(st.Comments) != 0 {
				t.Fatalf("a = %s", st)
			}
		})
	}
}

func TestLogRules_MROpenedTakeBackInShadow(t *testing.T) {
	_, w := ruleSetup(t)
	completedByJob(t, w)
	out := mustEvent(t, "mr.opened", append(openedBy(takeBackJob, ""), "--shadow")...)
	if !strings.Contains(out, "would: a: completed -> in_progress") {
		t.Fatalf("output = %q", out)
	}
	w.next("mr.opened", "rule.would")
	if st := ruleState(t, "p", "a"); st.Status != "completed" || len(st.Comments) != 0 {
		t.Fatalf("a = %s", st)
	}
}

// mr.merged and a live job agree: the merged change is live, so the rule
// completes the task even under a live job's claim and drops the claim; the
// job's end then has nothing to give back.
func TestLogRules_MRMergedUnderALiveJob(t *testing.T) {
	_, w := ruleSetup(t)
	mustEvent(t, "mr.opened", mrRef...)
	w.next("task.claimed", "mr.opened")
	run(t, "task", "assign", "a", "--project", "p", "--workflow-id", "job-fix", "--force")
	w.next("task.claimed")
	mustEvent(t, "mr.merged", mrRef...)
	recs := w.next("task.status", "mr.merged")
	requireChange(t, recs[0], "a", "workflow_id", "job-fix", "")
	mustEvent(t, "job.ended", "--ref", "job:fix", "--data", `{"status":"done"}`)
	w.next("job.ended")
	requireState(t, ruleTaskState{Status: "completed", Comments: []string{"In review: https://forge/mr/84", "Merged: https://forge/mr/84"}})
}

// A take-back that failed after the claim was saved (the task file still
// says completed): the retry finishes it, with no second comment.
func TestLogRules_MROpenedTakeBackRetry(t *testing.T) {
	_, w := ruleSetup(t)
	completedByJob(t, w)
	run(t, "task", "assign", "a", "--project", "p", "--workflow-id", "in-review-agents-mr84", "--force")
	w.next("task.claimed")
	mustEvent(t, "mr.opened", openedBy(takeBackJob, "")...)
	w.next("task.reopened", "mr.opened")
	requireState(t, takenBack)
}
