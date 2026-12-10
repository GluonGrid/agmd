package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// agmd note new and append link the project's tasks their text names (the
// same rule as the Agents app's notes service): a kebab name in the prose, any
// name as code; never in a code block, a path, a file name or a link's address.
func TestNoteNewAndAppendLinkTheTasksTheyName(t *testing.T) {
	reg := setup(t)
	chdir(t)
	board := filepath.Join(reg, "task", "demo-app")
	if err := os.MkdirAll(board, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"login-a11y", "steady-list", "notes", "cache-headers", "old-one"} {
		writeFile(t, filepath.Join(board, n+".md"), "---\nstatus: pending\n---\n")
	}
	tasksOf := func(slug string) string {
		for _, line := range strings.Split(readFile(t, filepath.Join(reg, "note", "demo-app", slug+".md")), "\n") {
			if strings.HasPrefix(line, "tasks: ") {
				return strings.TrimPrefix(line, "tasks: ")
			}
		}
		return ""
	}

	if out, err := runE(t, "note", "new", "--title", "Plan", "--project", "demo-app", "--tasks", "cache-headers",
		"Group: steady-list + login-a11y. The notes go on, login-a11y-2 is no task."); err != nil || strings.TrimSpace(out) != "plan" {
		t.Fatalf("new: %v %q", err, out)
	}
	if got := tasksOf("plan"); got != "cache-headers, steady-list, login-a11y" {
		t.Fatalf("new: tasks %q", got)
	}

	text := "Then `notes` and login-a11y again.\n```\nold-one\n```\njobs/old-one old-one.md [x](old-one) https://h/old-one"
	if _, err := runE(t, "note", "append", "plan", "--project", "demo-app", text); err != nil {
		t.Fatal(err)
	}
	if got := tasksOf("plan"); got != "cache-headers, steady-list, login-a11y, notes" {
		t.Fatalf("append: tasks %q", got)
	}

	// nothing named: no tasks line; a project without a board names nothing
	runE(t, "note", "new", "--title", "Quiet", "--project", "demo-app", "nothing here")
	if got := tasksOf("quiet"); got != "" {
		t.Fatalf("quiet: tasks %q", got)
	}
}
