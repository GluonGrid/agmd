package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeNoteFile(t *testing.T, reg, project, slug, title, tasks string) string {
	t.Helper()
	dir := filepath.Join(reg, "note", project)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, slug+".md")
	head := "---\ntitle: " + title + "\ncreated: 2026-01-01T00:00:00Z\nupdated: 2026-01-01T00:00:00Z\n"
	if tasks != "" {
		head += "tasks: " + tasks + "\n"
	}
	writeFile(t, p, head+"---\nSECRET-BODY\n")
	return p
}

func TestTaskShowAndNextListNotes(t *testing.T) {
	reg := setup(t)
	chdir(t)
	run(t, "task", "new", "alpha", "--project", "p1", "--content", "work")
	run(t, "task", "new", "beta", "--project", "p1", "--content", "work")
	same := writeNoteFile(t, reg, "p1", "design", "Design Notes", "alpha, other")
	cross := writeNoteFile(t, reg, "p2", "other-proj", "Cross", "p1/alpha")
	writeNoteFile(t, reg, "p2", "plain-other", "Plain other project", "alpha")
	writeNoteFile(t, reg, "p1", "unrelated", "Unrelated", "beta")
	if err := os.MkdirAll(filepath.Join(reg, "note", "p1", ".trash"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeNoteFile(t, reg, "p1/.trash", "gone", "Deleted", "alpha")

	out, err := runE(t, "task", "show", "alpha", "--project", "p1")
	if err != nil {
		t.Fatal(err)
	}
	t.Log(out)
	for _, want := range []string{"notes:", "Design Notes", same, "Cross", cross, "Read these notes before you start"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	for _, bad := range []string{"Plain other project", "Unrelated", "Deleted", "SECRET-BODY"} {
		if strings.Contains(out, bad) {
			t.Errorf("unexpected %q in:\n%s", bad, out)
		}
	}

	js, err := runE(t, "task", "show", "alpha", "--project", "p1", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var item struct {
		Notes []struct{ Title, Path string } `json:"notes"`
		Hint  string                         `json:"notes_hint"`
	}
	if err := json.Unmarshal([]byte(js), &item); err != nil {
		t.Fatal(err, js)
	}
	if len(item.Notes) != 2 || item.Hint == "" {
		t.Errorf("json notes: %s", js)
	}

	nx, err := runE(t, "task", "next", "--project", "p1")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(nx, "Alpha") && !strings.Contains(nx, "Design Notes") {
		t.Errorf("next lacks notes:\n%s", nx)
	}
	nj, _ := runE(t, "task", "next", "--project", "p1", "--json")
	if strings.Contains(nj, `"name": "alpha"`) && !strings.Contains(nj, `"notes"`) {
		t.Errorf("next json lacks notes:\n%s", nj)
	}

	b, _ := runE(t, "task", "show", "beta", "--project", "p1")
	if strings.Contains(b, "Design Notes") || !strings.Contains(b, "notes:") {
		t.Errorf("beta:\n%s", b)
	}
}

func TestTaskShowNoNotesFolder(t *testing.T) {
	setup(t)
	chdir(t)
	run(t, "task", "new", "solo", "--project", "p1", "--content", "work")
	out, err := runE(t, "task", "show", "solo", "--project", "p1")
	if err != nil || strings.Contains(out, "notes:") {
		t.Fatalf("%v\n%s", err, out)
	}
}
