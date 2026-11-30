package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"agmd/cmd"
	"agmd/pkg/registry"
)

type commentItem struct {
	Author    string `json:"author"`
	Body      string `json:"body"`
	CreatedAt string `json:"created_at"`
}

func showComments(t *testing.T, project, task string) []commentItem {
	t.Helper()
	out, err := runE(t, "task", "show", task, "--project", project, "--json")
	if err != nil {
		t.Fatalf("task show: %v", err)
	}
	var item struct {
		Comments []commentItem `json:"comments"`
	}
	if err := json.Unmarshal([]byte(out), &item); err != nil {
		t.Fatalf("decode show: %v\n%s", err, out)
	}
	return item.Comments
}

func TestTaskComment_AddAndShow(t *testing.T) {
	setup(t)
	chdir(t)
	run(t, "task", "new", "a", "--project", "p", "--content", "work")

	run(t, "task", "comment", "a", "started the schema", "--author", "agent-1", "--project", "p")
	t.Setenv("AGMD_AUTHOR", "agent-2")
	run(t, "task", "comment", "a", "--content", "reviewed", "--project", "p")

	comments := showComments(t, "p", "a")
	if len(comments) != 2 {
		t.Fatalf("got %d comments, want 2: %+v", len(comments), comments)
	}
	if comments[0].Author != "agent-1" || comments[0].Body != "started the schema" {
		t.Errorf("first comment = %+v", comments[0])
	}
	if comments[1].Author != "agent-2" || comments[1].CreatedAt == "" {
		t.Errorf("second comment = %+v", comments[1])
	}

	out := run(t, "task", "show", "a", "--project", "p")
	if !strings.Contains(out, "started the schema") || !strings.Contains(out, "comments (2)") {
		t.Errorf("text show is missing comments:\n%s", out)
	}
}

func TestTaskComment_EmptyBodyRejected(t *testing.T) {
	setup(t)
	chdir(t)
	run(t, "task", "new", "a", "--project", "p", "--content", "work")

	_, err := runE(t, "task", "comment", "a", "   ", "--project", "p")
	if err == nil || !strings.Contains(err.Error(), "empty") {
		t.Errorf("expected empty-body error, got %v", err)
	}
}

func TestTaskComment_DeletedWithTask(t *testing.T) {
	registryPath := setup(t)
	chdir(t)
	run(t, "task", "new", "a", "--project", "p", "--content", "work")
	run(t, "task", "comment", "a", "note", "--project", "p")

	commentsDir := filepath.Join(registryPath, "task", "p", "comments")
	run(t, "task", "delete", "a", "--project", "p", "--force")
	entries, _ := filepath.Glob(filepath.Join(commentsDir, "*.json"))
	if len(entries) != 0 {
		t.Errorf("comments left behind after delete: %v", entries)
	}
}

func TestTaskComment_ParallelCommentsAreNotLost(t *testing.T) {
	setup(t)
	chdir(t)
	run(t, "task", "new", "a", "--project", "p", "--content", "work")

	const n = 12
	results := runParallel(t, n, func(i int) []string {
		return []string{"task", "comment", "a", fmt.Sprintf("note %d", i), "--author", fmt.Sprintf("agent-%d", i), "--project", "p"}
	})
	for i, r := range results {
		if r.err != nil {
			t.Fatalf("comment %d failed: %v", i, r.err)
		}
	}
	if got := len(showComments(t, "p", "a")); got != n {
		t.Errorf("got %d comments, want %d (lost update)", got, n)
	}
}

func TestTaskWeb_CommentEndpoint(t *testing.T) {
	setup(t)
	chdir(t)
	run(t, "task", "new", "a", "--project", "proj-a", "--content", "work")

	reg, err := registry.New()
	if err != nil {
		t.Fatalf("registry.New: %v", err)
	}
	srv := httptest.NewServer(cmd.NewTaskWebHandler(reg, "proj-a"))
	defer srv.Close()

	status, data := webPost(t, srv.URL+"/api/tasks/proj-a/a/comments", map[string]interface{}{"body": "from the board"})
	if status != http.StatusOK {
		t.Fatalf("POST comment = %d, body=%s", status, data)
	}
	var item struct {
		Comments []commentItem `json:"comments"`
	}
	if err := json.Unmarshal(data, &item); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(item.Comments) != 1 || item.Comments[0].Author != "user" {
		t.Errorf("response comments = %+v", item.Comments)
	}

	status, _ = webPost(t, srv.URL+"/api/tasks/proj-a/a/comments", map[string]interface{}{"body": ""})
	if status != http.StatusBadRequest {
		t.Errorf("empty comment status = %d, want 400", status)
	}

	if got := showComments(t, "proj-a", "a"); len(got) != 1 || got[0].Body != "from the board" {
		t.Errorf("CLI sees comments %+v", got)
	}
}

func TestTaskComment_CompletedTaskWarnsByDefault(t *testing.T) {
	registry := setup(t)
	chdir(t)
	t.Setenv("AGMD_COMPLETED_COMMENT", "")
	run(t, "task", "new", "a", "--project", "p", "--content", "work")
	run(t, "task", "status", "a", "completed", "--project", "p")

	out, err := runE(t, "task", "comment", "a", "Merged: abc", "--project", "p")
	if err != nil {
		t.Fatalf("comment on completed task failed: %v", err)
	}
	if !strings.Contains(out, "warning: task 'a' is completed") || !strings.Contains(out, "agmd task reopen a") {
		t.Errorf("warning does not name the way:\n%s", out)
	}
	if n := len(showComments(t, "p", "a")); n != 1 {
		t.Errorf("got %d comments, want 1", n)
	}
	recs := journal(t, registry, "p")
	if last := recs[len(recs)-1]; last.Type != "task.commented" || last.Data["task_completed"] != true {
		t.Errorf("journal record = %+v", last)
	}

	run(t, "task", "new", "b", "--project", "p", "--content", "work")
	out, _ = runE(t, "task", "comment", "b", "note", "--project", "p")
	if strings.Contains(out, "warning") {
		t.Errorf("open task got a warning:\n%s", out)
	}
	recs = journal(t, registry, "p")
	if last := recs[len(recs)-1]; last.Type != "task.commented" || last.Data["task_completed"] != nil {
		t.Errorf("journal record of an open task = %+v", last)
	}
}

func TestTaskComment_CompletedTaskRefusedWhenOptedIn(t *testing.T) {
	registry := setup(t)
	chdir(t)
	t.Setenv("AGMD_COMPLETED_COMMENT", "refuse")
	run(t, "task", "new", "a", "--project", "p", "--content", "work")
	run(t, "task", "status", "a", "completed", "--project", "p")
	before := len(journal(t, registry, "p"))

	_, err := runE(t, "task", "comment", "a", "Merged: abc", "--project", "p")
	requireCode(t, err, "completed", 4)
	if msg := err.Error(); !strings.Contains(msg, "completed: reopen it or file a new task") || !strings.Contains(msg, "agmd task reopen a") {
		t.Errorf("refusal does not name the way: %s", msg)
	}
	if n := len(showComments(t, "p", "a")); n != 0 {
		t.Errorf("got %d comments after the refusal, want 0", n)
	}
	if n := len(journal(t, registry, "p")); n != before {
		t.Errorf("a refused comment was journaled")
	}

	out, err := runE(t, "task", "comment", "a", "Merged: abc", "--project", "p", "--force")
	if err != nil {
		t.Fatalf("--force comment on completed task failed: %v", err)
	}
	if strings.Contains(out, "warning") {
		t.Errorf("--force still warns:\n%s", out)
	}
	if n := len(showComments(t, "p", "a")); n != 1 {
		t.Errorf("got %d comments after --force, want 1", n)
	}
	if recs := journal(t, registry, "p"); len(recs) != before+1 || recs[before].Type != "task.commented" {
		t.Errorf("forced comment not journaled: %+v", recs[before:])
	}

	run(t, "task", "new", "b", "--project", "p", "--content", "work")
	if _, err := runE(t, "task", "comment", "b", "note", "--project", "p"); err != nil {
		t.Errorf("comment on an open task failed: %v", err)
	}
}

// Review note 5 of PR 12: the web board's comment honours the same guard.
func TestTaskComment_WebRefusesOnCompletedTaskWhenSet(t *testing.T) {
	registry := setup(t)
	chdir(t)
	run(t, "task", "new", "a", "--project", "proj-a", "--content", "work")
	run(t, "task", "status", "a", "completed", "--project", "proj-a")
	srv := boardServer(t)
	url := srv.URL + "/api/tasks/proj-a/a/comments"

	t.Setenv("AGMD_COMPLETED_COMMENT", "refuse")
	before := len(journal(t, registry, "proj-a"))
	status, data := webPost(t, url, map[string]interface{}{"body": "late"})
	if status != http.StatusConflict || !strings.Contains(string(data), "completed: reopen it") {
		t.Fatalf("POST on a completed task = %d %s, want 409 and the way out", status, data)
	}
	if n := len(showComments(t, "proj-a", "a")); n != 0 {
		t.Fatalf("%d comments after the refusal", n)
	}
	if n := len(journal(t, registry, "proj-a")); n != before {
		t.Fatalf("the refusal wrote %d records", n-before)
	}
	if status, data := webPost(t, url, map[string]interface{}{"body": "anyway", "force": true}); status != http.StatusOK {
		t.Fatalf("forced POST = %d %s", status, data)
	}

	t.Setenv("AGMD_COMPLETED_COMMENT", "")
	if status, data := webPost(t, url, map[string]interface{}{"body": "default"}); status != http.StatusOK {
		t.Fatalf("POST with the default = %d %s", status, data)
	}
	if n := len(showComments(t, "proj-a", "a")); n != 2 {
		t.Fatalf("%d comments, want 2", n)
	}
}
