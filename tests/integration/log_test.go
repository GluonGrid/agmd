package integration

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

type journalRec struct {
	ID          string         `json:"id"`
	T           string         `json:"t"`
	Type        string         `json:"type"`
	Key         string         `json:"key"`
	Project     string         `json:"project"`
	Task        string         `json:"task"`
	Actor       string         `json:"actor"`
	Ref         string         `json:"ref"`
	Turn        string         `json:"turn"`
	Before      map[string]any `json:"before"`
	After       map[string]any `json:"after"`
	Why         string         `json:"why"`
	Data        map[string]any `json:"data"`
	TaskMissing bool           `json:"task_missing"`
}

// logSetup is setup(t) with the journal's environment cleared, so a
// variable of the shell running the tests cannot leak into the records.
func logSetup(t *testing.T) string {
	t.Helper()
	registry := setup(t)
	chdir(t)
	t.Setenv("AGMD_ACTOR", "")
	t.Setenv("AGMD_TURN_FILE", "")
	t.Setenv("AGMD_REDACT", "")
	t.Setenv("AGMD_AUTHOR", "")
	return registry
}

// journal reads every record of log/<dir>, in file order; every line must
// be a whole record.
func journal(t *testing.T, registry, dir string) []journalRec {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(registry, "log", dir, "*.jsonl"))
	sort.Strings(files)
	var recs []journalRec
	for _, f := range files {
		raw := readFile(t, f)
		if raw != "" && !strings.HasSuffix(raw, "\n") {
			t.Fatalf("%s does not end in a newline:\n%s", f, raw)
		}
		for _, line := range strings.Split(strings.TrimSuffix(raw, "\n"), "\n") {
			if line == "" {
				continue
			}
			var rec journalRec
			if err := json.Unmarshal([]byte(line), &rec); err != nil {
				t.Fatalf("%s: line is not a record: %v\n%s", f, err, line)
			}
			recs = append(recs, rec)
		}
	}
	return recs
}

func journalPath(registry, dir string) string {
	return filepath.Join(registry, "log", dir, time.Now().UTC().Format("2006-01")+".jsonl")
}

// journalWatch checks the records a command adds to one project's journal.
type journalWatch struct {
	t        *testing.T
	registry string
	project  string
	seen     int
}

// next returns the records written since the last call, failing unless
// their types are want (in order). The record of a Miscellaneous goal that
// `task new` made by the way is passed over unless want names a goal.* type.
func (w *journalWatch) next(want ...string) []journalRec {
	w.t.Helper()
	all := journal(w.t, w.registry, w.project)
	added := all[w.seen:]
	w.seen = len(all)
	if !strings.Contains(strings.Join(want, ","), "goal.") {
		added = slices.DeleteFunc(slices.Clone(added), func(r journalRec) bool { return strings.HasPrefix(r.Type, "goal.") })
	}
	var got []string
	for _, r := range added {
		got = append(got, r.Type)
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		w.t.Fatalf("new records %v, want %v\n%+v", got, want, added)
	}
	return added
}

func requireChange(t *testing.T, rec journalRec, task, field string, before, after any) {
	t.Helper()
	if rec.Task != task {
		t.Fatalf("%s record is for task %q, want %q", rec.Type, rec.Task, task)
	}
	b, a := jsonText(rec.Before[field]), jsonText(rec.After[field])
	if b != jsonText(before) || a != jsonText(after) {
		t.Fatalf("%s %s: %s -> %s, want %s -> %s\n%+v", rec.Type, field, b, a, jsonText(before), jsonText(after), rec)
	}
}

func jsonText(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

func TestLog_EveryChangingCommandWritesOneRecord(t *testing.T) {
	registry := logSetup(t)
	w := &journalWatch{t: t, registry: registry, project: "p"}
	p := []string{"--project", "p"}
	do := func(args ...string) {
		t.Helper()
		if out, err := runE(t, append(args, p...)...); err != nil {
			t.Fatalf("agmd %v: %v\n%s", args, err, out)
		}
	}

	do("task", "new", "a", "--content", "first")
	rec := w.next("task.created")[0]
	if rec.Before != nil || rec.After["status"] != "pending" || rec.After["subject"] != "first" || rec.Actor != "cli" || rec.ID == "" || rec.T == "" {
		t.Fatalf("created record = %+v", rec)
	}
	do("task", "new", "b", "--content", "second")
	w.next("task.created")

	do("task", "dep", "add", "b", "a")
	requireChange(t, w.next("task.dep")[0], "b", "depends_on", []string{}, []string{"a"})
	do("task", "dep", "remove", "b", "a")
	requireChange(t, w.next("task.dep")[0], "b", "depends_on", []string{"a"}, []string{})

	do("task", "update", "a", "-p", "1", "--content", "changed")
	rec = w.next("task.updated")[0]
	requireChange(t, rec, "a", "priority", 2, 1)
	if _, ok := rec.After["content"]; !ok || strings.Contains(jsonText(rec.After), "changed") {
		t.Fatalf("a body change is recorded as a hash, not its text: %+v", rec.After)
	}

	do("task", "assign", "a", "--workflow-id", "w1")
	rec = w.next("task.claimed")[0]
	requireChange(t, rec, "a", "workflow_id", "", "w1")
	if rec.Actor != "w1" {
		t.Fatalf("assign actor = %q, want the workflow", rec.Actor)
	}
	do("task", "unassign", "a")
	requireChange(t, w.next("task.released")[0], "a", "workflow_id", "w1", "")

	do("task", "next", "--claim", "--workflow-id", "w2")
	rec = w.next("task.claimed")[0]
	requireChange(t, rec, "a", "status", "pending", "in_progress")
	requireChange(t, rec, "a", "workflow_id", "", "w2")
	// A resume and a heartbeat change nothing: no record.
	do("task", "next", "--claim", "--workflow-id", "w2")
	do("task", "heartbeat", "--workflow-id", "w2")
	w.next()

	do("task", "comment", "a", "progress", "--author", "w2")
	rec = w.next("task.commented")[0]
	if rec.Task != "a" || rec.Actor != "w2" || rec.Data["author"] != "w2" || rec.Data["n"] != float64(1) || strings.Contains(jsonText(rec), "progress") {
		t.Fatalf("comment record = %+v", rec)
	}
	do("task", "comment", "a", "--delete", "1", "--author", "w2")
	if rec = w.next("task.comment_deleted")[0]; rec.Data["n"] != float64(1) {
		t.Fatalf("comment delete record = %+v", rec)
	}

	do("task", "status", "a", "completed")
	requireChange(t, w.next("task.status")[0], "a", "status", "in_progress", "completed")
	do("task", "status", "a", "completed") // already completed: no change, no record
	w.next()
	do("task", "reopen", "a")
	requireChange(t, w.next("task.reopened")[0], "a", "status", "completed", "pending")

	do("task", "new", "c", "--content", "old way")
	w.next("task.created")
	do("task", "dep", "add", "a", "c")
	w.next("task.dep")
	do("task", "replace", "c", "--by", "b")
	recs := w.next("task.replaced", "task.replaced", "task.replaced")
	requireChange(t, recs[0], "c", "status", "pending", "completed")
	requireChange(t, recs[0], "c", "replaced_by", "", "b")
	requireChange(t, recs[1], "b", "replaces", []string{}, []string{"c"})
	requireChange(t, recs[2], "a", "depends_on", []string{"c"}, []string{"b"})

	do("task", "dep", "remove", "a", "b")
	w.next("task.dep")
	do("task", "move", "b", "--to-project", "q", "--create")
	requireChange(t, w.next("task.moved")[0], "b", "project", "p", "q")
	if q := journal(t, registry, "q"); len(q) != 1 || q[0].Type != "task.moved" || q[0].Task != "b" {
		t.Fatalf("target journal = %+v", q)
	}

	do("task", "assign", "a", "--workflow-id", "w9", "--force")
	w.next("task.claimed")
	do("task", "unassign", "--all", "--workflow-id", "w9")
	requireChange(t, w.next("task.released")[0], "a", "workflow_id", "w9", "")

	do("task", "delete", "a", "--force")
	rec = w.next("task.deleted")[0]
	if rec.Task != "a" || rec.After != nil || rec.Before["status"] != "pending" {
		t.Fatalf("delete record = %+v", rec)
	}

	do("task", "new", "h", "--human", "--check", "true", "--content", "human step")
	w.next("task.created")
	do("task", "check")
	rec = w.next("task.status")[0]
	requireChange(t, rec, "h", "status", "pending", "completed")
	if rec.Actor != "check" {
		t.Fatalf("check actor = %q", rec.Actor)
	}

	do("task", "clean", "--force") // deletes c (replaced) and h
	recs = w.next("task.deleted", "task.deleted")
	if names := recs[0].Task + "," + recs[1].Task; names != "c,h" && names != "h,c" {
		t.Fatalf("clean deleted %s", names)
	}
}

func TestLog_ActorFromEnvironment(t *testing.T) {
	registry := logSetup(t)
	t.Setenv("AGMD_ACTOR", "orchestrator")
	run(t, "task", "new", "a", "--project", "p", "--content", "x", "--feature", "f")
	run(t, "log", "add", "--type", "job.queued", "--project", "p")
	run(t, "log", "add", "--type", "job.queued", "--project", "p", "--actor", "agent-run")
	recs := journal(t, registry, "p")
	if len(recs) != 3 || recs[0].Actor != "orchestrator" || recs[1].Actor != "orchestrator" || recs[2].Actor != "agent-run" {
		t.Fatalf("records = %+v", recs)
	}
}

func TestLog_WebBoardChangesAreRecordedAsApp(t *testing.T) {
	registry := logSetup(t)
	run(t, "task", "new", "a", "--project", "proj-a", "--content", "work")
	run(t, "task", "next", "--claim", "--workflow-id", "agent-1", "--project", "proj-a")
	w := &journalWatch{t: t, registry: registry, project: "proj-a"}
	w.next("task.created", "task.claimed")
	srv := boardServer(t)
	base := srv.URL + "/api/tasks"

	if status, data := webDo(t, "POST", base, map[string]any{"project": "proj-a", "subject": "From board"}, nil); status != http.StatusOK {
		t.Fatalf("create = %d %s", status, data)
	}
	if rec := w.next("task.created")[0]; rec.Task != "from-board" || rec.Actor != "app" {
		t.Fatalf("create record = %+v", rec)
	}
	webDo(t, "PATCH", base+"/proj-a/a", map[string]any{"subject": "Renamed"}, nil)
	requireChange(t, w.next("task.updated")[0], "a", "subject", "work", "Renamed")
	webDo(t, "POST", base+"/proj-a/a/comments", map[string]any{"author": "user", "body": "hi"}, nil)
	w.next("task.commented")
	webDo(t, "DELETE", base+"/proj-a/a/claim", nil, nil)
	requireChange(t, w.next("task.released")[0], "a", "workflow_id", "agent-1", "")
	webDo(t, "PATCH", base+"/proj-a/a", map[string]any{"status": "completed"}, nil)
	requireChange(t, w.next("task.status")[0], "a", "status", "pending", "completed")
	webDo(t, "DELETE", base+"/proj-a/from-board", nil, nil)
	if rec := w.next("task.deleted")[0]; rec.Task != "from-board" || rec.Actor != "app" {
		t.Fatalf("delete record = %+v", rec)
	}
}

func TestLogAdd_SameKeyTwiceWritesOneRecord(t *testing.T) {
	registry := logSetup(t)
	run(t, "task", "new", "android-intent-view", "--project", "agents", "--content", "x", "--feature", "f")
	args := []string{"log", "add", "--type", "mr.merged", "--project", "agents", "--task", "android-intent-view",
		"--ref", "mr:agents!84", "--key", "mr.merged:agents!84", "--actor", "agent-run",
		"--why", "Merged: https://example.com/84", "--data", `{"by":"user"}`}
	first, err := runE(t, args...)
	if err != nil {
		t.Fatalf("first add: %v", err)
	}
	second, err := runE(t, args...)
	if err != nil {
		t.Fatalf("repeat add: %v (want exit 0)", err)
	}
	// The first prints the id and what the rule did; a repeat only the id.
	first = strings.Fields(first)[0]
	if first != strings.TrimSpace(second) || !strings.HasPrefix(first, "ev-") {
		t.Fatalf("repeat printed %q, first %q", second, first)
	}
	var events []journalRec
	for _, r := range journal(t, registry, "agents") {
		if r.Type == "mr.merged" {
			events = append(events, r)
		}
	}
	if len(events) != 1 {
		t.Fatalf("%d mr.merged records, want 1", len(events))
	}
	e := events[0]
	if e.ID != strings.TrimSpace(first) || e.Key != "mr.merged:agents!84" || e.Ref != "mr:agents!84" || e.Actor != "agent-run" ||
		e.Task != "android-intent-view" || e.Data["by"] != "user" || e.Why != "Merged: https://example.com/84" || e.TaskMissing {
		t.Fatalf("record = %+v", e)
	}

	// Keys are kept for good: a lost index is rebuilt from the journal.
	if err := os.Remove(filepath.Join(registry, "log", "agents", "keys.idx")); err != nil {
		t.Fatal(err)
	}
	if third, err := runE(t, args...); err != nil || strings.TrimSpace(third) != strings.TrimSpace(first) {
		t.Fatalf("after losing keys.idx: %q, %v", third, err)
	}
	if idx := readFile(t, filepath.Join(registry, "log", "agents", "keys.idx")); idx != "#agmd-keys 2\nmr.merged:agents!84\t"+e.ID+"\tagents/android-intent-view\n@mr.merged:mr:agents!84\t"+e.ID+"\tagents/android-intent-view\t\n" {
		t.Fatalf("rebuilt keys.idx = %q", idx)
	}
	// Another key is a new record; the same key in another project too.
	run(t, "log", "add", "--type", "mr.merged", "--project", "agents", "--key", "mr.merged:agents!85")
	run(t, "log", "add", "--type", "mr.merged", "--project", "other", "--key", "mr.merged:agents!84")
	// task.created, the rule's task.status, and the two mr.merged.
	if n := len(journal(t, registry, "agents")); n != 4 {
		t.Fatalf("agents journal has %d records, want 4", n)
	}
	if n := len(journal(t, registry, "other")); n != 1 {
		t.Fatalf("other journal has %d records, want 1", n)
	}
}

func TestLogAdd_KeyMissingFromIndexAfterACrashIsStillARepeat(t *testing.T) {
	registry := logSetup(t)
	run(t, "log", "add", "--type", "job.ended", "--key", "k1")
	// A crash after the journal line and before the index line.
	line := `{"id":"ev-01M8P5GQGHC6C5","t":"2026-11-30T05:10:00Z","type":"job.ended","key":"k2"}` + "\n"
	f, err := os.OpenFile(journalPath(registry, "_"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(line)
	f.Close()

	out, err := runE(t, "log", "add", "--type", "job.ended", "--key", "k2")
	if err != nil || strings.TrimSpace(out) != "ev-01M8P5GQGHC6C5" {
		t.Fatalf("repeat after crash = %q, %v", out, err)
	}
	if n := len(journal(t, registry, "_")); n != 2 {
		t.Fatalf("%d records, want 2", n)
	}
}

// Review note 1 of PR 12: the crash gap followed by a record without a key
// used to lose the key, so a later repeat wrote a duplicate.
func TestLogAdd_KeyMissingAfterACrashSurvivesAnUnkeyedWrite(t *testing.T) {
	registry := logSetup(t)
	run(t, "log", "add", "--type", "job.ended", "--key", "k1")
	line := `{"id":"ev-01M8P5GQGHC6C5","t":"2026-11-30T05:10:00Z","type":"job.ended","key":"k2"}` + "\n"
	f, err := os.OpenFile(journalPath(registry, "_"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(line)
	f.Close()

	// A record without a key comes next: it must add k2 to the index first.
	run(t, "log", "add", "--type", "job.started")
	idx := readFile(t, filepath.Join(registry, "log", "_", "keys.idx"))
	if !strings.Contains(idx, "k2\tev-01M8P5GQGHC6C5\t/\n") {
		t.Fatalf("keys.idx after an unkeyed write = %q", idx)
	}
	out, err := runE(t, "log", "add", "--type", "job.ended", "--key", "k2")
	if err != nil || strings.TrimSpace(out) != "ev-01M8P5GQGHC6C5" {
		t.Fatalf("repeat = %q, %v", out, err)
	}
	if n := len(journal(t, registry, "_")); n != 3 {
		t.Fatalf("%d records, want 3", n)
	}
	// The next writes do not add the key a second time.
	run(t, "log", "add", "--type", "job.started")
	if got := strings.Count(readFile(t, filepath.Join(registry, "log", "_", "keys.idx")), "k2\t"); got != 1 {
		t.Fatalf("k2 is %d times in keys.idx", got)
	}
}

func TestLogAdd_ExitCodes(t *testing.T) {
	registry := logSetup(t)
	run(t, "task", "new", "a", "--project", "p", "--content", "x", "--feature", "f")

	_, err := runE(t, "log", "add", "--type", "no.such")
	requireCode(t, err, "invalid_input", 2)
	_, err = runE(t, "log", "add", "--type", "task.status", "--project", "p")
	requireCode(t, err, "invalid_input", 2)
	_, err = runE(t, "log", "add")
	requireCode(t, err, "invalid_input", 2)
	_, err = runE(t, "log", "add", "--type", "mr.opened", "--task", "a")
	requireCode(t, err, "invalid_input", 2)
	_, err = runE(t, "log", "add", "--type", "mr.opened", "--project", "p", "--data", "[1]")
	requireCode(t, err, "invalid_input", 2)
	_, err = runE(t, "log", "add", "--type", "mr.opened", "--project", "p", "--key", "a\tb")
	requireCode(t, err, "invalid_input", 2)
	if n := len(journal(t, registry, "p")); n != 1 {
		t.Fatalf("refused adds wrote records: %d", n)
	}

	// A task that does not exist: exit 3, but the event is kept.
	out, err := runE(t, "log", "add", "--type", "mr.opened", "--project", "p", "--task", "typo", "--key", "mr.opened:x")
	requireCode(t, err, "not_found", 3)
	recs := journal(t, registry, "p")
	last := recs[len(recs)-1]
	if !last.TaskMissing || last.Task != "typo" || !strings.HasPrefix(out, last.ID) {
		t.Fatalf("missing-task record = %+v, output %q", last, out)
	}
	// The project/task form, and a project without a folder.
	if _, err := runE(t, "log", "add", "--type", "job.started", "--task", "p/a"); err != nil {
		t.Fatalf("p/a: %v", err)
	}
	_, err = runE(t, "log", "add", "--type", "mr.opened", "--project", "nowhere", "--task", "x")
	requireCode(t, err, "not_found", 3)
	if fileExists(filepath.Join(registry, "task", "nowhere")) {
		t.Error("log add created a task folder for an unknown project")
	}
}

func TestLog_TornLastLineIsCutAtTheNextWrite(t *testing.T) {
	registry := logSetup(t)
	run(t, "log", "add", "--type", "job.started", "--key", "a")
	path := journalPath(registry, "_")
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"id":"ev-01M8P5GQGHC6C5","t":"2026-11-30T05:1`)
	f.Close()

	// Readers skip the torn line without counting it.
	if out := run(t, "log", "list"); strings.Contains(out, "unreadable") {
		t.Errorf("a torn last line is counted as unreadable:\n%s", out)
	}
	run(t, "log", "add", "--type", "job.started", "--key", "b")
	recs := journal(t, registry, "_") // fails on any line that is not a record
	if len(recs) != 2 || recs[0].Key != "a" || recs[1].Key != "b" {
		t.Fatalf("records after repair = %+v", recs)
	}

	// A whole record that only lacks its newline is kept.
	f, _ = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"id":"ev-01M8P5GQGHC6C6","t":"2026-11-30T05:10:00Z","type":"job.started","key":"c"}`)
	f.Close()
	run(t, "log", "add", "--type", "job.started", "--key", "d")
	recs = journal(t, registry, "_")
	if len(recs) != 4 || recs[2].Key != "c" || recs[3].Key != "d" {
		t.Fatalf("records = %+v", recs)
	}
	// ... and its key counts as a repeat.
	if out, _ := runE(t, "log", "add", "--type", "job.started", "--key", "c"); strings.TrimSpace(out) != "ev-01M8P5GQGHC6C6" {
		t.Fatalf("key of the repaired line = %q", out)
	}
}

func TestLogList_FiltersOrderAndUnreadableLines(t *testing.T) {
	registry := logSetup(t)
	run(t, "task", "new", "a", "--project", "p", "--content", "x", "--feature", "f")
	// Each rule writes its task.* record beside the event.
	run(t, "log", "add", "--type", "mr.opened", "--project", "p", "--task", "a", "--key", "o", "--ref", "mr:p!1")
	run(t, "log", "add", "--type", "mr.merged", "--project", "p", "--task", "a", "--key", "m", "--ref", "mr:p!1")
	run(t, "log", "add", "--type", "job.ended", "--project", "q", "--key", "j")
	run(t, "log", "add", "--type", "deploy.ok", "--key", "d")
	run(t, "log", "add", "--type", "turn.opened", "--key", "t")

	list := func(args ...string) ([]journalRec, int) {
		t.Helper()
		out, err := runE(t, append([]string{"log", "list", "--json"}, args...)...)
		if err != nil {
			t.Fatalf("log list %v: %v", args, err)
		}
		var payload struct {
			Records    []journalRec `json:"records"`
			Unreadable int          `json:"unreadable"`
		}
		if err := json.Unmarshal([]byte(out), &payload); err != nil {
			t.Fatalf("log list JSON: %v\n%s", err, out)
		}
		return payload.Records, payload.Unreadable
	}
	types := func(recs []journalRec) string {
		var out []string
		for _, r := range recs {
			out = append(out, r.Type)
		}
		return strings.Join(out, ",")
	}

	all, _ := list()
	if got := types(all); got != "deploy.ok,job.ended,task.status,mr.merged,task.claimed,mr.opened,task.created" {
		t.Errorf("all (newest first, no turns) = %s", got)
	}
	if got, _ := list("--project", "p"); types(got) != "task.status,mr.merged,task.claimed,mr.opened,task.created" {
		t.Errorf("--project p = %s", types(got))
	}
	if got, _ := list("--type", "mr.*"); types(got) != "mr.merged,mr.opened" {
		t.Errorf("--type mr.* = %s", types(got))
	}
	if got, _ := list("--task", "p/a", "--limit", "2"); types(got) != "task.status,mr.merged" {
		t.Errorf("--task p/a --limit 2 = %s", types(got))
	}
	if got, _ := list("--type", "turn.*"); types(got) != "turn.opened" {
		t.Errorf("--type turn.* = %s", types(got))
	}
	if got, _ := list("--since", time.Now().UTC().Add(time.Hour).Format(time.RFC3339)); len(got) != 0 {
		t.Errorf("--since in an hour = %s", types(got))
	}
	if got, _ := list("--since", time.Now().UTC().Format("2006-01-02")); len(got) != 7 {
		t.Errorf("--since today = %s", types(got))
	}
	_, err := runE(t, "log", "list", "--since", "yesterday")
	requireCode(t, err, "invalid_input", 2)

	f, _ := os.OpenFile(journalPath(registry, "p"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("not json\n")
	f.Close()
	if got, bad := list("--project", "p"); bad != 1 || len(got) != 5 {
		t.Errorf("unreadable = %d, records %d", bad, len(got))
	}
	if out := run(t, "log", "list", "--project", "p"); !strings.Contains(out, "1 unreadable line") || !strings.Contains(out, "mr.merged  p/a") {
		t.Errorf("text list:\n%s", out)
	}

	out := run(t, "log", "show", all[1].ID)
	if !strings.Contains(out, `"type": "job.ended"`) || !strings.Contains(out, `"project": "q"`) {
		t.Errorf("show:\n%s", out)
	}
	_, err = runE(t, "log", "show", "ev-01M8P5GQGHC6C5")
	requireCode(t, err, "not_found", 3)
	_, err = runE(t, "log", "show", "nonsense")
	requireCode(t, err, "invalid_input", 2)
}

func TestLog_TurnIDFromTurnFile(t *testing.T) {
	registry := logSetup(t)
	turnFile := filepath.Join(t.TempDir(), "current.json")
	writeFile(t, turnFile, `{"turn": "60a01964-4ecb-497b-bce2-f461fb4cca26", "declared": null}`)
	t.Setenv("AGMD_TURN_FILE", turnFile)
	run(t, "task", "new", "a", "--project", "p", "--content", "x", "--feature", "f")
	run(t, "log", "add", "--type", "job.queued", "--project", "p", "--key", "q1")

	old := time.Now().Add(-7 * time.Hour)
	os.Chtimes(turnFile, old, old)
	run(t, "log", "add", "--type", "job.queued", "--project", "p", "--key", "q2")

	recs := journal(t, registry, "p")
	if recs[0].Turn != "60a01964-4ecb-497b-bce2-f461fb4cca26" || recs[1].Turn != recs[0].Turn || recs[2].Turn != "" {
		t.Fatalf("turns = %q %q %q", recs[0].Turn, recs[1].Turn, recs[2].Turn)
	}
	out := run(t, "log", "list", "--turn", "60a01964", "--json")
	if strings.Count(out, `"id":"ev-`) != 2 {
		t.Errorf("--turn prefix:\n%s", out)
	}
}

func TestLog_RedactsWhyAndData(t *testing.T) {
	registry := logSetup(t)
	words := filepath.Join(t.TempDir(), "redact.json")
	writeFile(t, words, `{"names": ["Jane Roe"], "emails": ["jane@example.org"]}`)
	t.Setenv("AGMD_REDACT", words)
	run(t, "log", "add", "--type", "decision.answered", "--key", "d1",
		"--why", "Jane  Roe answered from JANE@example.org (not JaneRoeson)",
		"--data", `{"by": "Jane Roe", "list": ["jane@example.org", 3]}`)
	rec := journal(t, registry, "_")[0]
	if rec.Why != "the user answered from user@example.com (not JaneRoeson)" {
		t.Errorf("why = %q", rec.Why)
	}
	if got := jsonText(rec.Data); got != `{"by":"the user","list":["user@example.com",3]}` {
		t.Errorf("data = %s", got)
	}
}

// Review note 4 of PR 12: "_" and "_turn" are the journal's folders, not
// task projects.
func TestLog_JournalFolderNamesAreNotTaskProjects(t *testing.T) {
	registry := logSetup(t)
	for _, name := range []string{"_", "_turn"} {
		_, err := runE(t, "task", "new", "a", "--project", name, "--content", "x")
		requireCode(t, err, "invalid_input", 2)
		if !strings.Contains(err.Error(), "reserved for the journal") {
			t.Fatalf("task new --project %s: %v", name, err)
		}
		_, err = runE(t, "task", "status", name+"/a", "completed")
		requireCode(t, err, "invalid_input", 2)
		if fileExists(filepath.Join(registry, "task", name)) {
			t.Fatalf("task/%s was created", name)
		}
	}
	run(t, "task", "new", "a", "--project", "p", "--content", "x")
	_, err := runE(t, "task", "move", "a", "--project", "p", "--to-project", "_")
	requireCode(t, err, "invalid_input", 2)
	status, data := webPost(t, boardServer(t).URL+"/api/tasks", map[string]interface{}{"project": "_turn", "subject": "x"})
	if status != http.StatusBadRequest {
		t.Fatalf("web create in _turn = %d %s", status, data)
	}
}

// Every intent command and track write one record each to the journal of
// the intent's project; a command that changes nothing writes none.
func TestLog_IntentAndTrackWriteOneRecordEach(t *testing.T) {
	registry := logSetup(t)
	t.Setenv("AGMD_ACTOR", "orchestrator")
	run(t, "task", "new", "a", "--project", "p", "--content", "x")
	w := &journalWatch{t: t, registry: registry, project: "p"}
	w.next("task.created")

	id := strings.Fields(mustRun(t, "intent", "add", "--when", "mr:r!1:merged", "--do", "x", "--project", "p", "--task", "a"))[0]
	rec := w.next("intent.created")[0]
	if rec.Task != "a" || rec.Ref != "intent:"+id || rec.Data["when"] != "mr:r!1:merged" {
		t.Fatalf("intent.created = %+v", rec)
	}
	mustRun(t, "intent", "checked", id)
	w.next("intent.checked")
	mustRun(t, "intent", "checked", id)
	w.next()
	mustRun(t, "log", "add", "--type", "mr.merged", "--project", "p", "--ref", "mr:r!1")
	requireChange(t, w.next("mr.merged", "intent.fired")[1], "a", "status", "waiting", "fired")
	mustRun(t, "intent", "delivered", id)
	w.next("intent.delivered")
	mustRun(t, "intent", "reschedule", id, "--when", "mr:r!2:merged")
	w.next("intent.rescheduled")
	mustRun(t, "intent", "done", id)
	w.next("intent.done")
	mustRun(t, "intent", "done", id)
	w.next()

	sid := strings.Fields(mustRun(t, "intent", "add", "--suspected", "--do", "x", "--project", "p"))[0]
	w.next("intent.created")
	mustRun(t, "intent", "confirm", sid, "--when", "mr:r!3:merged")
	w.next("intent.confirmed")
	mustRun(t, "intent", "cancel", sid)
	w.next("intent.cancelled")
	did := strings.Fields(mustRun(t, "intent", "add", "--suspected", "--do", "x", "--project", "p"))[0]
	w.next("intent.created")
	mustRun(t, "intent", "dismiss", did)
	w.next("intent.dismissed")
	rid := strings.Fields(mustRun(t, "intent", "add", "--when", "mr:r!4:merged", "--do", "x", "--project", "p", "--auto", "mr-status x"))[0]
	w.next("intent.created")
	mustRun(t, "log", "add", "--type", "mr.merged", "--project", "p", "--ref", "mr:r!4")
	w.next("mr.merged", "intent.fired")
	mustRun(t, "intent", "run", rid)
	w.next("intent.running")
	iid := strings.Fields(mustRun(t, "intent", "add", "--when", "mr:r!5:merged", "--do", "x", "--project", "p"))[0]
	w.next("intent.created")
	mustRun(t, "intent", "checked", iid, "--invalid", "no such merge request")
	w.next("intent.invalid")
	mustRun(t, "intent", "list")
	mustRun(t, "intent", "due")
	w.next()

	mustRun(t, "track", "-p", "p", "-t", "a", "-i", "Start the worker for a")
	w.next("track.declared")
}
