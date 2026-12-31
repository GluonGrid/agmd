package integration

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// taskState is what a dependency on a deleted task may change.
type taskState struct {
	Computed  string   `json:"computed_status"`
	DependsOn []string `json:"depends_on"`
	Pending   []string `json:"pending_dependencies"`
}

func showState(t *testing.T, name string) taskState {
	t.Helper()
	var s taskState
	if err := json.Unmarshal([]byte(mustRun(t, "task", "show", name, "--project", "p", "--json")), &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func newTask(t *testing.T, name string, flags ...string) {
	t.Helper()
	mustRun(t, append([]string{"task", "new", name, "--project", "p", "--content", "x"}, flags...)...)
}

func TestTaskDep_DeletedDependencyDoesNotBlock(t *testing.T) {
	setup(t)
	chdir(t)
	newTask(t, "gone")
	newTask(t, "open", "-p", "4", "--human")
	newTask(t, "waits", "--depends-on", "gone")
	newTask(t, "still", "--depends-on", "gone,open")
	mustRun(t, "task", "delete", "gone", "--project", "p", "--force")

	if s := showState(t, "waits"); s.Computed != "ready" || len(s.Pending) != 0 {
		t.Errorf("waits = %+v, want ready", s)
	}
	if s := showState(t, "still"); s.Computed != "blocked" || !reflect.DeepEqual(s.Pending, []string{"open"}) {
		t.Errorf("still = %+v, want blocked by open only", s)
	}
	out := mustRun(t, "task", "next", "--claim", "--workflow-id", "w", "--project", "p", "--json")
	if !strings.Contains(out, `"waits"`) {
		t.Errorf("next did not hand out the task: %s", out)
	}
}

// Only a dependency that is really gone stops blocking: a file that cannot
// be read and a reference by id still count.
func TestTaskDep_UnreadableAndIDDependenciesStillBlock(t *testing.T) {
	registry := setup(t)
	chdir(t)
	newTask(t, "dep")
	newTask(t, "waits", "--depends-on", "dep")
	dir := filepath.Join(registry, "task", "p")
	var dep struct{ ID string }
	if err := json.Unmarshal([]byte(mustRun(t, "task", "show", "dep", "--project", "p", "--json")), &dep); err != nil {
		t.Fatal(err)
	}
	byID := "---\nsubject: By id\nstatus: pending\npriority: 2\ndepends_on:\n  - " + dep.ID + "\n---\n"
	if err := os.WriteFile(filepath.Join(dir, "by-id.md"), []byte(byID), 0o644); err != nil {
		t.Fatal(err)
	}
	if s := showState(t, "by-id"); s.Computed != "blocked" {
		t.Errorf("by-id = %+v, want blocked", s)
	}
	mustRun(t, "task", "dep", "remove", "by-id", "dep", "--project", "p")
	if s := showState(t, "by-id"); len(s.DependsOn) != 0 {
		t.Errorf("by-id after remove = %+v", s)
	}

	if err := os.WriteFile(filepath.Join(dir, "dep.md"), []byte("---\nstatus: [broken\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if s := showState(t, "waits"); s.Computed != "blocked" || !reflect.DeepEqual(s.Pending, []string{"dep"}) {
		t.Errorf("waits = %+v, want blocked by the unreadable dep", s)
	}
}

func TestTaskDep_RemoveDanglingDependency(t *testing.T) {
	registry := setup(t)
	chdir(t)
	newTask(t, "gone")
	newTask(t, "gone-too")
	newTask(t, "a", "--depends-on", "gone,gone-too")
	mustRun(t, "task", "delete", "gone", "--project", "p", "--force")
	mustRun(t, "task", "delete", "gone-too", "--project", "p", "--force")

	refused(t, 3, "task", "dep", "remove", "a", "never-there", "--project", "p")
	refused(t, 3, "task", "dep", "add", "a", "never-there", "--project", "p")
	mustRun(t, "task", "dep", "remove", "a", "gone", "--project", "p")
	if s := showState(t, "a"); !reflect.DeepEqual(s.DependsOn, []string{"gone-too"}) {
		t.Errorf("a depends_on = %v, want [gone-too]", s.DependsOn)
	}
	recs := journal(t, registry, "p")
	if last := recs[len(recs)-1]; last.Type != "task.dep" || last.Task != "a" {
		t.Errorf("last record = %+v, want task.dep of a", last)
	}
	mustRun(t, "task", "unblock", "a", "p/gone-too", "--project", "p")
	if s := showState(t, "a"); len(s.DependsOn) != 0 {
		t.Errorf("a depends_on = %v, want none", s.DependsOn)
	}
}

// The board sends the whole new list: the other dangling names in it must
// not refuse the change, a new unknown name must.
func TestTaskWeb_EditsDependenciesNextToADanglingOne(t *testing.T) {
	setup(t)
	chdir(t)
	newTask(t, "gone")
	newTask(t, "gone-too")
	newTask(t, "a", "--depends-on", "gone,gone-too")
	mustRun(t, "task", "delete", "gone", "--project", "p", "--force")
	mustRun(t, "task", "delete", "gone-too", "--project", "p", "--force")
	url := boardServer(t).URL + "/api/tasks/p/a"

	if status, data := webDo(t, "PATCH", url, map[string]any{"depends_on": []string{"gone-too"}}, nil); status != http.StatusOK {
		t.Fatalf("patch = %d %s", status, data)
	}
	if status, _ := webDo(t, "PATCH", url, map[string]any{"depends_on": []string{"gone-too", "gone"}}, nil); status != http.StatusNotFound {
		t.Errorf("adding an unknown dependency = %d, want 404", status)
	}
	if s := showState(t, "a"); !reflect.DeepEqual(s.DependsOn, []string{"gone-too"}) {
		t.Errorf("a depends_on = %v, want [gone-too]", s.DependsOn)
	}
}

func TestTaskDelete_RefusesAParentWithChildren(t *testing.T) {
	registry := setup(t)
	chdir(t)
	newTask(t, "site")
	newTask(t, "colours", "--parent", "site")
	before := len(journal(t, registry, "p"))
	refused(t, 6, "task", "delete", "site", "--project", "p", "--force")
	if status, data := webDo(t, "DELETE", boardServer(t).URL+"/api/tasks/p/site", nil, nil); status != http.StatusConflict || !strings.Contains(string(data), "colours") {
		t.Errorf("board delete = %d %s, want 409 naming the child", status, data)
	}
	if n := len(journal(t, registry, "p")); n != before {
		t.Errorf("a refused delete wrote %d records", n-before)
	}
	if got := showCard(t, "colours").Parent; got != "site" {
		t.Errorf("parent = %q, want site", got)
	}
	mustRun(t, "task", "update", "colours", "--project", "p", "--parent", "")
	mustRun(t, "task", "delete", "site", "--project", "p", "--force")
}

// clean takes a whole completed tree, whatever the order of the names, and
// keeps a completed parent that still has an open child.
func TestTaskClean_KeepsAParentWithOpenChildren(t *testing.T) {
	registry := setup(t)
	chdir(t)
	newTask(t, "a-done")
	newTask(t, "b-done", "--parent", "a-done")
	newTask(t, "c-done", "--parent", "b-done")
	newTask(t, "kept")
	newTask(t, "open", "--parent", "kept")
	for _, name := range []string{"a-done", "b-done", "c-done", "kept"} {
		mustRun(t, "task", "status", name, "completed", "--project", "p")
	}
	out := mustRun(t, "task", "clean", "--project", "p", "--force", "--json")
	if !strings.Contains(out, `"deleted":3`) || !strings.Contains(out, `"kept":["kept"]`) {
		t.Errorf("clean = %s, want 3 deleted and kept named", out)
	}
	for name, want := range map[string]bool{"a-done": false, "b-done": false, "c-done": false, "kept": true, "open": true} {
		if got := fileExists(filepath.Join(registry, "task", "p", name+".md")); got != want {
			t.Errorf("%s exists = %v, want %v", name, got, want)
		}
	}
	if out := mustRun(t, "task", "clean", "--project", "p", "--force"); !strings.Contains(out, "Kept kept") {
		t.Errorf("clean does not say what it kept: %s", out)
	}
}

func TestTaskParent_RefusesAFourthLevel(t *testing.T) {
	setup(t)
	chdir(t)
	newTask(t, "one")
	newTask(t, "two", "--parent", "one")
	newTask(t, "three", "--parent", "two")
	refused(t, 6, "task", "new", "four", "--project", "p", "--content", "x", "--parent", "three")
	newTask(t, "four")
	refused(t, 6, "task", "update", "four", "--project", "p", "--parent", "three")

	// A task moves with everything below it.
	newTask(t, "top")
	refused(t, 6, "task", "update", "one", "--project", "p", "--parent", "top")
	mustRun(t, "task", "update", "two", "--project", "p", "--parent", "top")
	newTask(t, "low", "--parent", "four")
	refused(t, 6, "task", "update", "four", "--project", "p", "--parent", "two")
	mustRun(t, "task", "update", "four", "--project", "p", "--parent", "top")
	if got := showCard(t, "one").Parent; got != "" {
		t.Errorf("a refused parent was written: %q", got)
	}
}

// Two changes that are each fine alone but not together: the check and the
// write share the lock, so exactly one wins.
func TestTaskConcurrency_ParentsNeverFormAFourthLevel(t *testing.T) {
	setup(t)
	chdir(t)
	newTask(t, "a")
	newTask(t, "b", "--parent", "a")
	newTask(t, "c")
	newTask(t, "d")
	for round := 0; round < 5; round++ {
		// a>b>c and c>d would make a>b>c>d.
		pair := [][2]string{{"c", "b"}, {"d", "c"}}
		won := 0
		for _, r := range runParallel(t, 2, func(i int) []string {
			return []string{"task", "update", pair[i][0], "--project", "p", "--parent", pair[i][1]}
		}) {
			if r.err == nil {
				won++
			}
		}
		if won != 1 {
			t.Fatalf("round %d: %d of 2 parents were accepted, want 1", round, won)
		}
		mustRun(t, "task", "update", "c", "--project", "p", "--parent", "")
		mustRun(t, "task", "update", "d", "--project", "p", "--parent", "")
	}
}

// A delete and a new child at once: never a child without its parent.
func TestTaskConcurrency_DeleteNeverOrphansANewChild(t *testing.T) {
	registry := setup(t)
	chdir(t)
	for round := 0; round < 5; round++ {
		newTask(t, "site")
		results := runParallel(t, 2, func(i int) []string {
			if i == 0 {
				return []string{"task", "delete", "site", "--project", "p", "--force"}
			}
			return []string{"task", "new", "child", "--project", "p", "--content", "x", "--parent", "site"}
		})
		if (results[0].err == nil) == (results[1].err == nil) {
			t.Fatalf("round %d: delete err %v, new err %v, want exactly one to win", round, results[0].err, results[1].err)
		}
		for _, name := range []string{"child", "site"} {
			if fileExists(filepath.Join(registry, "task", "p", name+".md")) {
				mustRun(t, "task", "delete", name, "--project", "p", "--force")
			}
		}
	}
}
