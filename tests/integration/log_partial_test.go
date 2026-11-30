package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A change that fails part way still writes the record of what it changed
// (review note 3 of PR 12). Each case breaks a file the command reads after
// its first write: a directory where a JSON file should be.

func taskIDOf(t *testing.T, project, name string) string {
	t.Helper()
	var item struct {
		ID string `json:"id"`
	}
	out := run(t, "task", "show", name, "--project", project, "--json")
	if err := json.Unmarshal([]byte(out), &item); err != nil || item.ID == "" {
		t.Fatalf("show %s: %v\n%s", name, err, out)
	}
	return item.ID
}

func breakFile(t *testing.T, path string) {
	t.Helper()
	os.Remove(path)
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

func requirePartial(t *testing.T, rec journalRec) {
	t.Helper()
	if !strings.HasPrefix(rec.Why, "failed part way: ") {
		t.Fatalf("%s record why = %q, want the failure", rec.Type, rec.Why)
	}
}

func TestLogPartial_DeleteThatFailsAfterRemovingTheFile(t *testing.T) {
	registry := logSetup(t)
	run(t, "task", "new", "a", "--project", "p", "--content", "x")
	w := &journalWatch{t: t, registry: registry, project: "p"}
	w.next("task.created")
	breakFile(t, filepath.Join(registry, "task", "p", "assignments.json"))

	if _, err := runE(t, "task", "delete", "a", "--project", "p", "--force"); err == nil {
		t.Fatal("delete should fail on the broken assignments file")
	}
	if fileExists(filepath.Join(registry, "task", "p", "a.md")) {
		t.Fatal("the task file should be gone (the failure comes after it)")
	}
	rec := w.next("task.deleted")[0]
	requireChange(t, rec, "a", "status", "pending", nil)
	requirePartial(t, rec)
}

func TestLogPartial_TakeoverWhoseCommentFails(t *testing.T) {
	registry := logSetup(t)
	run(t, "task", "new", "a", "--project", "p", "--content", "x")
	if _, err := claim(t, "agent-1"); err != nil {
		t.Fatal(err)
	}
	ageClaims(t, registry, 3*time.Hour)
	w := &journalWatch{t: t, registry: registry, project: "p"}
	w.next("task.created", "task.claimed")
	breakFile(t, filepath.Join(registry, "task", "p", "comments", taskIDOf(t, "p", "a")+".json"))

	if _, err := claim(t, "agent-2"); err == nil {
		t.Fatal("the takeover should fail on the broken comments file")
	}
	rec := w.next("task.claimed")[0]
	requireChange(t, rec, "a", "workflow_id", "agent-1", "agent-2")
	requirePartial(t, rec)
}

func TestLogPartial_ReplaceThatFailsAfterSavingTheTasks(t *testing.T) {
	registry := logSetup(t)
	run(t, "task", "new", "a", "--project", "p", "--content", "x")
	run(t, "task", "new", "b", "--project", "p", "--content", "y")
	w := &journalWatch{t: t, registry: registry, project: "p"}
	w.next("task.created", "task.created")
	breakFile(t, filepath.Join(registry, "task", "p", "assignments.json"))

	if _, err := runE(t, "task", "replace", "a", "--by", "b", "--project", "p"); err == nil {
		t.Fatal("replace should fail on the broken assignments file")
	}
	recs := w.next("task.replaced", "task.replaced")
	byTask := map[string]journalRec{}
	for _, r := range recs {
		requirePartial(t, r)
		byTask[r.Task] = r
	}
	requireChange(t, byTask["a"], "a", "status", "pending", "completed")
	requireChange(t, byTask["b"], "b", "replaces", []string{}, []string{"a"})
}

func TestLogPartial_NothingChangedNoRecord(t *testing.T) {
	registry := logSetup(t)
	run(t, "task", "new", "a", "--project", "p", "--content", "x")
	w := &journalWatch{t: t, registry: registry, project: "p"}
	w.next("task.created")
	breakFile(t, filepath.Join(registry, "task", "p", "assignments.json"))
	// Unassign fails on its first read: nothing changed, nothing recorded.
	if _, err := runE(t, "task", "unassign", "a", "--project", "p"); err == nil {
		t.Fatal("unassign should fail")
	}
	w.next()
}
