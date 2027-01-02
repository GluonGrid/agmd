package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"agmd/pkg/registry"

	"gopkg.in/yaml.v3"
)

// A goal is an outcome inside a project; the order of the goals is the
// project's roadmap. A task points at its goal with its feature value, compared
// without case. What a goal has of its own (title, order, day) is one small
// file, task/<project>/goals/<feature>.md. A feature without a file is a goal
// too: it has no order and its title comes from its name, until `goal new`,
// `goal update` or `goal move` writes its file. Every change of a goal file
// holds the project lock.

// miscGoalName is the goal of the tasks nobody placed; it is always last.
const miscGoalName = "miscellaneous"

// Goal is one goal with the tasks that point at it.
type Goal struct {
	Title     string `yaml:"title"`
	Order     *int   `yaml:"order,omitempty"`
	Day       string `yaml:"day,omitempty"`
	CreatedAt string `yaml:"created_at,omitempty"`
	UpdatedAt string `yaml:"updated_at,omitempty"`

	Name    string  `yaml:"-"`
	Content string  `yaml:"-"` // text below the front matter, kept as it is
	Stored  bool    `yaml:"-"` // it has a file
	Tasks   []*Task `yaml:"-"`
}

// goalKey is what two spellings of one goal have in common.
func goalKey(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

func (g *Goal) isMisc() bool { return goalKey(g.Name) == miscGoalName }

// done: it has tasks and all are completed. A goal without tasks is not done.
func (g *Goal) done() bool {
	for _, t := range g.Tasks {
		if t.Status != "completed" {
			return false
		}
	}
	return len(g.Tasks) > 0
}

// goalSet is the goals of a project in roadmap order.
type goalSet struct {
	project string
	goals   []*Goal
	byKey   map[string]*Goal
}

func (s *goalSet) find(name string) *Goal {
	return s.byKey[goalKey(name)]
}

func (s *goalSet) add(g *Goal) {
	s.goals = append(s.goals, g)
	s.byKey[goalKey(g.Name)] = g
}

// sort puts the goals in roadmap order: those with an order, then the open
// ones nobody placed, then the done ones nobody placed, Miscellaneous last.
func (s *goalSet) sort() {
	rank := func(g *Goal) int {
		switch {
		case g.isMisc():
			return 3
		case g.Order != nil:
			return 0
		case g.done():
			return 2
		}
		return 1
	}
	sort.SliceStable(s.goals, func(i, j int) bool {
		a, b := s.goals[i], s.goals[j]
		if ra, rb := rank(a), rank(b); ra != rb {
			return ra < rb
		}
		if a.Order != nil && b.Order != nil && *a.Order != *b.Order {
			return *a.Order < *b.Order
		}
		return goalKey(a.Name) < goalKey(b.Name)
	})
}

// shownDay is the day a task shows: none while its goal is on a day, because
// the goal then stands for all its tasks.
func (s *goalSet) shownDay(task *Task) string {
	if g := s.find(task.Feature); g != nil && g.Day != "" {
		return ""
	}
	return task.Day
}

// printHiddenDay tells whoever just put a task on a day that it does not show
// there, because its goal is on a day.
func printHiddenDay(reg *registry.Registry, projectName string, task *Task, c cardFieldChanges) {
	if c.Day == nil || *c.Day == "" {
		return
	}
	if g := readGoals(reg, projectName, []*Task{task}).find(task.Feature); g != nil && g.Day != "" {
		fmt.Printf("  day %s is kept but not shown: goal '%s' is on %s with all its tasks\n", task.Day, g.Name, g.Day)
	}
}

// goalName is the name of a task's goal, "" for a task without one.
func (s *goalSet) goalName(task *Task) string {
	if g := s.find(task.Feature); g != nil {
		return g.Name
	}
	return ""
}

func getGoalDir(reg *registry.Registry, projectName string) string {
	return filepath.Join(getTaskDir(reg, projectName), "goals")
}

func getGoalPath(reg *registry.Registry, projectName, goalName string) string {
	return filepath.Join(getGoalDir(reg, projectName), goalName+".md")
}

// validateGoalName: a goal's name becomes a file name.
func validateGoalName(name string) error {
	if err := validateName("goal", name); err != nil {
		return err
	}
	if strings.ContainsFunc(name, unicode.IsControl) || len(name) > 200 {
		return newTaskError("invalid_input", "invalid goal name %q: use one line of at most 200 bytes", name)
	}
	return nil
}

// goalFileNames lists the goals of a project that have a file.
func goalFileNames(reg *registry.Registry, projectName string) ([]string, error) {
	entries, err := os.ReadDir(getGoalDir(reg, projectName))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".md") && !strings.HasPrefix(e.Name(), ".") {
			names = append(names, strings.TrimSuffix(e.Name(), ".md"))
		}
	}
	return names, nil
}

func loadGoalFile(reg *registry.Registry, projectName, name string) (*Goal, error) {
	path := getGoalPath(reg, projectName, name)
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	goal := &Goal{Name: name, Stored: true}
	front, body, err := extractTaskFrontmatter(raw)
	if err == nil {
		err = yaml.Unmarshal(front, goal)
	}
	if err != nil {
		return nil, fmt.Errorf("invalid goal file %s: %w", path, err)
	}
	if strings.TrimSpace(goal.Title) == "" {
		goal.Title = goalTitle(name)
	}
	goal.Content = strings.TrimSpace(string(body))
	return goal, nil
}

// goalTitle is the title of a goal nobody gave one: "v1-launch" -> "V1 launch".
func goalTitle(name string) string {
	title := strings.TrimSpace(strings.ReplaceAll(name, "-", " "))
	for i, r := range title {
		return title[:i] + string(unicode.ToUpper(r)) + title[i+len(string(r)):]
	}
	return name
}

// loadGoals reads the goals of a project; tasks are all its tasks. A goal
// file that cannot be read is reported in err and its goal is then known by its
// tasks only, so readers can go on. A command that changes goals must stop.
func loadGoals(reg *registry.Registry, projectName string, tasks []*Task) (*goalSet, error) {
	set := &goalSet{project: projectName, byKey: map[string]*Goal{}}
	names, err := goalFileNames(reg, projectName)
	for _, name := range names {
		goal, loadErr := loadGoalFile(reg, projectName, name)
		if loadErr == nil && set.find(name) != nil {
			loadErr = fmt.Errorf("goal files '%s' and '%s' name the same goal", set.find(name).Name, name)
		}
		if loadErr != nil {
			if err == nil {
				err = loadErr
			}
			continue
		}
		set.add(goal)
	}
	for _, t := range tasks {
		if goalKey(t.Feature) == "" {
			continue
		}
		goal := set.find(t.Feature)
		if goal == nil {
			name := strings.TrimSpace(t.Feature)
			goal = &Goal{Name: name, Title: goalTitle(name)}
			set.add(goal)
		}
		goal.Tasks = append(goal.Tasks, t)
	}
	set.sort()
	return set, err
}

// readGoals is loadGoals for a command that only shows tasks: a goal file
// that cannot be read is a warning.
func readGoals(reg *registry.Registry, projectName string, tasks []*Task) *goalSet {
	set, err := loadGoals(reg, projectName, tasks)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: goals of '%s': %v\n", projectName, err)
	}
	return set
}

// saveGoal writes a goal's file, stamping updated_at. The caller must hold the
// project lock.
func saveGoal(reg *registry.Registry, projectName string, goal *Goal) error {
	if err := validateGoalName(goal.Name); err != nil {
		return err
	}
	if err := os.MkdirAll(getGoalDir(reg, projectName), 0o755); err != nil {
		return err
	}
	goal.UpdatedAt = taskTimestamp(taskNow())
	front, err := yaml.Marshal(goal)
	if err != nil {
		return err
	}
	data := "---\n" + string(front) + "---\n"
	if goal.Content != "" {
		data += "\n" + goal.Content + "\n"
	}
	path := getGoalPath(reg, projectName, goal.Name)
	if goal.Stored {
		return writeFileAtomic(path, []byte(data), 0o644)
	}
	if err := writeFileExclusive(path, []byte(data), 0o644); err != nil {
		return err
	}
	goal.Stored = true
	return nil
}

// ensureMiscGoal returns the name of the project's Miscellaneous goal and
// makes its file when it is not there yet. The caller must hold the project
// lock. The feature value alone is enough to point at the goal, so a file that
// cannot be written is a warning, not a failed `task new`.
func ensureMiscGoal(reg *registry.Registry, projectName, actor string) string {
	names, err := goalFileNames(reg, projectName)
	for _, name := range names {
		if goalKey(name) == miscGoalName {
			return name
		}
	}
	goal := &Goal{Name: miscGoalName, Title: goalTitle(miscGoalName), CreatedAt: taskTimestamp(taskNow())}
	if err == nil {
		err = saveGoal(reg, projectName, goal)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: the file of goal '%s' was not written: %v\n", miscGoalName, err)
		return miscGoalName
	}
	logGoalChange(reg, projectName, "goal.created", goal, nil, actor, "", nil)
	return miscGoalName
}

// goalSnapshot is what the journal compares; nil for a goal without a file.
func goalSnapshot(goal *Goal) map[string]any {
	if !goal.Stored {
		return nil
	}
	return map[string]any{"title": goal.Title, "order": goal.Order, "day": goal.Day}
}

// logGoalChange writes the goal.* record of a change, with the changed fields
// before (nil: the goal had no file) and after. Nothing changed: no record.
func logGoalChange(reg *registry.Registry, projectName, typ string, goal *Goal, before map[string]any, actor, why string, data map[string]any) {
	was, is := diffTaskSnapshots(before, goalSnapshot(goal))
	if len(was) == 0 && len(is) == 0 && len(data) == 0 {
		return
	}
	full := map[string]any{"goal": goal.Name}
	for k, v := range data {
		full[k] = v
	}
	writeGoalRecord(reg, &logRecord{Type: typ, Project: projectName, Actor: actor, Before: was, After: is, Why: why}, full)
}
