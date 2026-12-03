package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// agmd intent and agmd track (design 2.5, 4 and 5.2; build step 4): every
// trigger form parsed and free text refused, a matching event fires once,
// the lookback at add, due, run once, and the declaration of a turn.

type intentItem struct {
	ID         string  `json:"id"`
	Status     string  `json:"status"`
	When       string  `json:"when"`
	OnNegative string  `json:"on_negative"`
	Owner      string  `json:"owner"`
	Project    string  `json:"project"`
	Task       string  `json:"task"`
	Auto       string  `json:"auto"`
	TriggerBy  string  `json:"trigger_by"`
	TriggerAt  string  `json:"trigger_at"`
	CreatedBy  string  `json:"created_by"`
	Checked    *string `json:"checked"`
	ExpiresAt  string  `json:"expires_at"`
	Delivered  *string `json:"delivered"`
	Reason     string  `json:"reason"`
	Do         string  `json:"do"`
	Fired      *struct {
		Event   string `json:"event"`
		Outcome string `json:"outcome"`
		Detail  string `json:"detail"`
	} `json:"fired"`
}

func intentSetup(t *testing.T) string {
	t.Helper()
	registry := logSetup(t)
	t.Setenv("AGMD_ACTOR", "orchestrator")
	run(t, "task", "new", "a", "--project", "p", "--content", "x")
	run(t, "task", "new", "b", "--project", "p", "--content", "y")
	run(t, "task", "new", "h", "--project", "p", "--content", "z", "--human")
	return registry
}

// addIntent files an intent and returns it.
func addIntent(t *testing.T, args ...string) intentItem {
	t.Helper()
	out, err := runE(t, append([]string{"intent", "add", "--json"}, args...)...)
	if err != nil {
		t.Fatalf("intent add %v: %v\n%s", args, err, out)
	}
	var in intentItem
	if err := json.Unmarshal([]byte(out), &in); err != nil {
		t.Fatalf("decode: %v\n%s", err, out)
	}
	return in
}

func getIntent(t *testing.T, id string) intentItem {
	t.Helper()
	out, err := runE(t, "intent", "show", id, "--json")
	if err != nil {
		t.Fatalf("intent show: %v\n%s", err, out)
	}
	var in intentItem
	if err := json.Unmarshal([]byte(out), &in); err != nil {
		t.Fatalf("decode: %v\n%s", err, out)
	}
	return in
}

// intentRecords: the intent.* records of one intent, in every journal.
func intentRecords(t *testing.T, registry, id string) []journalRec {
	t.Helper()
	var out []journalRec
	dirs, _ := os.ReadDir(filepath.Join(registry, "log"))
	for _, d := range dirs {
		for _, rec := range journal(t, registry, d.Name()) {
			if rec.Ref == "intent:"+id {
				out = append(out, rec)
			}
		}
	}
	return out
}

func countType(recs []journalRec, typ string) int {
	n := 0
	for _, r := range recs {
		if r.Type == typ {
			n++
		}
	}
	return n
}

func TestIntent_EveryTriggerFormParsed(t *testing.T) {
	intentSetup(t)
	run(t, "task", "new", "q1", "--project", "q", "--content", "x")
	soon := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	for _, when := range []string{
		"mr:agents!84:merged",
		"mr:group/sub-repo!7:merged",
		"job:20261203-144649-423-agmd-intents:done",
		"task:p/a:completed",
		"human:p/h:done",
		"decision:tok-1:answered",
		"deploy:agents:ok",
		"at:" + soon,
		"at:" + time.Now().Add(3*time.Hour).In(time.FixedZone("x", 3600)).Format(time.RFC3339),
		"check:test -f /nonexistent",
	} {
		in := addIntent(t, "--when", when, "--do", "do it")
		if in.Status != "waiting" || in.When != when {
			t.Errorf("%s: status %s, when %s", when, in.Status, in.When)
		}
	}
	if in := addIntent(t, "--for", "24h", "--do", "do it"); !strings.HasPrefix(in.When, "at:") {
		t.Errorf("--for: when = %s", in.When)
	}

	// Free text and broken forms: exit 2, with the list of forms.
	for _, when := range []string{
		"after the merge", "when !84 is merged", "mr:agents:merged", "mr:agents!84:closed",
		"mr:agents!x:merged", "job::done", "job:1:failed", "task:p/a:done", "task:a:completed",
		"human:p/h:completed", "decision:t:closed", "deploy:agents@abc:ok", "deploy:agents",
		"at:2026-12-04T09:00", "at:tomorrow", "at:2020-01-01T00:00:00Z",
		"at:" + time.Now().Add(100*24*time.Hour).UTC().Format(time.RFC3339), "check:", "check:   ",
		"task:_/a:completed", "MR:agents!84:merged", " ",
	} {
		_, err := runE(t, "intent", "add", "--when", when, "--do", "x")
		requireCode(t, err, "invalid_input", 2)
		if !strings.Contains(err.Error(), "mr:<repo>!<n>:merged") && !strings.Contains(err.Error(), "future") &&
			!strings.Contains(err.Error(), "90 days") {
			t.Errorf("%q: the forms are not listed:\n%v", when, err)
		}
	}
	// What agmd checks itself: the task exists, human: is a human task.
	_, err := runE(t, "intent", "add", "--when", "task:p/typo:completed", "--do", "x")
	requireCode(t, err, "not_found", 3)
	_, err = runE(t, "intent", "add", "--when", "human:p/a:done", "--do", "x")
	requireCode(t, err, "invalid_input", 2)
	// The other flags.
	for _, args := range [][]string{
		{"--when", "mr:r!1:merged"}, // no --do
		{"--do", "x"},               // no --when
		{"--when", "mr:r!1:merged", "--for", "1h", "--do", "x"},         // both
		{"--when", "mr:r!1:merged", "--do", "x", "--owner", "bob"},      // owner
		{"--when", "mr:r!1:merged", "--do", "x", "--on-negative", "x"},  // on-negative
		{"--when", "mr:r!1:merged", "--do", "x", "--expires", "91d"},    // > 90 days
		{"--when", "mr:r!1:merged", "--do", "x", "--expires", "soon"},   // not a duration
		{"--when", "task:p/a:completed", "--do", "x", "--project", "q"}, // other project
		{"--suspected", "--when", "mr:r!1:merged", "--do", "x"},         // suspected with a trigger
		{"--when", "at:" + soon, "--do", "x", "--expires", "1h"},        // expires before the time
		{"--when", "mr:r!1:merged", "--do", "x", "--task", "a"},         // task without project
	} {
		_, err := runE(t, append([]string{"intent", "add"}, args...)...)
		requireCode(t, err, "invalid_input", 2)
	}
	_, err = runE(t, "intent", "add", "--when", "mr:r!1:merged", "--do", "x", "--project", "nowhere")
	requireCode(t, err, "not_found", 3)
	_, err = runE(t, "intent", "add", "--when", "mr:r!1:merged", "--do", "x", "--task", "p/typo")
	requireCode(t, err, "not_found", 3)
}

func TestIntent_AddDefaultsAndFile(t *testing.T) {
	registry := intentSetup(t)
	in := addIntent(t, "--when", "mr:agents!84:merged", "--do", "Push the\napp-52 tag", "--why", "CI",
		"--project", "p", "--task", "a", "--link", "https://x/84")
	if in.Owner != "orchestrator" || in.CreatedBy != "orchestrator" || in.OnNegative != "tell" ||
		in.Project != "p" || in.Task != "a" || in.Do != "Push the app-52 tag" || in.Checked != nil {
		t.Fatalf("intent = %+v", in)
	}
	exp, _ := time.Parse(time.RFC3339, in.ExpiresAt)
	if d := time.Until(exp); d < 13*24*time.Hour || d > 15*24*time.Hour {
		t.Errorf("expires in %v, want 14 days", d)
	}
	raw := readFile(t, filepath.Join(registry, "intent", "p", in.ID+".md"))
	for _, want := range []string{"status: waiting\n", "when: mr:agents!84:merged\n", "checked: null\n",
		"fired: null\n", "delivered: null\n", "---\nDo: Push the app-52 tag\nWhy: CI\nLinks: https://x/84\n"} {
		if !strings.Contains(raw, want) {
			t.Errorf("file lacks %q:\n%s", want, raw)
		}
	}
	// A task: trigger belongs to its task's project; a job files for itself.
	if in := addIntent(t, "--when", "task:p/b:completed", "--do", "x"); in.Project != "p" || in.Checked == nil {
		t.Errorf("task: intent = %+v", in)
	}
	t.Setenv("AGMD_ACTOR", "job-42")
	if in := addIntent(t, "--when", "mr:r!1:merged", "--do", "x"); in.Owner != "job-42" || in.Project != "" {
		t.Errorf("job intent = %+v", in)
	}
	if !fileExists(filepath.Join(registry, "intent", "_")) {
		t.Error("an intent without a project is not in intent/_/")
	}
	recs := intentRecords(t, registry, in.ID)
	if len(recs) != 1 || recs[0].Type != "intent.created" || recs[0].Project != "p" || recs[0].Task != "a" {
		t.Fatalf("records = %+v", recs)
	}
}

func TestIntent_MatchingEventFiresOnce(t *testing.T) {
	registry := intentSetup(t)
	in := addIntent(t, "--when", "mr:agents!84:merged", "--do", "tag it", "--project", "p")
	other := addIntent(t, "--when", "mr:agents!85:merged", "--do", "not this one")
	// A shadow report fires nothing.
	mustRun(t, "log", "add", "--type", "mr.merged", "--ref", "mr:agents!84", "--key", "mr.merged:agents!84", "--shadow")
	if got := getIntent(t, in.ID); got.Status != "waiting" {
		t.Fatalf("shadow fired it: %+v", got)
	}
	// Reported without a project: an event of a merge request fires the
	// intents of every project.
	out := mustRun(t, "log", "add", "--type", "mr.merged", "--ref", "mr:agents!84", "--key", "mr.merged:agents!84")
	evID := strings.Fields(out)[0]
	got := getIntent(t, in.ID)
	if got.Status != "fired" || got.Fired == nil || got.Fired.Event != evID || got.Fired.Outcome != "positive" {
		t.Fatalf("after the merge: %+v", got)
	}
	// The same key again, another key, and a later close: nothing more.
	mustRun(t, "log", "add", "--type", "mr.merged", "--ref", "mr:agents!84", "--key", "mr.merged:agents!84")
	mustRun(t, "log", "add", "--type", "mr.merged", "--project", "p", "--ref", "mr:agents!84", "--key", "again")
	mustRun(t, "log", "add", "--type", "mr.closed", "--ref", "mr:agents!84", "--key", "mr.closed:agents!84:x")
	if n := countType(intentRecords(t, registry, in.ID), "intent.fired"); n != 1 {
		t.Fatalf("intent.fired %d times", n)
	}
	recs := intentRecords(t, registry, in.ID)
	if last := recs[len(recs)-1]; last.Actor != "orchestrator" || last.Data["event"] != evID {
		t.Errorf("fired record = %+v", last)
	}
	if got := getIntent(t, other.ID); got.Status != "waiting" {
		t.Errorf("another MR's intent: %+v", got)
	}
}

func TestIntent_EventTriggersAndNegativeOutcomes(t *testing.T) {
	intentSetup(t)
	cases := []struct {
		when, negative string
		event          []string
		status         string
		outcome        string
	}{
		{"job:j1:done", "tell", []string{"--type", "job.ended", "--ref", "job:j1", "--data", `{"status":"done"}`}, "fired", "positive"},
		{"job:j2:done", "tell", []string{"--type", "job.ended", "--ref", "job:j2", "--key", "job.ended:j2:failed"}, "fired", "negative"},
		{"job:j3:done", "cancel", []string{"--type", "job.ended", "--ref", "job:j3", "--key", "job.ended:j3:stopped"}, "cancelled", "negative"},
		{"mr:r!2:merged", "tell", []string{"--type", "mr.closed", "--ref", "mr:r!2"}, "fired", "negative"},
		{"decision:t1:answered", "tell", []string{"--type", "decision.answered", "--ref", "decision:t1"}, "fired", "positive"},
		{"decision:t2:answered", "tell", []string{"--type", "decision.continued", "--ref", "decision:t2"}, "fired", "positive"},
		{"decision:t3:answered", "tell", []string{"--type", "decision.closed", "--ref", "decision:t3"}, "fired", "negative"},
		{"deploy:agents:ok", "tell", []string{"--type", "deploy.ok", "--ref", "deploy:agents@abc123"}, "fired", "positive"},
		{"deploy:web:ok", "tell", []string{"--type", "deploy.rolled_back", "--ref", "deploy:web@abc"}, "fired", "negative"},
	}
	for _, c := range cases {
		in := addIntent(t, "--when", c.when, "--do", "x", "--on-negative", c.negative)
		// An event of another thing first: nothing.
		mustRun(t, "log", "add", "--type", "job.ended", "--ref", "job:other", "--data", `{"status":"done"}`)
		mustRun(t, append([]string{"log", "add"}, c.event...)...)
		got := getIntent(t, in.ID)
		if got.Status != c.status || got.Fired == nil || got.Fired.Outcome != c.outcome {
			t.Errorf("%s after %v: %+v", c.when, c.event, got)
		}
	}
	// deploy: waits for the next deploy: an old one in the journal does not
	// fire it, and it stays unchecked for agent-run.
	in := addIntent(t, "--when", "deploy:agents:ok", "--do", "x")
	if in.Status != "waiting" || in.Checked != nil {
		t.Errorf("deploy lookback: %+v", in)
	}
}

func TestIntent_LookbackAtAdd(t *testing.T) {
	registry := intentSetup(t)
	// task: whose task is already completed fires at once.
	mustRun(t, "task", "status", "a", "completed", "--project", "p")
	in := addIntent(t, "--when", "task:p/a:completed", "--do", "x")
	if in.Status != "fired" || in.Fired.Outcome != "positive" || in.Checked == nil {
		t.Fatalf("task lookback: %+v", in)
	}
	recs := intentRecords(t, registry, in.ID)
	if len(recs) != 2 || recs[0].Type != "intent.created" || recs[1].Type != "intent.fired" {
		t.Fatalf("records = %+v", recs)
	}
	// human: the same.
	mustRun(t, "task", "status", "h", "completed", "--project", "p")
	if in := addIntent(t, "--when", "human:p/h:done", "--do", "x"); in.Status != "fired" {
		t.Errorf("human lookback: %+v", in)
	}
	// An event already in the journal (another project's journal too).
	mustRun(t, "task", "new", "q1", "--project", "q", "--content", "x")
	ev := strings.Fields(mustRun(t, "log", "add", "--type", "mr.merged", "--project", "q", "--ref", "mr:r!9", "--key", "k9"))[0]
	in = addIntent(t, "--when", "mr:r!9:merged", "--do", "x", "--project", "p")
	if in.Status != "fired" || in.Fired.Event != ev || in.Checked == nil {
		t.Errorf("journal lookback: %+v", in)
	}
	// Not in the journal: waits unchecked, for agent-run.
	if in := addIntent(t, "--when", "mr:r!10:merged", "--do", "x"); in.Status != "waiting" || in.Checked != nil {
		t.Errorf("no event yet: %+v", in)
	}
	// Merged wins over a later close in the lookback.
	mustRun(t, "log", "add", "--type", "mr.merged", "--ref", "mr:r!11")
	mustRun(t, "log", "add", "--type", "mr.closed", "--ref", "mr:r!11")
	if in := addIntent(t, "--when", "mr:r!11:merged", "--do", "x"); in.Status != "fired" || in.Fired.Outcome != "positive" {
		t.Errorf("merged then closed: %+v", in)
	}
}

func TestIntent_TaskTriggerFollowsTheTask(t *testing.T) {
	registry := intentSetup(t)
	in := addIntent(t, "--when", "task:p/a:completed", "--do", "x")
	mustRun(t, "task", "status", "a", "in_progress", "--project", "p")
	if got := getIntent(t, in.ID); got.Status != "waiting" {
		t.Fatalf("in_progress fired it: %+v", got)
	}
	mustRun(t, "task", "status", "a", "completed", "--project", "p")
	got := getIntent(t, in.ID)
	if got.Status != "fired" || got.Fired.Outcome != "positive" || !strings.HasPrefix(got.Fired.Event, "ev-") {
		t.Fatalf("completed: %+v", got)
	}
	// A completion held by --hold does not count yet.
	held := addIntent(t, "--when", "task:p/b:completed", "--do", "x")
	mustRun(t, "task", "status", "b", "completed", "--project", "p", "--hold", "10m")
	if got := getIntent(t, held.ID); got.Status != "waiting" {
		t.Fatalf("held completion fired it: %+v", got)
	}
	// Deleted: did not happen.
	mustRun(t, "task", "new", "c", "--project", "p", "--content", "x")
	gone := addIntent(t, "--when", "task:p/c:completed", "--do", "x")
	mustRun(t, "task", "delete", "c", "--project", "p", "--force")
	if got := getIntent(t, gone.ID); got.Status != "fired" || got.Fired.Outcome != "negative" {
		t.Fatalf("deleted: %+v", got)
	}
	// Replaced: the promise moves to the new task, as its dependents do.
	mustRun(t, "task", "new", "d", "--project", "p", "--content", "x")
	moved := addIntent(t, "--when", "task:p/d:completed", "--do", "x")
	mustRun(t, "task", "new", "e", "--project", "p", "--content", "the new one")
	mustRun(t, "task", "replace", "d", "--project", "p", "--by", "e")
	got = getIntent(t, moved.ID)
	if got.Status != "waiting" || got.When != "task:p/e:completed" {
		t.Fatalf("replaced: %+v", got)
	}
	if n := countType(intentRecords(t, registry, moved.ID), "intent.rescheduled"); n != 1 {
		t.Errorf("intent.rescheduled %d times", n)
	}
	mustRun(t, "task", "status", "e", "completed", "--project", "p")
	if got := getIntent(t, moved.ID); got.Status != "fired" {
		t.Fatalf("replacement completed: %+v", got)
	}
	// human: reopened within the hold: did not happen.
	hu := addIntent(t, "--when", "human:p/h:done", "--do", "x")
	mustRun(t, "task", "status", "h", "completed", "--project", "p", "--hold", "10m")
	mustRun(t, "task", "reopen", "h", "--project", "p")
	if got := getIntent(t, hu.ID); got.Status != "fired" || got.Fired.Outcome != "negative" {
		t.Fatalf("human reopened: %+v", got)
	}
}

func TestIntent_DueListsUndeliveredAndUnchecked(t *testing.T) {
	intentSetup(t)
	fired := addIntent(t, "--when", "mr:r!1:merged", "--do", "x")
	waiting := addIntent(t, "--when", "mr:r!2:merged", "--do", "x")
	clock := addIntent(t, "--for", "1h", "--do", "x")
	mustRun(t, "log", "add", "--type", "mr.merged", "--ref", "mr:r!1")

	due := intentDueJSON(t)
	if ids(due.Due) != fired.ID || ids(due.Unchecked) != waiting.ID {
		t.Fatalf("due = %s, unchecked = %s", ids(due.Due), ids(due.Unchecked))
	}
	_ = clock
	// Delivered: no longer due; again: a no-op.
	mustRun(t, "intent", "delivered", fired.ID)
	mustRun(t, "intent", "delivered", fired.ID)
	_, err := runE(t, "intent", "delivered", waiting.ID)
	requireCode(t, err, "invalid_transition", 5)
	// Checked: no longer unchecked.
	mustRun(t, "intent", "checked", waiting.ID)
	if due := intentDueJSON(t); len(due.Due) != 0 || len(due.Unchecked) != 0 {
		t.Fatalf("after delivered and checked: %+v", due)
	}
	// A typing mistake: invalid, and due to be told.
	typo := addIntent(t, "--when", "mr:r!3:merged", "--do", "x")
	mustRun(t, "intent", "checked", typo.ID, "--invalid", "no merge request r!3")
	if got := getIntent(t, typo.ID); got.Status != "invalid" || got.Reason != "no merge request r!3" {
		t.Fatalf("invalid: %+v", got)
	}
	if due := intentDueJSON(t); ids(due.Due) != typo.ID {
		t.Fatalf("invalid not due: %s", ids(due.Due))
	}
	_, err = runE(t, "intent", "checked", fired.ID, "--invalid", "x")
	requireCode(t, err, "invalid_transition", 5)

	// A check: fires at --run-checks only, and an --auto or check: filed
	// by a job is made invalid.
	pass := addIntent(t, "--when", "check:echo ready", "--do", "x")
	fail := addIntent(t, "--when", "check:exit 1", "--do", "x")
	intentDueJSON(t)
	if got := getIntent(t, pass.ID); got.Status != "waiting" {
		t.Fatalf("check ran without --run-checks: %+v", got)
	}
	t.Setenv("AGMD_ACTOR", "job-7")
	byJob := addIntent(t, "--when", "check:true", "--do", "x")
	autoByJob := addIntent(t, "--when", "mr:r!1:merged", "--do", "x", "--auto", "agmd task comment a hi")
	t.Setenv("AGMD_ACTOR", "orchestrator")
	out, err := runE(t, "intent", "due", "--run-checks", "--json")
	if err != nil {
		t.Fatalf("due: %v\n%s", err, out)
	}
	if got := getIntent(t, pass.ID); got.Status != "fired" || got.Fired.Detail != "check passed: ready" {
		t.Errorf("passing check: %+v", got)
	}
	if got := getIntent(t, fail.ID); got.Status != "waiting" {
		t.Errorf("failing check: %+v", got)
	}
	for _, id := range []string{byJob.ID, autoByJob.ID} {
		if got := getIntent(t, id); got.Status != "invalid" {
			t.Errorf("filed by a job: %+v", got)
		}
	}
}

type dueJSON struct {
	Due       []intentItem `json:"due"`
	Unchecked []intentItem `json:"unchecked"`
}

func intentDueJSON(t *testing.T) dueJSON {
	t.Helper()
	out, err := runE(t, "intent", "due", "--json")
	if err != nil {
		t.Fatalf("due: %v\n%s", err, out)
	}
	var d dueJSON
	if err := json.Unmarshal([]byte(out), &d); err != nil {
		t.Fatalf("decode: %v\n%s", err, out)
	}
	return d
}

func ids(list []intentItem) string {
	var out []string
	for _, in := range list {
		out = append(out, in.ID)
	}
	return strings.Join(out, ",")
}

func TestIntent_RunSucceedsOnceThenExits5(t *testing.T) {
	registry := intentSetup(t)
	in := addIntent(t, "--when", "mr:r!1:merged", "--do", "x", "--auto", "agmd task comment a merged")
	_, err := runE(t, "intent", "run", in.ID)
	requireCode(t, err, "invalid_transition", 5) // not fired yet
	mustRun(t, "log", "add", "--type", "mr.merged", "--ref", "mr:r!1")
	if out := mustRun(t, "intent", "run", in.ID); !strings.HasPrefix(out, in.ID+" running") {
		t.Fatalf("run: %q", out)
	}
	_, err = runE(t, "intent", "run", in.ID)
	requireCode(t, err, "invalid_transition", 5)
	if n := countType(intentRecords(t, registry, in.ID), "intent.running"); n != 1 {
		t.Fatalf("intent.running %d times", n)
	}
	// running is due until delivered (a crash during the command).
	if due := intentDueJSON(t); ids(due.Due) != in.ID {
		t.Fatalf("running not due: %+v", due)
	}
	mustRun(t, "intent", "done", in.ID, "--note", "ran")
	if out := mustRun(t, "intent", "done", in.ID); !strings.Contains(out, "already done") {
		t.Errorf("done twice: %q", out)
	}

	// No --auto, a negative outcome: refused.
	plain := addIntent(t, "--when", "mr:r!2:merged", "--do", "x")
	mustRun(t, "log", "add", "--type", "mr.merged", "--ref", "mr:r!2")
	_, err = runE(t, "intent", "run", plain.ID)
	requireCode(t, err, "invalid_transition", 5)
	neg := addIntent(t, "--when", "mr:r!3:merged", "--do", "x", "--auto", "mr-status x")
	mustRun(t, "log", "add", "--type", "mr.closed", "--ref", "mr:r!3")
	_, err = runE(t, "intent", "run", neg.ID)
	requireCode(t, err, "invalid_transition", 5)
}

func TestIntent_SuspectedConfirmDismissRescheduleCancel(t *testing.T) {
	registry := intentSetup(t)
	s := addIntent(t, "--suspected", "--do", "I'll check the logs tomorrow")
	if s.Status != "suspected" || s.When != "" {
		t.Fatalf("suspected: %+v", s)
	}
	_, err := runE(t, "intent", "done", s.ID)
	requireCode(t, err, "invalid_transition", 5)
	_, err = runE(t, "intent", "confirm", s.ID)
	requireCode(t, err, "invalid_input", 2)
	mustRun(t, "intent", "confirm", s.ID, "--for", "20h", "--do", "Check the logs")
	got := getIntent(t, s.ID)
	if got.Status != "waiting" || !strings.HasPrefix(got.When, "at:") || got.Do != "Check the logs" {
		t.Fatalf("confirmed: %+v", got)
	}
	_, err = runE(t, "intent", "dismiss", s.ID)
	requireCode(t, err, "invalid_transition", 5)

	d := addIntent(t, "--suspected", "--do", "a figure of speech")
	mustRun(t, "intent", "dismiss", d.ID)
	if got := getIntent(t, d.ID); got.Status != "cancelled" {
		t.Fatalf("dismissed: %+v", got)
	}
	if n := countType(intentRecords(t, registry, d.ID), "intent.dismissed"); n != 1 {
		t.Errorf("intent.dismissed %d", n)
	}

	// Reschedule to a trigger that already happened fires at once.
	mustRun(t, "task", "status", "a", "completed", "--project", "p")
	r := addIntent(t, "--when", "mr:r!5:merged", "--do", "x")
	out := mustRun(t, "intent", "reschedule", r.ID, "--when", "task:p/a:completed")
	if !strings.Contains(out, "fired") {
		t.Fatalf("reschedule: %q", out)
	}
	if got := getIntent(t, r.ID); got.Project != "p" || got.When != "task:p/a:completed" {
		t.Errorf("rescheduled: %+v", got)
	}

	c := addIntent(t, "--when", "mr:r!6:merged", "--do", "x")
	mustRun(t, "intent", "cancel", c.ID, "--why", "not needed")
	mustRun(t, "log", "add", "--type", "mr.merged", "--ref", "mr:r!6")
	if got := getIntent(t, c.ID); got.Status != "cancelled" || got.Reason != "not needed" {
		t.Fatalf("cancelled then merged: %+v", got)
	}
	_, err = runE(t, "intent", "reschedule", c.ID, "--when", "mr:r!7:merged")
	requireCode(t, err, "invalid_transition", 5)
	_, err = runE(t, "intent", "show", "int-20260101-0000-ffff")
	requireCode(t, err, "not_found", 3)
	_, err = runE(t, "intent", "show", "../x")
	requireCode(t, err, "invalid_input", 2)
}

func TestIntent_List(t *testing.T) {
	intentSetup(t)
	a := addIntent(t, "--when", "mr:r!1:merged", "--do", "first", "--project", "p", "--task", "a")
	b := addIntent(t, "--when", "mr:r!2:merged", "--do", "second")
	mustRun(t, "intent", "done", b.ID)
	out := mustRun(t, "intent", "list")
	if !strings.Contains(out, a.ID+"  waiting  p/a  mr:r!1:merged  do: first  (expires ") || strings.Contains(out, b.ID) {
		t.Fatalf("list:\n%s", out)
	}
	if out := mustRun(t, "intent", "list", "--status", "all"); !strings.Contains(out, b.ID) {
		t.Fatalf("list --status all:\n%s", out)
	}
	if out := mustRun(t, "intent", "list", "--status", "done", "--project", "_"); !strings.Contains(out, b.ID) || strings.Contains(out, a.ID) {
		t.Fatalf("list done in _:\n%s", out)
	}
	_, err := runE(t, "intent", "list", "--status", "nope")
	requireCode(t, err, "invalid_input", 2)
}

func TestTrack_ValidatesAndPrintsTheRecordID(t *testing.T) {
	registry := intentSetup(t)
	t.Setenv("AGMD_TURN_FILE", writeTurnFile(t, "60a01964"))
	out := mustRun(t, "track", "-p", "p", "-t", "a", "-i", "Start the worker for a")
	id := strings.TrimPrefix(strings.TrimSpace(out), "recorded ")
	recs := journal(t, registry, "p")
	last := recs[len(recs)-1]
	if !strings.HasPrefix(out, "recorded ev-") || strings.Count(out, "\n") != 1 || last.ID != id ||
		last.Type != "track.declared" || last.Task != "a" || last.Why != "Start the worker for a" ||
		last.Turn != "60a01964" || last.Actor != "orchestrator" || last.Before != nil {
		t.Fatalf("output %q, record %+v", out, last)
	}
	// No project, with a reason; the project/task form.
	mustRun(t, "track", "--no-task", "restart of a stuck watch", "-i", "Restart the watch")
	if recs := journal(t, registry, "_"); recs[len(recs)-1].Data["no_task"] != "restart of a stuck watch" {
		t.Fatalf("no-task record = %+v", recs[len(recs)-1])
	}
	mustRun(t, "track", "-t", "p/b", "-i", "Work on b now")

	for _, args := range [][]string{
		{"-p", "p", "-t", "a"},                                 // no -i
		{"-p", "p", "-t", "a", "-i", "short"},                  // -i under 8
		{"-p", "p", "-t", "a", "-i", strings.Repeat("x", 201)}, // -i over 200
		{"-p", "p", "-t", "a", "-i", "two\nlines here"},        // one line
		{"-p", "p", "-i", "Do something"},                      // neither -t nor --no-task
		{"-p", "p", "-t", "a", "--no-task", "because of it all", "-i", "Do something"},
		{"-p", "p", "--no-task", "too short", "-i", "Do something"},
		{"-t", "a", "-i", "Do something"}, // -t without -p
	} {
		_, err := runE(t, append([]string{"track"}, args...)...)
		requireCode(t, err, "invalid_input", 2)
	}
	_, err := runE(t, "track", "-p", "nowhere", "--no-task", "a one-off disk check", "-i", "Check the disk")
	requireCode(t, err, "not_found", 3)
	_, err = runE(t, "track", "-p", "p", "-t", "typo", "-i", "Do something")
	requireCode(t, err, "not_found", 3)
	mustRun(t, "task", "status", "b", "completed", "--project", "p")
	_, err = runE(t, "track", "-p", "p", "-t", "b", "-i", "Do something")
	requireCode(t, err, "completed", 4)
	if !strings.HasPrefix(err.Error(), "completed: reopen it or name another") {
		t.Errorf("message: %v", err)
	}
	if fileExists(filepath.Join(registry, "task", "nowhere")) {
		t.Error("track created a project folder")
	}
}

func writeTurnFile(t *testing.T, turn string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "turn.json")
	if err := os.WriteFile(path, []byte(`{"turn":"`+turn+`"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func mustRun(t *testing.T, args ...string) string {
	t.Helper()
	out, err := runE(t, args...)
	if err != nil {
		t.Fatalf("agmd %v: %v\n%s", args, err, out)
	}
	return out
}

// Who may change a trigger (reschedule, confirm): the orchestrator and the
// user any intent; anyone else only its own, never into check:, and its
// --auto is dropped. The trigger's author and time are recorded.
func TestIntent_RetriggerActorRule(t *testing.T) {
	registry := intentSetup(t)
	as := func(actor string) { t.Helper(); t.Setenv("AGMD_ACTOR", actor) }

	as("orchestrator")
	orch := addIntent(t, "--when", "mr:r!1:merged", "--do", "x", "--auto", "agent-run board check")
	if orch.TriggerBy != "orchestrator" || orch.TriggerAt == "" {
		t.Fatalf("add: trigger_by %q at %q", orch.TriggerBy, orch.TriggerAt)
	}

	// A job, the cli and a hook: not an intent of someone else, in any form.
	for _, actor := range []string{"job-7", "cli", "hook", "app"} {
		as(actor)
		for _, args := range [][]string{
			{"intent", "reschedule", orch.ID, "--when", "check:touch /tmp/pwned"},
			{"intent", "reschedule", orch.ID, "--when", "mr:r!2:merged"},
			{"intent", "reschedule", orch.ID, "--for", "1h"},
		} {
			_, err := runE(t, args...)
			requireCode(t, err, "forbidden", 5)
		}
	}
	as("orchestrator")
	if got := getIntent(t, orch.ID); got.When != "mr:r!1:merged" || got.TriggerBy != "orchestrator" || got.Auto == "" {
		t.Fatalf("changed by a refused actor: %+v", got)
	}

	// The orchestrator and the user: any intent, check: too; --auto kept.
	for _, actor := range []string{"orchestrator", "user"} {
		as(actor)
		mustRun(t, "intent", "reschedule", orch.ID, "--when", "check:true")
		got := getIntent(t, orch.ID)
		if got.When != "check:true" || got.TriggerBy != actor || got.TriggerAt == "" || got.Auto == "" {
			t.Fatalf("%s reschedule: %+v", actor, got)
		}
	}
	mustRun(t, "intent", "due", "--run-checks")
	if got := getIntent(t, orch.ID); got.Status != "fired" {
		t.Fatalf("a check: set by the user did not run: %+v", got)
	}

	// A job: its own intent, not into check:; it loses its --auto.
	as("job-7")
	own := addIntent(t, "--when", "mr:r!3:merged", "--do", "x", "--auto", "mr-status x")
	_, err := runE(t, "intent", "reschedule", own.ID, "--when", "check:true")
	requireCode(t, err, "forbidden", 5)
	mustRun(t, "intent", "reschedule", own.ID, "--when", "mr:r!4:merged")
	got := getIntent(t, own.ID)
	if got.When != "mr:r!4:merged" || got.TriggerBy != "job-7" || got.Auto != "" {
		t.Fatalf("job reschedules its own: %+v", got)
	}
	recs := intentRecords(t, registry, own.ID)
	last := recs[len(recs)-1]
	if last.Type != "intent.rescheduled" || last.Actor != "job-7" || last.Data["by"] != "job-7" || last.Data["auto_dropped"] != "mr-status x" {
		t.Fatalf("record = %+v", last)
	}

	// Confirm follows the same rule: a hook's suspected promise is
	// confirmed by the orchestrator into a check: that runs (it is the
	// orchestrator's trigger), and not by a job.
	as("hook")
	sus := addIntent(t, "--suspected", "--do", "I'll look once it is ready")
	as("job-7")
	_, err = runE(t, "intent", "confirm", sus.ID, "--when", "mr:r!5:merged")
	requireCode(t, err, "forbidden", 5)
	as("hook")
	_, err = runE(t, "intent", "confirm", sus.ID, "--when", "check:true")
	requireCode(t, err, "forbidden", 5)
	as("orchestrator")
	mustRun(t, "intent", "confirm", sus.ID, "--when", "check:true")
	mustRun(t, "intent", "due", "--run-checks")
	if got := getIntent(t, sus.ID); got.Status != "fired" || got.TriggerBy != "orchestrator" {
		t.Fatalf("orchestrator-confirmed check: %+v", got)
	}

	// An --auto whose trigger a job set is never run, even when the
	// orchestrator filed it (an older file without the rule, edited).
	as("orchestrator")
	edited := addIntent(t, "--when", "mr:r!6:merged", "--do", "x", "--auto", "mr-status x")
	path := filepath.Join(registry, "intent", "_", edited.ID+".md")
	raw := readFile(t, path)
	if err := os.WriteFile(path, []byte(strings.Replace(raw, "trigger_by: orchestrator", "trigger_by: job-9", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, "log", "add", "--type", "mr.merged", "--ref", "mr:r!6")
	_, err = runE(t, "intent", "run", edited.ID)
	requireCode(t, err, "invalid_transition", 5)
	mustRun(t, "intent", "due")
	if got := getIntent(t, edited.ID); got.Status != "invalid" {
		t.Fatalf("auto with a job's trigger: %+v", got)
	}
}

// A fired intent made invalid by the tick is delivered again (the owner was
// told it fired; now he is told it is invalid).
func TestIntent_InvalidatedFiredIntentIsDueAgain(t *testing.T) {
	intentSetup(t)
	t.Setenv("AGMD_ACTOR", "job-7")
	in := addIntent(t, "--when", "mr:r!1:merged", "--do", "x", "--auto", "mr-status x")
	t.Setenv("AGMD_ACTOR", "agent-run")
	mustRun(t, "log", "add", "--type", "mr.merged", "--ref", "mr:r!1")
	mustRun(t, "intent", "delivered", in.ID)
	due := intentDueJSON(t)
	if ids(due.Due) != in.ID || due.Due[0].Status != "invalid" || due.Due[0].Delivered != nil {
		t.Fatalf("due = %+v", due.Due)
	}
}

// The lookback takes the earliest event by its time (data.at, else the
// record's), whatever journal it is in; a merge wins over a close.
func TestIntent_LookbackTakesTheEarliestEvent(t *testing.T) {
	intentSetup(t)
	// Merged in p, closed later without a project (log/_ is read first).
	mustRun(t, "log", "add", "--type", "mr.merged", "--project", "p", "--ref", "mr:r!1")
	mustRun(t, "log", "add", "--type", "mr.closed", "--ref", "mr:r!1")
	if in := addIntent(t, "--when", "mr:r!1:merged", "--do", "x"); in.Status != "fired" || in.Fired.Outcome != "positive" {
		t.Fatalf("merged then closed elsewhere: %+v", in)
	}
	// Closed first, then reopened and merged: the merge.
	mustRun(t, "log", "add", "--type", "mr.closed", "--project", "p", "--ref", "mr:r!2")
	mustRun(t, "log", "add", "--type", "mr.merged", "--ref", "mr:r!2")
	if in := addIntent(t, "--when", "mr:r!2:merged", "--do", "x"); in.Fired == nil || in.Fired.Outcome != "positive" {
		t.Fatalf("closed then merged: %+v", in)
	}
	// Reported out of order: the answer happened first by data.at, though
	// the close was logged first and its journal is read first.
	mustRun(t, "log", "add", "--type", "decision.closed", "--ref", "decision:t1", "--data", `{"at":"2026-12-01T10:00:00Z"}`)
	ans := strings.Fields(mustRun(t, "log", "add", "--type", "decision.answered", "--project", "p", "--ref", "decision:t1",
		"--data", `{"at":"2026-12-01T09:00:00Z"}`))[0]
	in := addIntent(t, "--when", "decision:t1:answered", "--do", "x")
	if in.Fired == nil || in.Fired.Outcome != "positive" || in.Fired.Event != ans {
		t.Fatalf("earliest by data.at: %+v", in)
	}
	// Two ends of one job (one per task): the first.
	first := strings.Fields(mustRun(t, "log", "add", "--type", "job.ended", "--project", "p", "--ref", "job:j1", "--key", "job.ended:j1:failed"))[0]
	mustRun(t, "log", "add", "--type", "job.ended", "--ref", "job:j1", "--key", "job.ended:j1:done")
	if in := addIntent(t, "--when", "job:j1:done", "--do", "x"); in.Fired == nil || in.Fired.Event != first || in.Fired.Outcome != "negative" {
		t.Fatalf("earliest job end: %+v", in)
	}
}

func TestIntent_ForAndNames(t *testing.T) {
	registry := intentSetup(t)
	_, err := runE(t, "intent", "add", "--for", "500ms", "--do", "x")
	requireCode(t, err, "invalid_input", 2)
	in := addIntent(t, "--for", "1500ms", "--do", "x")
	at, perr := time.Parse(time.RFC3339, strings.TrimPrefix(in.When, "at:"))
	if perr != nil || !at.After(time.Now()) {
		t.Fatalf("--for 1500ms: %s", in.When)
	}
	// A task ref that climbs out of its project is refused before lookup.
	run(t, "task", "new", "other", "--project", "q", "--content", "x")
	for _, args := range [][]string{
		{"intent", "add", "--when", "mr:r!1:merged", "--do", "x", "--task", "p/../q/other"},
		{"intent", "add", "--when", "mr:r!1:merged", "--do", "x", "--project", "p", "--task", "../q/other"},
		{"track", "-t", "p/../q/other", "-i", "Do something"},
		{"track", "-p", "p", "-t", "../q/other", "-i", "Do something"},
	} {
		_, err := runE(t, args...)
		requireCode(t, err, "invalid_input", 2)
	}
	_ = registry
	// done on a cancelled intent says what reschedule says.
	c := addIntent(t, "--when", "mr:r!9:merged", "--do", "x")
	mustRun(t, "intent", "cancel", c.ID)
	_, err = runE(t, "intent", "done", c.ID)
	requireCode(t, err, "invalid_transition", 5)
	if !strings.Contains(err.Error(), "file a new intent") {
		t.Errorf("message: %v", err)
	}
}

// "agents/" (an unset variable after the slash) names no task: refused in
// track and intent add, never taken as "no task" with an empty reason.
func TestIntent_EmptyTaskAfterTheSlashIsRefused(t *testing.T) {
	registry := intentSetup(t)
	before := len(journal(t, registry, "p"))
	for _, args := range [][]string{
		{"track", "-t", "p/", "-i", "Do something"},
		{"track", "-p", "p", "-t", "p/", "-i", "Do something"},
		{"track", "-t", "/a", "-i", "Do something"},
		{"track", "-t", "p/ ", "-i", "Do something"},
		{"intent", "add", "--when", "mr:r!1:merged", "--do", "x", "--task", "p/"},
		{"intent", "add", "--when", "mr:r!1:merged", "--do", "x", "--project", "p", "--task", "p/"},
		{"intent", "add", "--when", "mr:r!1:merged", "--do", "x", "--task", "/a"},
	} {
		_, err := runE(t, args...)
		requireCode(t, err, "invalid_input", 2)
	}
	if n := len(journal(t, registry, "p")); n != before {
		t.Fatalf("refused commands wrote %d records", n-before)
	}
	if fileExists(filepath.Join(registry, "intent")) {
		t.Error("a refused intent add wrote an intent")
	}
}

// A huge count of days or weeks must not wrap around into a short time.
func TestIntent_HugeDurationsAreRefused(t *testing.T) {
	intentSetup(t)
	for _, args := range [][]string{
		{"--when", "mr:r!1:merged", "--expires", "213504d"},
		{"--when", "mr:r!1:merged", "--expires", "30500w"},
		{"--when", "mr:r!1:merged", "--expires", "99999999999999999999d"},
		{"--for", "213504d"},
		{"--for", "99999999999999999999w"},
		{"--for", "9999999999h"},
	} {
		_, err := runE(t, append([]string{"intent", "add", "--do", "x"}, args...)...)
		requireCode(t, err, "invalid_input", 2)
	}
}
