package integration

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type goalJSON struct {
	Name    string `json:"name"`
	Project string `json:"project"`
	Title   string `json:"title"`
	Order   *int   `json:"order"`
	Day     string `json:"day"`
	Done    bool   `json:"done"`
	Counts  struct {
		Total     int `json:"total"`
		Completed int `json:"completed"`
	} `json:"counts"`
}

type itemJSON struct {
	Name    string `json:"name"`
	Subject string `json:"subject"`
	Feature string `json:"feature"`
	Goal    string `json:"goal"`
	Owner   string `json:"owner"`
	Day     string `json:"day"`
}

func decode[T any](t *testing.T, out string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	return v
}

// inP runs a command in project p that must succeed.
func inP(t *testing.T, args ...string) string {
	t.Helper()
	return mustRun(t, append(args, "--project", "p")...)
}

func goals(t *testing.T, args ...string) []goalJSON {
	t.Helper()
	out := inP(t, append([]string{"goal", "list", "--json"}, args...)...)
	return decode[struct{ Goals []goalJSON }](t, out).Goals
}

// goalOrder is the goal list as "name:order name:- ...".
func goalOrder(t *testing.T, args ...string) string {
	t.Helper()
	var out []string
	for _, g := range goals(t, args...) {
		place := "-"
		if g.Order != nil {
			place = fmt.Sprint(*g.Order)
		}
		out = append(out, g.Name+":"+place)
	}
	return strings.Join(out, " ")
}

func requireOrder(t *testing.T, want string, args ...string) {
	t.Helper()
	if got := goalOrder(t, args...); got != want {
		t.Fatalf("goals = %s\nwant    %s", got, want)
	}
}

func showItem(t *testing.T, name string) itemJSON {
	t.Helper()
	return decode[itemJSON](t, inP(t, "task", "show", name, "--json"))
}

func listItems(t *testing.T, args ...string) map[string]itemJSON {
	t.Helper()
	out := map[string]itemJSON{}
	for _, it := range decode[struct{ Tasks []itemJSON }](t, inP(t, append([]string{"task", "list", "--json"}, args...)...)).Tasks {
		out[it.Name] = it
	}
	return out
}

func fileTask(t *testing.T, name string, args ...string) {
	t.Helper()
	inP(t, append([]string{"task", "new", name, "--content", "Do " + name}, args...)...)
}

// oldTask writes a task file as agmd wrote it before goals.
func oldTask(t *testing.T, registry, name, fields, text string) string {
	t.Helper()
	path := filepath.Join(registry, "task", "p", name+".md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, "---\nstatus: pending\npriority: 2\n"+fields+"depends_on: []\n---\n\n"+text+"\n")
	return path
}

func TestOwner_FromHumanAndCard(t *testing.T) {
	setup(t)
	chdir(t)
	fileTask(t, "agents")
	fileTask(t, "step", "--human")
	fileTask(t, "mine", "--human", "--card")
	want := map[string]string{"agents": "agent", "step": "waits", "mine": "you"}
	check := func() {
		t.Helper()
		list, tree := listItems(t), listItems(t, "--tree")
		for name, owner := range want {
			if list[name].Owner != owner || tree[name].Owner != owner || showItem(t, name).Owner != owner {
				t.Errorf("%s: list %q, tree %q, show %q; want %q", name, list[name].Owner, tree[name].Owner, showItem(t, name).Owner, owner)
			}
			if text := inP(t, "task", "show", name); !strings.Contains(text, "owner: "+owner) {
				t.Errorf("show %s lacks the owner:\n%s", name, text)
			}
		}
	}
	check()
	// It follows the two flags; nothing of its own is stored.
	inP(t, "task", "update", "mine", "--card=false")
	inP(t, "task", "update", "step", "--human=false")
	want["mine"], want["step"] = "waits", "agent"
	check()
	if raw := inP(t, "task", "show", "mine", "--raw"); strings.Contains(raw, "owner") {
		t.Errorf("owner is stored:\n%s", raw)
	}
	next := decode[struct{ Task itemJSON }](t, inP(t, "task", "next", "--json")).Task
	if next.Owner != "agent" || next.Goal != "miscellaneous" {
		t.Errorf("next = %+v", next)
	}
}

func TestDay_SetChangeClearApartFromDue(t *testing.T) {
	registry := setup(t)
	chdir(t)
	fileTask(t, "plants", "--day", "2027-01-02", "--due", "2027-01-09")
	due := func() string { return showCard(t, "plants").Due }
	if it := showItem(t, "plants"); it.Day != "2027-01-02" || due() != "2027-01-09" {
		t.Fatalf("after new: %+v, due %s", it, due())
	}
	if text := inP(t, "task", "show", "plants"); !strings.Contains(text, "day: 2027-01-02") {
		t.Errorf("show lacks the day:\n%s", text)
	}
	inP(t, "task", "update", "plants", "--day", "2027-01-03")
	if it := listItems(t)["plants"]; it.Day != "2027-01-03" || due() != "2027-01-09" {
		t.Fatalf("after update: %+v, due %s", it, due())
	}
	recs := journal(t, registry, "p")
	requireChange(t, recs[len(recs)-1], "plants", "day", "2027-01-02", "2027-01-03")
	inP(t, "task", "update", "plants", "--day", "")
	if it := showItem(t, "plants"); it.Day != "" || due() != "2027-01-09" {
		t.Fatalf("after clearing: %+v, due %s", it, due())
	}
	if raw := inP(t, "task", "show", "plants", "--raw"); strings.Contains(raw, "day:") {
		t.Errorf("a cleared day is stored:\n%s", raw)
	}
	for _, bad := range []string{"tomorrow", "2027-02-30", "02.01.2027"} {
		refused(t, 2, "task", "update", "plants", "--project", "p", "--day", bad)
		refused(t, 2, "task", "new", "other", "--project", "p", "--content", "x", "--day", bad)
		refused(t, 2, "goal", "update", "miscellaneous", "--project", "p", "--day", bad)
	}
}

func TestDay_TaskShowsNoneWhileItsGoalHasOne(t *testing.T) {
	setup(t)
	chdir(t)
	fileTask(t, "a", "--feature", "launch", "--day", "2027-01-02")
	fileTask(t, "b", "--feature", "other", "--day", "2027-01-02")
	inP(t, "goal", "update", "launch", "--day", "2027-01-05")
	if a, b := showItem(t, "a"), listItems(t)["b"]; a.Day != "" || b.Day != "2027-01-02" {
		t.Fatalf("with the goal on a day: a %+v, b %+v", a, b)
	}
	if text := inP(t, "task", "show", "a"); !strings.Contains(text, "goal: Launch (day 2027-01-05)") || strings.Contains(text, "\nday:") {
		t.Errorf("show:\n%s", text)
	}
	// A day given meanwhile is kept, and said to be hidden.
	if out := inP(t, "task", "update", "a", "--day", "2027-01-03"); !strings.Contains(out, "not shown: goal 'launch' is on 2027-01-05") {
		t.Errorf("update does not say the day is hidden: %s", out)
	}
	if it := showItem(t, "a"); it.Day != "" {
		t.Errorf("a shows %q", it.Day)
	}
	inP(t, "goal", "update", "launch", "--day", "")
	if it := showItem(t, "a"); it.Day != "2027-01-03" {
		t.Errorf("the goal is off its day: a shows %q", it.Day)
	}
}

func TestGoal_NewShowUpdate(t *testing.T) {
	registry := setup(t)
	chdir(t)
	out := decode[struct {
		OK     bool
		Action string
		Goal   goalJSON
	}](t, inP(t, "goal", "new", "v1", "--title", "V1 launch", "--day", "2027-01-05", "--json"))
	if g := out.Goal; !out.OK || out.Action != "new" || g.Name != "v1" || g.Project != "p" || g.Title != "V1 launch" || *g.Order != 1 || g.Day != "2027-01-05" || g.Done {
		t.Fatalf("new = %+v", out)
	}
	inP(t, "goal", "new", "quiz-builder")
	fileTask(t, "site", "--feature", "V1") // compared without case
	fileTask(t, "copy", "--feature", "v1", "--order", "1")
	show := decode[struct {
		Goal  goalJSON
		Tasks []itemJSON
	}](t, inP(t, "goal", "show", "V1", "--json"))
	if show.Goal.Title != "V1 launch" || len(show.Tasks) != 2 || show.Tasks[0].Name != "copy" || show.Tasks[1].Goal != "v1" {
		t.Fatalf("show = %+v", show)
	}
	if text := inP(t, "goal", "show", "v1"); !strings.Contains(text, "V1 launch") || !strings.Contains(text, "site") {
		t.Errorf("show text:\n%s", text)
	}
	inP(t, "goal", "update", "v1", "--title", "First launch")
	inP(t, "goal", "update", "v1", "--day", "")
	if g := goals(t)[0]; g.Title != "First launch" || g.Day != "" || *g.Order != 1 {
		t.Errorf("after update: %+v", g)
	}
	if g := goals(t)[1]; g.Title != "Quiz builder" || *g.Order != 2 {
		t.Errorf("title from the name: %+v", g)
	}

	// One small file per goal; text written below the front matter stays.
	path := filepath.Join(registry, "task", "p", "goals", "v1.md")
	writeFile(t, path, readFile(t, path)+"\nWhy we do it.\n")
	inP(t, "goal", "update", "v1", "--title", "Launch")
	if raw := readFile(t, path); !strings.Contains(raw, "title: Launch\norder: 1\n") || !strings.HasSuffix(raw, "---\n\nWhy we do it.\n") {
		t.Errorf("goal file:\n%s", raw)
	}

	refused(t, 2, "goal", "new", "V1", "--project", "p") // exists, other case
	refused(t, 2, "goal", "new", "a/b", "--project", "p")
	refused(t, 2, "goal", "new", "..", "--project", "p")
	refused(t, 2, "goal", "update", "v1", "--project", "p")
	refused(t, 2, "goal", "update", "v1", "--project", "p", "--title", " ")
	refused(t, 3, "goal", "update", "nope", "--project", "p", "--title", "x")
	refused(t, 3, "goal", "show", "nope", "--project", "p")
	if files, _ := os.ReadDir(filepath.Dir(path)); len(files) != 2 {
		t.Errorf("refused commands left files: %v", files)
	}
}

func TestGoal_DoneWhenAllItsTasksAre(t *testing.T) {
	setup(t)
	chdir(t)
	inP(t, "goal", "new", "v1")
	done := func(want bool) {
		t.Helper()
		if g := goals(t, "--all")[0]; g.Name != "v1" || g.Done != want {
			t.Fatalf("goal = %+v, want done %v", g, want)
		}
	}
	done(false) // nothing in it yet
	fileTask(t, "a", "--feature", "v1")
	fileTask(t, "b", "--feature", "v1")
	inP(t, "task", "status", "a", "completed")
	done(false)
	inP(t, "task", "status", "b", "completed")
	done(true)
	requireOrder(t, "") // the open goals
	inP(t, "task", "reopen", "b")
	done(false)
	inP(t, "task", "status", "b", "completed")
	fileTask(t, "c", "--feature", "v1")
	done(false)
}

func TestGoal_MoveEveryWay(t *testing.T) {
	setup(t)
	chdir(t)
	for _, g := range []string{"a", "b", "c", "d"} {
		inP(t, "goal", "new", g)
	}
	fileTask(t, "stray") // makes miscellaneous, always last
	requireOrder(t, "a:1 b:2 c:3 d:4 miscellaneous:-")
	for _, c := range []struct{ move, want string }{
		{"c up", "a c b d"},
		{"a down", "c a b d"},
		{"d first", "d c a b"},
		{"d last", "c a b d"},
		{"d before a", "c d a b"},
		{"c after a", "d a c b"},
		{"d up", "d a c b"}, // first already
		{"b down", "d a c b"},
		{"a before c", "d a c b"}, // there already
	} {
		inP(t, append([]string{"goal", "move"}, strings.Fields(c.move)...)...)
		var want []string
		for i, g := range strings.Fields(c.want) {
			want = append(want, fmt.Sprintf("%s:%d", g, i+1))
		}
		if got := goalOrder(t); got != strings.Join(want, " ")+" miscellaneous:-" {
			t.Fatalf("after %s: %s, want %s", c.move, got, c.want)
		}
	}
	for _, bad := range []string{"a", "a sideways", "a before", "a up b", "a before a", "miscellaneous up", "a after miscellaneous"} {
		_, err := runE(t, append(append([]string{"goal", "move"}, strings.Fields(bad)...), "--project", "p")...)
		if err == nil {
			t.Errorf("move %s was not refused", bad)
		}
	}
	refused(t, 3, "goal", "move", "a", "before", "nope", "--project", "p")
	requireOrder(t, "d:1 a:2 c:3 b:4 miscellaneous:-")
}

// Up and down pass what the list shows: a done goal in between is skipped.
func TestGoal_MoveSkipsDoneGoals(t *testing.T) {
	setup(t)
	chdir(t)
	for _, g := range []string{"a", "b", "c"} {
		fileTask(t, "in-"+g, "--feature", g)
		inP(t, "goal", "new", g)
	}
	inP(t, "task", "status", "in-b", "completed")
	inP(t, "goal", "move", "c", "up")
	requireOrder(t, "c:1 a:2 b:3", "--all")
	inP(t, "goal", "move", "c", "down")
	requireOrder(t, "a:1 c:2 b:3", "--all")
}

func TestGoal_FeaturesWithoutAFile(t *testing.T) {
	registry := setup(t)
	chdir(t)
	oldTask(t, registry, "one", "subject: One\nfeature: zeta\n", "x")
	oldTask(t, registry, "two", "subject: Two\nfeature: Alpha\n", "x")
	oldTask(t, registry, "three", "subject: Three\nfeature: alpha\n", "x")
	oldTask(t, registry, "four", "subject: Four\nfeature: ui/web\n", "x")
	path := oldTask(t, registry, "five", "subject: Five\n", "x")
	before := readFile(t, path)

	items := listItems(t)
	if len(items) != 5 || items["three"].Goal != items["two"].Goal || items["four"].Goal != "ui/web" || items["five"].Goal != "" || items["three"].Feature != "alpha" {
		t.Fatalf("items = %+v", items)
	}
	requireOrder(t, "alpha:- ui/web:- zeta:-")
	if fileExists(filepath.Join(registry, "task", "p", "goals")) || readFile(t, path) != before {
		t.Fatal("reading wrote something")
	}

	// A title or a day makes the file but no order.
	inP(t, "goal", "update", "zeta", "--title", "Zeta plan")
	requireOrder(t, "alpha:- ui/web:- zeta:-")
	// A move gives an order as far down as it needs one; a feature that
	// cannot be a file name stays out of it.
	inP(t, "goal", "move", "zeta", "first")
	requireOrder(t, "zeta:1 alpha:- ui/web:-")
	inP(t, "goal", "new", "later")
	requireOrder(t, "zeta:1 alpha:2 later:3 ui/web:-")
	refused(t, 2, "goal", "move", "ui/web", "up", "--project", "p")
	// A feature in use becomes a goal with its tasks in it.
	inP(t, "task", "new", "six", "--content", "x", "--feature", "beta")
	inP(t, "goal", "new", "beta", "--title", "Beta")
	if g := goals(t)[3]; g.Name != "beta" || g.Title != "Beta" || g.Counts.Total != 1 {
		t.Errorf("beta = %+v", g)
	}
}

func TestGoal_UnreadableFile(t *testing.T) {
	registry := setup(t)
	chdir(t)
	fileTask(t, "a", "--feature", "v1")
	inP(t, "goal", "new", "v1")
	inP(t, "goal", "new", "v2")
	path := filepath.Join(registry, "task", "p", "goals", "v1.md")
	broken := "---\ntitle: [\n---\n"
	writeFile(t, path, broken)
	// Showing goes on with a warning; changing stops and touches nothing.
	out := inP(t, "goal", "list")
	if !strings.Contains(out, "warning:") || !strings.Contains(out, "v1.md") || !strings.Contains(out, "v2") {
		t.Errorf("list: %s", out)
	}
	if out := inP(t, "task", "show", "a"); !strings.Contains(out, "goal: V1") {
		t.Errorf("show: %s", out)
	}
	for _, args := range [][]string{{"new", "v3"}, {"new", "v1"}, {"update", "v1", "--title", "x"}, {"move", "v2", "first"}} {
		if out, err := runE(t, append(append([]string{"goal"}, args...), "--project", "p")...); err == nil {
			t.Errorf("goal %v went on: %s", args, out)
		}
	}
	if readFile(t, path) != broken || fileExists(filepath.Join(registry, "task", "p", "goals", "v3.md")) {
		t.Error("a refused command wrote a file")
	}
}

func TestNoGoal_NewTaskGoesToMiscellaneous(t *testing.T) {
	registry := setup(t)
	chdir(t)
	file := filepath.Join(registry, "task", "p", "goals", "miscellaneous.md")
	fileTask(t, "a", "--feature", "v1")
	if fileExists(file) {
		t.Fatal("miscellaneous was made before it was needed")
	}
	fileTask(t, "b")
	fileTask(t, "c", "--human", "--card")
	fileTask(t, "d", "--feature", " ")
	for _, name := range []string{"b", "c", "d"} {
		if it := showItem(t, name); it.Goal != "miscellaneous" || it.Feature != "miscellaneous" {
			t.Errorf("%s = %+v", name, it)
		}
	}
	if g := goals(t); g[len(g)-1].Name != "miscellaneous" || g[len(g)-1].Title != "Miscellaneous" || !fileExists(file) {
		t.Errorf("goals = %+v", g)
	}
	// A refused task makes no goal; a goal renamed by hand in another case is used.
	refused(t, 2, "task", "new", "x", "--project", "q", "--content", "x", "-p", "9")
	if fileExists(filepath.Join(registry, "task", "q", "goals")) {
		t.Error("a refused task made a goal")
	}
	if err := os.Rename(file, filepath.Join(filepath.Dir(file), "Miscellaneous.md")); err != nil {
		t.Fatal(err)
	}
	fileTask(t, "e")
	if it := showItem(t, "e"); it.Goal != "Miscellaneous" || fileExists(file) {
		t.Errorf("e = %+v", it)
	}
	// From the web board too.
	srv := boardServer(t)
	status, data := webDo(t, "POST", srv.URL+"/api/tasks", map[string]any{"project": "web", "subject": "Coiffeur"}, nil)
	if it := decode[itemJSON](t, string(data)); status != 200 || it.Goal != "miscellaneous" || it.Owner != "agent" {
		t.Errorf("board create = %d %s", status, data)
	}
}

// The task is filed even when the goal's file cannot be written.
func TestNoGoal_GoalFileFails(t *testing.T) {
	registry := setup(t)
	chdir(t)
	fileTask(t, "a", "--feature", "v1")
	writeFile(t, filepath.Join(registry, "task", "p", "goals"), "in the way")
	out := inP(t, "task", "new", "b", "--content", "x")
	if !strings.Contains(out, "warning:") || showItemIgnoringWarnings(t, registry, "b") != "miscellaneous" {
		t.Errorf("new: %s", out)
	}
}

// showItemIgnoringWarnings reads the feature from the file: with a broken
// goals folder every command also prints a warning on stderr.
func showItemIgnoringWarnings(t *testing.T, registry, name string) string {
	t.Helper()
	for _, line := range strings.Split(readFile(t, filepath.Join(registry, "task", "p", name+".md")), "\n") {
		if feature, ok := strings.CutPrefix(line, "feature: "); ok {
			return feature
		}
	}
	return ""
}

func TestNoGoal_SubTaskTakesItsParentsGoal(t *testing.T) {
	setup(t)
	chdir(t)
	fileTask(t, "site", "--feature", "v1")
	fileTask(t, "copy", "--parent", "site")
	fileTask(t, "other", "--parent", "site", "--feature", "v2")
	if c, o := showItem(t, "copy"), showItem(t, "other"); c.Goal != "v1" || o.Goal != "v2" {
		t.Errorf("copy %+v, other %+v", c, o)
	}
}

func TestTitle_FromTheTextsFirstSentence(t *testing.T) {
	setup(t)
	chdir(t)
	long := strings.Repeat("word ", 40)
	for i, c := range []struct{ text, want string }{
		{"The login fails. It needs a fix.", "The login fails"},
		{"Why does it fail? Look at the log.", "Why does it fail?"},
		{"Move to agmd.go v1.22 today. Then test.", "Move to agmd.go v1.22 today"},
		{"Use a cache, e.g. Redis, for it. Then test.", "Use a cache, e.g. Redis, for it"},
		{"Merge request 35. Then deploy.", "Merge request 35"},
		{"## Fix the `login`\n\nIt fails.", "Fix the login"},
		{"- [ ] **Water** the plants\n- [ ] Buy milk", "Water the plants"},
		{"A sentence that\nis wrapped. More.", "A sentence that is wrapped"},
		{"---\n\n```\ncode\n```\nAfter the code. More.", "After the code"},
		{"HUMAN: read [the note](https://example.com/a.b). Then answer.", "read the note"},
		{"Écris l'été. Puis dors.", "Écris l'été"},
		{"Build:\n- this", "Build"},
		{long, strings.TrimSpace(strings.Repeat("word ", 19)) + "…"},
		{"***", "My Task"}, // no words: the name, as before
	} {
		name := "my-task"
		inP(t, "task", "new", name, "--content", c.text)
		if got := showItem(t, name).Subject; got != c.want {
			t.Errorf("%d: %q -> %q, want %q", i, c.text, got, c.want)
		}
		inP(t, "task", "delete", name, "--force")
	}
	fileTask(t, "given", "--subject", "  My own title ")
	if got := showItem(t, "given").Subject; got != "My own title" {
		t.Errorf("--subject = %q", got)
	}
	refused(t, 2, "task", "new", "none", "--project", "p", "--content", "x", "--subject", " ")
}

func TestLint_NoGoalAndSlugTitle(t *testing.T) {
	registry := setup(t)
	chdir(t)
	lint := func(args ...string) string {
		t.Helper()
		var out []string
		for _, f := range decode[struct {
			Findings []struct{ Task, Kind string }
		}](t, inP(t, append([]string{"task", "lint", "--json"}, args...)...)).Findings {
			out = append(out, f.Task+":"+f.Kind)
		}
		return strings.Join(out, " ")
	}
	oldTask(t, registry, "fix-auth", "subject: Fix Auth\n", "The login fails.")
	oldTask(t, registry, "raw-slug", "subject: raw-slug\nfeature: v1\n", "")
	oldTask(t, registry, "readable", "subject: A readable title\nfeature: v1\n", "x")
	oldTask(t, registry, "coiffeur", "subject: Coiffeur\nfeature: v1\n", "")
	oldTask(t, registry, "deploy", "subject: Deploy\nfeature: v1\n", "Put the site online.")
	oldTask(t, registry, "buy-milk", "subject: Buy Milk\nfeature: v1\n", "Buy milk.")
	if got, want := lint(), "deploy:subject-is-slug fix-auth:no-goal fix-auth:subject-is-slug raw-slug:subject-is-slug"; got != want {
		t.Errorf("lint = %s\nwant   %s", got, want)
	}
	inP(t, "task", "update", "fix-auth", "--feature", "v1", "--subject", "The login fails")
	for _, name := range []string{"deploy", "raw-slug"} {
		inP(t, "task", "status", name, "completed")
	}
	if got := lint("--all"); got != "" {
		t.Errorf("after the fixes: %s", got)
	}
	fileTask(t, "made-now") // what `task new` makes is clean
	if got := lint(); got != "" {
		t.Errorf("a new task: %s", got)
	}
}

func TestGoal_Journal(t *testing.T) {
	registry := setup(t)
	chdir(t)
	w := &journalWatch{t: t, registry: registry, project: "p"}
	fileTask(t, "a")
	if rec := w.next("goal.created", "task.created")[0]; rec.Data["goal"] != "miscellaneous" || rec.Task != "" || rec.After["title"] != "Miscellaneous" {
		t.Errorf("miscellaneous = %+v", rec)
	}
	fileTask(t, "b")
	w.next("task.created")
	inP(t, "goal", "new", "v1")
	inP(t, "goal", "new", "v2")
	w.next("goal.created", "goal.created")
	inP(t, "goal", "update", "v1", "--day", "2027-01-05")
	if rec := w.next("goal.updated")[0]; rec.Before["day"] != "" || rec.After["day"] != "2027-01-05" || len(rec.After) != 1 {
		t.Errorf("update = %+v", rec)
	}
	inP(t, "goal", "move", "v2", "up")
	if rec := w.next("goal.moved")[0]; rec.Before["order"] != 2.0 || rec.After["order"] != 1.0 || fmt.Sprint(rec.Data["goals"]) != "[v2 v1]" {
		t.Errorf("move = %+v", rec)
	}
	// Nothing changed, no record.
	file := filepath.Join(registry, "task", "p", "goals", "v1.md")
	before := readFile(t, file)
	inP(t, "goal", "move", "v2", "first")
	inP(t, "goal", "update", "v1", "--day", "2027-01-05")
	w.next()
	if len(journal(t, registry, "p")) != w.seen || readFile(t, file) != before {
		t.Error("an unchanged goal was written")
	}
}

// A move that fails after the first file says so, and the journal tells what
// was written.
func TestGoal_SaveFailsPartWay(t *testing.T) {
	registry := setup(t)
	chdir(t)
	w := &journalWatch{t: t, registry: registry, project: "p"}
	fileTask(t, "x", "--feature", "a")
	fileTask(t, "y", "--feature", "b")
	w.next("task.created", "task.created")
	if err := os.MkdirAll(filepath.Join(registry, "task", "p", "goals", "b.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := runE(t, "goal", "new", "z", "--project", "p"); err == nil || !strings.Contains(err.Error(), "goal 'b'") {
		t.Fatalf("new = %v\n%s", err, out)
	}
	if rec := w.next("goal.created")[0]; rec.Data["goal"] != "z" || !strings.HasPrefix(rec.Why, "failed part way:") {
		t.Errorf("record = %+v", rec)
	}
	requireOrder(t, "a:1 z:3 b:-")
}

// The journal's goal.* records are agmd's own.
func TestGoal_LogAddRefusesGoalEvents(t *testing.T) {
	setup(t)
	chdir(t)
	refused(t, 2, "log", "add", "--type", "goal.moved", "--project", "p")
}

// A feature that cannot be a file name is refused by every command that would
// write its file, as the real binary reports it: exit 2 and one JSON line.
func TestGoal_NameThatIsNoFileName(t *testing.T) {
	registry := setup(t)
	chdir(t)
	fileTask(t, "a", "--feature", "ui/web")
	fileTask(t, "b", "--feature", "v1")
	for _, args := range []string{
		"update ui/web --title UI", "update ui/web --day 2027-01-05",
		"move ui/web first", "move v1 before ui/web", "new ui/web",
	} {
		c := exec.Command(agmdBinary(t), append(append([]string{"goal"}, strings.Fields(args)...), "--project", "p", "--json")...)
		c.Env = os.Environ()
		var stderr strings.Builder
		c.Stderr = &stderr
		c.Run() //nolint:errcheck // the exit status is checked below
		var payload struct{ Error struct{ Code string } }
		if err := json.Unmarshal([]byte(stderr.String()), &payload); err != nil || payload.Error.Code != "invalid_input" || c.ProcessState.ExitCode() != 2 {
			t.Errorf("goal %s: exit %d, stderr %q; want exit 2 and invalid_input as JSON", args, c.ProcessState.ExitCode(), stderr.String())
		}
	}
	if fileExists(filepath.Join(registry, "task", "p", "goals")) {
		t.Error("a refused command wrote a goal file")
	}
	// Reading it works, and so does a name nobody uses: not found, exit 3.
	if out := inP(t, "goal", "show", "ui/web"); !strings.Contains(out, "a  Do a") {
		t.Errorf("show: %s", out)
	}
	refused(t, 3, "goal", "show", "ui/none", "--project", "p")
}
