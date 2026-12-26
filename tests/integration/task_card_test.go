package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type cardJSON struct {
	Name     string   `json:"name"`
	Human    bool     `json:"human"`
	Card     bool     `json:"card"`
	Parent   string   `json:"parent"`
	Due      string   `json:"due"`
	Labels   []string `json:"labels"`
	Order    *int     `json:"order"`
	DayOrder *int     `json:"day_order"`
}

// refused runs a command that must fail with the given exit status.
func refused(t *testing.T, code int, args ...string) {
	t.Helper()
	out, err := runE(t, args...)
	coded, ok := err.(interface{ ExitStatus() int })
	if !ok || coded.ExitStatus() != code {
		t.Fatalf("agmd %v: want exit %d, got %v\n%s", args, code, err, out)
	}
}

func showCard(t *testing.T, name string) cardJSON {
	t.Helper()
	var c cardJSON
	out := mustRun(t, "task", "show", name, "--project", "p", "--json")
	if err := json.Unmarshal([]byte(out), &c); err != nil {
		t.Fatalf("show is not JSON: %v\n%s", err, out)
	}
	return c
}

func num(n int) *int { return &n }

// fullCard creates parent "site" and card "colours" with every field set.
func fullCard(t *testing.T) cardJSON {
	t.Helper()
	mustRun(t, "task", "new", "site", "--project", "p", "--content", "x", "--human", "--card")
	mustRun(t, "task", "new", "colours", "--project", "p", "--content", "x", "--human", "--card",
		"--parent", "p/site", "--due", "2027-01-15", "--labels", "design, web,design", "--order", "0", "--day-order", "-3")
	return cardJSON{Name: "colours", Human: true, Card: true, Parent: "site", Due: "2027-01-15",
		Labels: []string{"design", "web"}, Order: num(0), DayOrder: num(-3)}
}

func TestTaskCard_SetChangeAndClearEachField(t *testing.T) {
	registry := setup(t)
	chdir(t)
	want := fullCard(t)
	if got := showCard(t, "colours"); !reflect.DeepEqual(got, want) {
		t.Fatalf("after new: %+v", got)
	}
	text := mustRun(t, "task", "show", "colours", "--project", "p")
	for _, line := range []string{"card: true", "parent: site", "due: 2027-01-15", "labels: design, web", "order: 0", "day_order: -3"} {
		if !strings.Contains(text, line) {
			t.Errorf("show lacks %q", line)
		}
	}

	mustRun(t, "task", "new", "shop", "--project", "p", "--content", "x")
	update := func(args ...string) {
		t.Helper()
		mustRun(t, append([]string{"task", "update", "colours", "--project", "p"}, args...)...)
		if got := showCard(t, "colours"); !reflect.DeepEqual(got, want) {
			t.Fatalf("after %v: %+v", args, got)
		}
	}
	want.Parent = "shop"
	update("--parent", "shop")
	want.Due = "2028-02-29"
	update("--due", "2028-02-29")
	want.Labels = []string{"later"}
	update("--labels", "later")
	want.Order = num(7)
	update("--order", "7")
	want.DayOrder = num(0)
	update("--day-order", "0")
	want.Parent = ""
	update("--parent", "")
	want.Due = ""
	update("--due", "")
	want.Labels = nil
	update("--labels", "")
	want.Order = nil
	update("--order", "")
	want.DayOrder = nil
	update("--day-order", "")
	want.Card = false
	update("--card=false")

	file := readFile(t, filepath.Join(registry, "task", "p", "colours.md"))
	for _, key := range []string{"card:", "parent:", "due:", "labels:", "order:"} {
		if strings.Contains(file, key) {
			t.Errorf("cleared field %s is still in the file:\n%s", key, file)
		}
	}
}

func TestTaskCard_Refusals(t *testing.T) {
	registry := setup(t)
	chdir(t)
	want := fullCard(t)
	mustRun(t, "task", "new", "agent", "--project", "p", "--content", "x")
	mustRun(t, "task", "new", "elsewhere", "--project", "q", "--content", "x")

	refused(t, 2, "task", "new", "bad", "--project", "p", "--content", "x", "--card")
	refused(t, 2, "task", "update", "agent", "--project", "p", "--card")
	refused(t, 2, "task", "update", "colours", "--project", "p", "--human=false")
	for _, due := range []string{"2027-02-30", "15.01.2027", "2027-1-5", "tomorrow"} {
		refused(t, 2, "task", "update", "colours", "--project", "p", "--due", due)
		refused(t, 2, "task", "new", "bad", "--project", "p", "--content", "x", "--due", due)
	}
	refused(t, 2, "task", "update", "colours", "--project", "p", "--order", "first")
	refused(t, 2, "task", "update", "colours", "--project", "p", "--day-order", "1.5")
	refused(t, 2, "task", "list", "--project", "p", "--card", "--no-card")

	refused(t, 3, "task", "update", "colours", "--project", "p", "--parent", "missing")
	refused(t, 3, "task", "update", "colours", "--project", "p", "--parent", "elsewhere")
	if _, err := runE(t, "task", "update", "colours", "--project", "p", "--parent", "q/elsewhere"); err == nil {
		t.Error("a parent in another project was accepted")
	}
	refused(t, 2, "task", "update", "site", "--project", "p", "--parent", "site")
	refused(t, 6, "task", "update", "site", "--project", "p", "--parent", "colours")
	mustRun(t, "task", "update", "agent", "--project", "p", "--parent", "colours")
	refused(t, 6, "task", "update", "site", "--project", "p", "--parent", "agent")

	if got := showCard(t, "colours"); !reflect.DeepEqual(got, want) {
		t.Errorf("a refused update changed the task: %+v", got)
	}
	if strings.Contains(run(t, "task", "list", "--project", "p", "--all", "--json"), `"bad"`) {
		t.Error("a refused new created the task")
	}

	// A parent deleted by an older agmd stays named on its child; re-creating
	// it below that child would close a cycle.
	if err := os.Remove(filepath.Join(registry, "task", "p", "site.md")); err != nil {
		t.Fatal(err)
	}
	mustRun(t, "task", "update", "colours", "--project", "p", "--order", "4")
	refused(t, 6, "task", "new", "site", "--project", "p", "--content", "x", "--parent", "agent")
}

func TestTaskCard_FieldsSurviveOtherChanges(t *testing.T) {
	setup(t)
	chdir(t)
	want := fullCard(t)
	mustRun(t, "task", "new", "dep", "--project", "p", "--content", "x")
	for _, args := range [][]string{
		{"update", "colours", "--subject", "Colours", "--content", "new text", "-p", "1"},
		{"status", "colours", "in_progress"},
		{"comment", "colours", "a note"},
		{"dep", "add", "colours", "dep"},
		{"dep", "remove", "colours", "dep"},
		{"status", "colours", "completed"},
		{"reopen", "colours"},
		{"replace", "dep", "--by", "colours"},
	} {
		mustRun(t, append(append([]string{"task"}, args...), "--project", "p")...)
		if got := showCard(t, "colours"); !reflect.DeepEqual(got, want) {
			t.Fatalf("after %v: %+v", args, got)
		}
	}
}

func TestTaskCard_ListFiltersAndNextSkipsCards(t *testing.T) {
	registry := setup(t)
	chdir(t)
	fullCard(t)
	mustRun(t, "task", "new", "merge", "--project", "p", "--content", "x", "--human")
	names := func(args ...string) string {
		t.Helper()
		var list struct {
			Tasks []cardJSON `json:"tasks"`
		}
		out := mustRun(t, append([]string{"task", "list", "--project", "p", "--json"}, args...)...)
		if err := json.Unmarshal([]byte(out), &list); err != nil {
			t.Fatalf("list is not JSON: %v\n%s", err, out)
		}
		var got []string
		for _, task := range list.Tasks {
			got = append(got, task.Name)
			if task.Name == "colours" && (task.Due != "2027-01-15" || task.Parent != "site" || task.Order == nil || *task.Order != 0) {
				t.Errorf("list lacks the fields: %+v", task)
			}
		}
		return strings.Join(got, " ")
	}
	if got := names("--card"); got != "colours site" {
		t.Errorf("list --card = %q", got)
	}
	if got := names("--no-card"); got != "merge" {
		t.Errorf("list --no-card = %q", got)
	}

	// Edited by hand without human: still never handed out.
	writeFile(t, filepath.Join(registry, "task", "p", "hand.md"),
		"---\nsubject: Hand\nstatus: pending\npriority: 0\ndepends_on: []\ncard: true\ndue: 2027-01-15\n---\n\nx\n")
	if got := showCard(t, "hand"); !got.Human || got.Due != "2027-01-15" {
		t.Errorf("hand-made card = %+v", got)
	}
	refused(t, 3, "task", "next", "--project", "p", "--claim", "--workflow-id", "w")
	refused(t, 6, "task", "assign", "hand", "--project", "p", "--workflow-id", "w")
}

func TestTaskCard_TaskWithoutFieldsIsWrittenAsBefore(t *testing.T) {
	registry := setup(t)
	chdir(t)
	mustRun(t, "task", "new", "seed", "--project", "p", "--content", "x")
	path := filepath.Join(registry, "task", "p", "plain.md")
	writeFile(t, path, "---\nsubject: Plain\nstatus: pending\npriority: 1\ndepends_on: []\n---\n\ntext\n")
	if got := showCard(t, "plain"); !reflect.DeepEqual(got, cardJSON{Name: "plain"}) {
		t.Errorf("plain task = %+v", got)
	}
	mustRun(t, "task", "status", "plain", "in_progress", "--project", "p")
	var keys []string
	for _, line := range strings.Split(strings.SplitN(readFile(t, path), "\n---", 2)[0], "\n")[1:] {
		keys = append(keys, strings.SplitN(line, ":", 2)[0])
	}
	if got := strings.Join(keys, " "); got != "id subject status priority depends_on updated_at" {
		t.Errorf("front matter keys = %q", got)
	}
}

func TestTaskCard_MoveRefusesParentAndChildren(t *testing.T) {
	setup(t)
	chdir(t)
	want := fullCard(t)
	mustRun(t, "task", "new", "seed", "--project", "q", "--content", "x")
	refused(t, 6, "task", "move", "colours", "--project", "p", "--to-project", "q")
	refused(t, 6, "task", "move", "site", "--project", "p", "--to-project", "q")
	mustRun(t, "task", "update", "colours", "--project", "p", "--parent", "")
	mustRun(t, "task", "move", "colours", "--project", "p", "--to-project", "q")
	var got cardJSON
	if err := json.Unmarshal([]byte(mustRun(t, "task", "show", "q/colours", "--json")), &got); err != nil {
		t.Fatal(err)
	}
	want.Parent = ""
	if !reflect.DeepEqual(got, want) {
		t.Errorf("after move: %+v", got)
	}
}

func TestTaskCard_JournalRecordsTheFields(t *testing.T) {
	registry := setup(t)
	chdir(t)
	fullCard(t)
	mustRun(t, "task", "update", "colours", "--project", "p", "--due", "2027-01-16", "--order", "")
	recs := journal(t, registry, "p")
	last := recs[len(recs)-1]
	requireChange(t, last, "colours", "due", "2027-01-15", "2027-01-16")
	requireChange(t, last, "colours", "order", 0, nil)
	mustRun(t, "task", "update", "colours", "--project", "p", "--due", "2027-01-16")
	if n := len(journal(t, registry, "p")); n != len(recs) {
		t.Errorf("an update that changed nothing wrote a record (%d, was %d)", n, len(recs))
	}
}

// Two opposite parents set at once: the check and the write share the lock,
// so exactly one of each pair wins.
func TestTaskConcurrency_OppositeParentsNeverFormACycle(t *testing.T) {
	setup(t)
	chdir(t)
	for round := 0; round < 5; round++ {
		mustRun(t, "task", "new", "a", "--project", "p", "--content", "x")
		mustRun(t, "task", "new", "b", "--project", "p", "--content", "x")
		pair := [][2]string{{"a", "b"}, {"b", "a"}}
		won := 0
		for _, r := range runParallel(t, 2, func(i int) []string {
			return []string{"task", "update", pair[i][0], "--project", "p", "--parent", pair[i][1]}
		}) {
			if r.err == nil {
				won++
			}
		}
		if won != 1 {
			t.Fatalf("round %d: %d of 2 opposite parents were accepted, want 1", round, won)
		}
		mustRun(t, "task", "update", "a", "--project", "p", "--parent", "")
		mustRun(t, "task", "update", "b", "--project", "p", "--parent", "")
		mustRun(t, "task", "delete", "a", "--project", "p", "--force")
		mustRun(t, "task", "delete", "b", "--project", "p", "--force")
	}
}
