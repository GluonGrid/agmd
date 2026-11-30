package integration

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The rules of `log add` (design 2.3, build step 3): one test per rule and
// per guard, each rule applied twice, the order pairs in both orders, the
// shadow mode, and agmd's own records fed back in.

type ruleTaskState struct {
	Status   string
	Workflow string
	Comments []string
}

func ruleState(t *testing.T, project, name string) ruleTaskState {
	t.Helper()
	out, err := runE(t, "task", "show", name, "--project", project, "--json")
	if err != nil {
		t.Fatalf("task show: %v", err)
	}
	var item struct {
		Status     string `json:"status"`
		Assignment *struct {
			WorkflowID string `json:"workflow_id"`
		} `json:"assignment"`
		Comments []commentItem `json:"comments"`
	}
	if err := json.Unmarshal([]byte(out), &item); err != nil {
		t.Fatalf("decode show: %v\n%s", err, out)
	}
	st := ruleTaskState{Status: item.Status}
	if item.Assignment != nil {
		st.Workflow = item.Assignment.WorkflowID
	}
	for _, c := range item.Comments {
		st.Comments = append(st.Comments, c.Body)
	}
	return st
}

func (s ruleTaskState) String() string {
	return fmt.Sprintf("%s/%q/%q", s.Status, s.Workflow, s.Comments)
}

// event reports one event on p/a; args are extra flags.
func event(t *testing.T, typ string, args ...string) (string, error) {
	t.Helper()
	return runE(t, append([]string{"log", "add", "--type", typ, "--project", "p", "--task", "a", "--actor", "agent-run"}, args...)...)
}

func mustEvent(t *testing.T, typ string, args ...string) string {
	t.Helper()
	out, err := event(t, typ, args...)
	if err != nil {
		t.Fatalf("log add %s: %v\n%s", typ, err, out)
	}
	return out
}

var (
	mrRef  = []string{"--ref", "mr:agents!84", "--data", `{"url":"https://forge/mr/84"}`}
	jobRef = []string{"--ref", "job:20261130-1"}
)

func ruleSetup(t *testing.T) (string, *journalWatch) {
	t.Helper()
	registry := logSetup(t)
	t.Setenv("AGMD_CLAIM_TTL", "")
	run(t, "task", "new", "a", "--project", "p", "--content", "x")
	w := &journalWatch{t: t, registry: registry, project: "p"}
	w.next("task.created")
	return registry, w
}

func requireState(t *testing.T, want ruleTaskState) {
	t.Helper()
	if got := ruleState(t, "p", "a"); got.String() != want.String() {
		t.Fatalf("task a = %s, want %s", got, want)
	}
}

func TestLogRules_JobQueuedClaims(t *testing.T) {
	_, w := ruleSetup(t)
	out := mustEvent(t, "job.queued", jobRef...)
	if !strings.Contains(out, `a: pending -> in_progress; claim "" -> job-20261130-1`) {
		t.Fatalf("output = %q", out)
	}
	// The change is written before its event (a crash in between leaves
	// the key free for the repeat); data.event links them.
	recs := w.next("task.claimed", "job.queued")
	requireChange(t, recs[0], "a", "workflow_id", "", "job-20261130-1")
	if recs[0].Data["event"] != recs[1].ID {
		t.Fatalf("task.claimed data.event = %v, want %s", recs[0].Data["event"], recs[1].ID)
	}
	requireState(t, ruleTaskState{Status: "in_progress", Workflow: "job-20261130-1"})

	// Twice: changes nothing the second time.
	out = mustEvent(t, "job.queued", jobRef...)
	if !strings.Contains(out, "nothing to do") {
		t.Fatalf("second output = %q", out)
	}
	w.next("job.queued")
	requireState(t, ruleTaskState{Status: "in_progress", Workflow: "job-20261130-1"})
}

func TestLogRules_JobQueuedOnAHeldTask(t *testing.T) {
	registry, w := ruleSetup(t)
	run(t, "task", "assign", "a", "--project", "p", "--workflow-id", "job-other")
	w.next("task.claimed")

	_, err := event(t, "job.queued", jobRef...)
	requireCode(t, err, "rule_refused", 5)
	recs := w.next("job.queued", "rule.refused")
	if recs[1].Data["event"] != recs[0].ID || !strings.Contains(recs[1].Why, "held by job-other") {
		t.Fatalf("rule.refused = %+v", recs[1])
	}
	requireState(t, ruleTaskState{Status: "pending", Workflow: "job-other"})

	// data.force (agent-run start --force) takes it over.
	mustEvent(t, "job.queued", "--ref", "job:20261130-1", "--data", `{"force":true}`)
	w.next("task.claimed", "job.queued")
	requireState(t, ruleTaskState{Status: "in_progress", Workflow: "job-20261130-1"})

	// A stale claim is free without force.
	ageAssignments(t, registry, "p", 3*time.Hour)
	mustEvent(t, "job.queued", "--ref", "job:20261130-2")
	w.next("task.claimed", "job.queued")
	requireState(t, ruleTaskState{Status: "in_progress", Workflow: "job-20261130-2"})
}

func ageAssignments(t *testing.T, registry, project string, d time.Duration) {
	t.Helper()
	path := filepath.Join(registry, "task", project, "assignments.json")
	assignments := map[string]map[string]string{}
	if err := json.Unmarshal([]byte(readFile(t, path)), &assignments); err != nil {
		t.Fatal(err)
	}
	for id := range assignments {
		assignments[id]["updated_at"] = time.Now().UTC().Add(-d).Format(time.RFC3339)
	}
	raw, _ := json.Marshal(assignments)
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLogRules_JobQueuedRefusesAHumanTask(t *testing.T) {
	_, w := ruleSetup(t)
	run(t, "task", "new", "h", "--project", "p", "--human", "--content", "x")
	w.next("task.created")
	_, err := runE(t, "log", "add", "--type", "job.queued", "--project", "p", "--task", "h", "--ref", "job:1")
	requireCode(t, err, "rule_refused", 5)
	w.next("job.queued", "rule.refused")
}

func TestLogRules_JobBeatRefreshesTheJobsClaims(t *testing.T) {
	registry, w := ruleSetup(t)
	mustEvent(t, "job.queued", jobRef...)
	w.next("task.claimed", "job.queued")
	ageAssignments(t, registry, "p", 3*time.Hour)
	out := mustEvent(t, "job.beat", jobRef...)
	if !strings.Contains(out, "heartbeat job-20261130-1") {
		t.Fatalf("output = %q", out)
	}
	w.next("job.beat") // a heartbeat changes no field: no task record
	got := readAssignments(t, registry, "p")
	for _, a := range got {
		at, _ := time.Parse(time.RFC3339, a["updated_at"])
		if time.Since(at) > time.Minute {
			t.Fatalf("claim not refreshed: %v", a)
		}
	}
}

func TestLogRules_JobEndedReleasesOnlyItsOwnClaim(t *testing.T) {
	_, w := ruleSetup(t)
	mustEvent(t, "job.queued", jobRef...)
	w.next("task.claimed", "job.queued")
	out := mustEvent(t, "job.ended", "--ref", "job:20261130-1", "--key", "job.ended:20261130-1:failed")
	if !strings.Contains(out, `claim job-20261130-1 -> ""`) {
		t.Fatalf("output = %q", out)
	}
	recs := w.next("task.released", "job.ended")
	requireChange(t, recs[0], "a", "status", "in_progress", "pending")
	requireState(t, ruleTaskState{Status: "pending", Comments: []string{"Released: job 20261130-1 ended failed"}})

	// Twice (another key): nothing.
	mustEvent(t, "job.ended", "--ref", "job:20261130-1", "--data", `{"status":"failed"}`)
	w.next("job.ended")
	requireState(t, ruleTaskState{Status: "pending", Comments: []string{"Released: job 20261130-1 ended failed"}})

	// Another job's end leaves a claim alone.
	mustEvent(t, "job.queued", jobRef...)
	w.next("task.claimed", "job.queued")
	mustEvent(t, "job.ended", "--ref", "job:20261130-9")
	w.next("job.ended")
	requireState(t, ruleTaskState{Status: "in_progress", Workflow: "job-20261130-1", Comments: []string{"Released: job 20261130-1 ended failed"}})
}

func TestLogRules_MROpenedHolds(t *testing.T) {
	_, w := ruleSetup(t)
	mustEvent(t, "mr.opened", mrRef...)
	w.next("task.claimed", "mr.opened")
	want := ruleTaskState{Status: "in_progress", Workflow: "in-review-agents-mr84", Comments: []string{"In review: https://forge/mr/84"}}
	requireState(t, want)
	mustEvent(t, "mr.opened", mrRef...)
	w.next("mr.opened")
	requireState(t, want)

	// No review due: merge-wait.
	run(t, "task", "new", "b", "--project", "p", "--content", "x")
	w.next("task.created")
	run(t, "log", "add", "--type", "mr.opened", "--project", "p", "--task", "b", "--ref", "mr:Agents.Repo!7", "--data", `{"review":false}`)
	w.next("task.claimed", "mr.opened")
	if st := ruleState(t, "p", "b"); st.Workflow != "merge-wait-agents-repo-mr7" || st.Comments[0] != "Waits for the merge: mr:Agents.Repo!7" {
		t.Fatalf("b = %s", st)
	}
}

func TestLogRules_MRReviewedMovesTheHold(t *testing.T) {
	_, w := ruleSetup(t)
	mustEvent(t, "mr.opened", mrRef...)
	w.next("task.claimed", "mr.opened")
	mustEvent(t, "mr.reviewed", "--ref", "mr:agents!84", "--data", `{"url":"https://forge/mr/84","verdict":"ok"}`)
	recs := w.next("task.claimed", "mr.reviewed")
	requireChange(t, recs[0], "a", "workflow_id", "in-review-agents-mr84", "merge-wait-agents-mr84")
	want := ruleTaskState{Status: "in_progress", Workflow: "merge-wait-agents-mr84",
		Comments: []string{"In review: https://forge/mr/84", "Waits for the merge: https://forge/mr/84 (review: ok)"}}
	requireState(t, want)
	mustEvent(t, "mr.reviewed", "--ref", "mr:agents!84", "--data", `{"url":"https://forge/mr/84","verdict":"ok"}`)
	w.next("mr.reviewed")
	requireState(t, want)

	// A live job holds it: left alone (the job gives it back when it ends).
	run(t, "task", "assign", "a", "--project", "p", "--workflow-id", "job-fix", "--force")
	w.next("task.claimed")
	mustEvent(t, "mr.reviewed", "--ref", "mr:agents!84")
	w.next("mr.reviewed")
}

func TestLogRules_MRMergedCompletes(t *testing.T) {
	_, w := ruleSetup(t)
	mustEvent(t, "mr.opened", mrRef...)
	w.next("task.claimed", "mr.opened")
	out := mustEvent(t, "mr.merged", append(mrRef, "--key", "mr.merged:agents!84")...)
	if !strings.Contains(out, "a: in_progress -> completed") {
		t.Fatalf("output = %q", out)
	}
	recs := w.next("task.status", "mr.merged")
	requireChange(t, recs[0], "a", "status", "in_progress", "completed")
	requireChange(t, recs[0], "a", "workflow_id", "in-review-agents-mr84", "")
	requireState(t, ruleTaskState{Status: "completed", Comments: []string{"In review: https://forge/mr/84", "Merged: https://forge/mr/84"}})

	// The same key again is a repeat: no rule runs, exit 0.
	if again := mustEvent(t, "mr.merged", append(mrRef, "--key", "mr.merged:agents!84")...); strings.TrimSpace(again) != recs[1].ID {
		t.Fatalf("repeat printed %q, want %s", again, recs[1].ID)
	}
	w.next()
	// Applied twice (no key): the completed guard refuses, nothing changes.
	_, err := event(t, "mr.merged", mrRef...)
	requireCode(t, err, "rule_refused", 5)
	w.next("mr.merged", "rule.refused")
	requireState(t, ruleTaskState{Status: "completed", Comments: []string{"In review: https://forge/mr/84", "Merged: https://forge/mr/84"}})
}

func TestLogRules_MRClosedReleasesTheHold(t *testing.T) {
	_, w := ruleSetup(t)
	mustEvent(t, "mr.opened", mrRef...)
	w.next("task.claimed", "mr.opened")
	mustEvent(t, "mr.closed", mrRef...)
	w.next("task.released", "mr.closed")
	want := ruleTaskState{Status: "pending", Comments: []string{"In review: https://forge/mr/84", "Closed, not merged: https://forge/mr/84"}}
	requireState(t, want)
	mustEvent(t, "mr.closed", mrRef...)
	w.next("mr.closed")
	requireState(t, want)

	// Opened again (a new key, as the forge's time differs): held again.
	mustEvent(t, "mr.opened", append(mrRef, "--key", "mr.opened:agents!84:t2")...)
	w.next("task.claimed", "mr.opened")
	if st := ruleState(t, "p", "a"); st.Workflow != "in-review-agents-mr84" || st.Comments[2] != "In review: https://forge/mr/84" {
		t.Fatalf("after reopening the request: %s", st)
	}
}

// A rule that fails writes no event, so the key stays free and the retry
// applies it once (without a second comment).
func TestLogRules_FailedRuleWritesNoEventAndRetries(t *testing.T) {
	registry, w := ruleSetup(t)
	comments := filepath.Join(registry, "task", "p", "comments", taskIDOf(t, "p", "a")+".json")
	breakFile(t, comments)
	args := append(mrRef, "--key", "mr.opened:agents!84:t1")
	if _, err := event(t, "mr.opened", args...); err == nil {
		t.Fatal("the rule should fail on the broken comments file")
	}
	w.next()
	if fileExists(filepath.Join(registry, "task", "p", "assignments.json")) {
		t.Fatal("the failed rule wrote a claim")
	}

	if err := os.Remove(comments); err != nil {
		t.Fatal(err)
	}
	mustEvent(t, "mr.opened", args...)
	w.next("task.claimed", "mr.opened")
	requireState(t, ruleTaskState{Status: "in_progress", Workflow: "in-review-agents-mr84", Comments: []string{"In review: https://forge/mr/84"}})
}

func TestLogRules_DecisionAnsweredSettles(t *testing.T) {
	_, w := ruleSetup(t)
	mustEvent(t, "decision.answered", "--why", "approved")
	w.next("decision.answered") // no data.settles: no rule
	mustEvent(t, "decision.answered", "--data", `{"settles":true,"answer":"Approve"}`)
	w.next("task.status", "decision.answered")
	requireState(t, ruleTaskState{Status: "completed", Comments: []string{"Decision answered: Approve"}})
	_, err := event(t, "decision.answered", "--data", `{"settles":true,"answer":"Approve"}`)
	requireCode(t, err, "rule_refused", 5)
	w.next("decision.answered", "rule.refused")
}

func TestLogRules_DeployCommentsAnOpenTaskOnly(t *testing.T) {
	_, w := ruleSetup(t)
	mustEvent(t, "deploy.ok", "--ref", "deploy:agents@abc")
	w.next("task.commented", "deploy.ok")
	mustEvent(t, "deploy.ok", "--ref", "deploy:agents@abc")
	w.next("deploy.ok") // the same comment is there: nothing
	requireState(t, ruleTaskState{Status: "pending", Comments: []string{"Deployed: deploy:agents@abc"}})

	// On a completed task: journal only, no refusal.
	run(t, "task", "status", "a", "completed", "--project", "p")
	w.next("task.status")
	out := mustEvent(t, "deploy.rolled_back", "--ref", "deploy:agents@abc")
	if !strings.Contains(out, "in the journal only") {
		t.Fatalf("output = %q", out)
	}
	w.next("deploy.rolled_back")
}

// The completed-task guard: every rule that would change or comment a
// completed task writes rule.refused and exits 5; the rules with nothing
// to do there leave it alone.
func TestLogRules_CompletedTaskGuard(t *testing.T) {
	_, w := ruleSetup(t)
	run(t, "task", "status", "a", "completed", "--project", "p")
	w.next("task.status")
	refused := map[string][]string{
		"job.queued":        jobRef,
		"mr.opened":         mrRef,
		"mr.reviewed":       mrRef,
		"mr.merged":         mrRef,
		"decision.answered": {"--data", `{"settles":true}`},
	}
	for typ, args := range refused {
		out, err := event(t, typ, args...)
		requireCode(t, err, "rule_refused", 5)
		if !strings.Contains(out, "refused: a: task is completed") {
			t.Fatalf("%s output = %q", typ, out)
		}
		recs := w.next(typ, "rule.refused")
		if recs[1].Why != "task is completed" || recs[1].Data["rule"] != typ {
			t.Fatalf("%s: rule.refused = %+v", typ, recs[1])
		}
	}
	for typ, args := range map[string][]string{"job.ended": jobRef, "mr.closed": mrRef, "job.beat": jobRef} {
		mustEvent(t, typ, args...)
		w.next(typ)
	}
	requireState(t, ruleTaskState{Status: "completed"})
}

func TestLogRules_ShadowChangesNothing(t *testing.T) {
	_, w := ruleSetup(t)
	out := mustEvent(t, "mr.opened", append(mrRef, "--shadow")...)
	if !strings.Contains(out, `would: a: pending -> in_progress; claim "" -> in-review-agents-mr84; comment "In review: https://forge/mr/84"`) {
		t.Fatalf("output = %q", out)
	}
	recs := w.next("mr.opened", "rule.would")
	d := recs[1].Data
	if d["event"] != recs[0].ID || d["rule"] != "mr.opened" || d["comment"] != "In review: https://forge/mr/84" ||
		jsonText(d["after"]) != `{"status":"in_progress","workflow_id":"in-review-agents-mr84"}` {
		t.Fatalf("rule.would data = %v", d)
	}
	requireState(t, ruleTaskState{Status: "pending"})

	// A refusal in shadow: rule.would says so, exit 0, nothing changes.
	run(t, "task", "status", "a", "completed", "--project", "p")
	w.next("task.status")
	out = mustEvent(t, "mr.merged", append(mrRef, "--shadow")...)
	if !strings.Contains(out, "would: a: refuse (task is completed)") {
		t.Fatalf("output = %q", out)
	}
	recs = w.next("mr.merged", "rule.would")
	if recs[1].Data["refused"] != "task is completed" {
		t.Fatalf("rule.would = %+v", recs[1])
	}
	// Nothing to do is said too.
	mustEvent(t, "job.ended", append(jobRef, "--shadow")...)
	if recs := w.next("job.ended", "rule.would"); recs[1].Data["nothing"] == nil {
		t.Fatalf("rule.would = %+v", recs[1])
	}
}

func TestLogRules_MissingRefIsRefusedBeforeWriting(t *testing.T) {
	_, w := ruleSetup(t)
	for _, typ := range []string{"job.queued", "mr.merged"} {
		_, err := event(t, typ)
		requireCode(t, err, "invalid_input", 2)
	}
	_, err := event(t, "mr.merged", "--ref", "mr:agents")
	requireCode(t, err, "invalid_input", 2)
	w.next()
	requireState(t, ruleTaskState{Status: "pending"})
	// Without a task there is no rule, and no ref is needed.
	run(t, "log", "add", "--type", "mr.merged", "--project", "p")
	w.next("mr.merged")
}

// A repeated key is found before the rule: a task changed by hand since
// is not changed back.
func TestLogRules_RepeatRunsNoRule(t *testing.T) {
	_, w := ruleSetup(t)
	mustEvent(t, "job.queued", append(jobRef, "--key", "job.queued:20261130-1")...)
	w.next("task.claimed", "job.queued")
	run(t, "task", "unassign", "a", "--project", "p")
	w.next("task.released")
	mustEvent(t, "job.queued", append(jobRef, "--key", "job.queued:20261130-1")...)
	w.next()
	requireState(t, ruleTaskState{Status: "pending"})
}

// The records a rule writes, fed back in, run no rule: log add refuses
// agmd's own types.
func TestLogRules_OwnRecordsTriggerNoRule(t *testing.T) {
	registry, w := ruleSetup(t)
	mustEvent(t, "mr.opened", append(mrRef, "--shadow")...)
	mustEvent(t, "mr.opened", mrRef...)
	mustEvent(t, "mr.merged", mrRef...)
	_, err := event(t, "mr.merged", mrRef...)
	requireCode(t, err, "rule_refused", 5)
	all := journal(t, registry, "p")
	w.seen = len(all)
	before := ruleState(t, "p", "a")
	for _, rec := range all {
		if !strings.HasPrefix(rec.Type, "task.") && !strings.HasPrefix(rec.Type, "rule.") {
			continue
		}
		raw, _ := json.Marshal(rec.Data)
		_, err := event(t, rec.Type, "--ref", rec.Ref, "--data", string(raw))
		requireCode(t, err, "invalid_input", 2)
	}
	w.next()
	if after := ruleState(t, "p", "a"); after.String() != before.String() {
		t.Fatalf("state changed: %s -> %s", before, after)
	}
}

// Design 2.3, "Order": each pair ends in the same task state in both
// orders.
func TestLogRules_OrderPairsEndInTheSameState(t *testing.T) {
	type ev struct {
		typ  string
		args []string
	}
	jobEnded := ev{"job.ended", []string{"--ref", "job:20261130-1", "--data", `{"status":"done"}`}}
	opened := ev{"mr.opened", mrRef}
	reviewed := ev{"mr.reviewed", []string{"--ref", "mr:agents!84", "--data", `{"url":"https://forge/mr/84"}`}}
	merged := ev{"mr.merged", mrRef}
	closed := ev{"mr.closed", mrRef}
	pairs := []struct {
		name  string
		start []ev
		a, b  ev
	}{
		{"job.ended and mr.opened", []ev{{"job.queued", jobRef}}, jobEnded, opened},
		{"mr.reviewed and mr.opened", nil, reviewed, opened},
		{"mr.merged and mr.opened", nil, merged, opened},
		{"mr.merged and mr.reviewed", []ev{opened}, merged, reviewed},
		{"mr.merged and job.ended", []ev{{"job.queued", jobRef}}, merged, jobEnded},
		{"mr.closed and job.ended", []ev{{"job.queued", jobRef}, opened}, closed, jobEnded},
	}
	for _, p := range pairs {
		var ends []ruleTaskState
		for _, order := range [][]ev{{p.a, p.b}, {p.b, p.a}} {
			ruleSetup(t)
			for _, e := range append(append([]ev{}, p.start...), order...) {
				event(t, e.typ, e.args...) //nolint:errcheck // a refusal is part of the order
			}
			st := ruleState(t, "p", "a")
			st.Comments = nil // the comments tell the order; the state must not
			ends = append(ends, st)
		}
		if ends[0].String() != ends[1].String() {
			t.Errorf("%s: %s in one order, %s in the other", p.name, ends[0], ends[1])
		}
	}
}
