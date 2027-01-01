package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"agmd/pkg/registry"

	"gopkg.in/yaml.v3"
)

// Task storage operations shared by the CLI and the web board. Callers that
// change existing files must hold the project lock (see task_lock.go).

// validateName rejects project and task names that are unsafe as a single
// path segment under the data directory.
func validateName(kind, name string) error {
	switch {
	case strings.TrimSpace(name) == "":
		return newTaskError("invalid_input", "%s name is empty", kind)
	case name == "." || name == ".." || strings.HasPrefix(name, "."):
		return newTaskError("invalid_input", "invalid %s name '%s': must not start with '.'", kind, name)
	case strings.ContainsAny(name, `/\`):
		return newTaskError("invalid_input", "invalid %s name '%s': must not contain '/' or '\\'", kind, name)
	}
	return nil
}

// refuseJournalProject refuses the project names the journal keeps for
// itself (log/_/ holds records without a project, log/_turn/ the turns): a
// task project of that name would mix its records into them. Every write of
// a project goes through lockProject, which calls it.
func refuseJournalProject(name string) error {
	if name == logNoProjectDir || name == logTurnDir {
		return newTaskError("invalid_input", "project name '%s' is reserved for the journal", name)
	}
	return nil
}

// validateTaskProject: a safe name that is not one of the journal's.
func validateTaskProject(name string) error {
	if err := validateName("project", name); err != nil {
		return err
	}
	return refuseJournalProject(name)
}

// encodeTask renders a task as YAML frontmatter followed by its content.
func encodeTask(task *Task) ([]byte, error) {
	frontmatter := struct {
		ID        string   `yaml:"id,omitempty"`
		Subject   string   `yaml:"subject"`
		Status    string   `yaml:"status"`
		Priority  int      `yaml:"priority"`
		Type      string   `yaml:"type,omitempty"`
		Feature   string   `yaml:"feature,omitempty"`
		DependsOn []string `yaml:"depends_on"`
		Human     bool     `yaml:"human,omitempty"`
		Check     string   `yaml:"check,omitempty"`

		Run map[string]string `yaml:"run,omitempty"`

		Card     bool     `yaml:"card,omitempty"`
		Parent   string   `yaml:"parent,omitempty"`
		Due      string   `yaml:"due,omitempty"`
		Day      string   `yaml:"day,omitempty"`
		Labels   []string `yaml:"labels,omitempty"`
		Order    *int     `yaml:"order,omitempty"`
		DayOrder *int     `yaml:"day_order,omitempty"`

		ReplacedBy string   `yaml:"replaced_by,omitempty"`
		Replaces   []string `yaml:"replaces,omitempty"`

		CreatedAt          string `yaml:"created_at,omitempty"`
		UpdatedAt          string `yaml:"updated_at,omitempty"`
		CompletedAt        string `yaml:"completed_at,omitempty"`
		CompletionCountsAt string `yaml:"completion_counts_at,omitempty"`
	}{
		ID:        task.ID,
		Subject:   task.Subject,
		Status:    task.Status,
		Priority:  task.Priority,
		Type:      task.Type,
		Feature:   task.Feature,
		DependsOn: task.DependsOn,
		Human:     task.Human,
		Check:     task.Check,

		Run: task.Run,

		Card:     task.Card,
		Parent:   task.Parent,
		Due:      task.Due,
		Day:      task.Day,
		Labels:   task.Labels,
		Order:    task.Order,
		DayOrder: task.DayOrder,

		ReplacedBy: task.ReplacedBy,
		Replaces:   task.Replaces,

		CreatedAt:          task.CreatedAt,
		UpdatedAt:          task.UpdatedAt,
		CompletedAt:        task.CompletedAt,
		CompletionCountsAt: task.CompletionCountsAt,
	}
	if frontmatter.DependsOn == nil {
		frontmatter.DependsOn = []string{}
	}
	if frontmatter.Type == "task" {
		frontmatter.Type = ""
	}
	fmBytes, err := yaml.Marshal(frontmatter)
	if err != nil {
		return nil, err
	}
	return []byte(fmt.Sprintf("---\n%s---\n\n%s\n", string(fmBytes), task.Content)), nil
}

type newTaskSpec struct {
	Name      string
	Subject   string // defaults to the text's first sentence, else the name
	Actor     string // for the record of a goal it makes
	Content   string
	Priority  int
	Type      string
	Feature   string   // its goal; empty: its parent's, else Miscellaneous
	Human     bool     // a step only the human can do
	Check     string   // shell command; exit 0 means the human step is done
	DependsOn []string // task names or ids in the same project
	// Run holds run fields (key without the "run." prefix, already
	// validated by parseRunFieldFlags); empty values are dropped.
	Run map[string]string
	// Card holds the card fields, validated by readCardFlags.
	Card cardFieldChanges
}

// createTask validates spec and writes a new pending task. It fails with
// "invalid_input" if a task of that name already exists.
func createTask(reg *registry.Registry, projectName string, spec newTaskSpec) (*Task, error) {
	if err := validateTaskProject(projectName); err != nil {
		return nil, err
	}
	if err := validateName("task", spec.Name); err != nil {
		return nil, err
	}
	if spec.Priority < 0 || spec.Priority > 4 {
		return nil, newTaskError("invalid_input", "invalid priority %d. Use 0-4 (0=critical, 4=backlog)", spec.Priority)
	}
	if spec.Type == "" {
		spec.Type = "task"
	}
	if !validTaskTypes[spec.Type] {
		return nil, newTaskError("invalid_input", "invalid type '%s'. Use: bug, feature, task, or chore", spec.Type)
	}
	if strings.TrimSpace(spec.Check) != "" && !spec.Human {
		return nil, newTaskError("invalid_input", "--check only applies to human tasks (add --human)")
	}
	dependsOn, err := resolveDependencyNames(reg, projectName, spec.Name, spec.DependsOn, nil)
	if err != nil {
		return nil, err
	}
	if spec.Card.Parent != nil {
		parent, err := resolveTaskParent(reg, projectName, spec.Name, *spec.Card.Parent)
		if err != nil {
			return nil, err
		}
		spec.Card.Parent = &parent
	}
	subject := strings.TrimSpace(spec.Subject)
	if subject == "" {
		subject = titleFromText(spec.Content)
	}
	if subject == "" {
		subject = slugTitle(spec.Name)
	}

	taskDir := getTaskDir(reg, projectName)
	if err := os.MkdirAll(taskDir, 0o755); err != nil {
		return nil, fmt.Errorf("failed to create task directory: %w", err)
	}
	now := taskTimestamp(taskNow())
	task := &Task{
		CreatedAt:   now,
		UpdatedAt:   now,
		Name:        spec.Name,
		ID:          computeTaskID(projectName, spec.Name),
		Subject:     subject,
		Status:      "pending",
		Priority:    spec.Priority,
		Type:        spec.Type,
		Feature:     strings.TrimSpace(spec.Feature),
		Human:       spec.Human,
		Check:       strings.TrimSpace(spec.Check),
		DependsOn:   dependsOn,
		Content:     strings.TrimSpace(spec.Content),
		FilePath:    filepath.Join(taskDir, spec.Name+".md"),
		ProjectName: projectName,
	}
	applyRunFields(task, runFieldChanges{Set: spec.Run})
	if _, err := applyCardFields(task, spec.Card); err != nil {
		return nil, err
	}
	if _, err := os.Lstat(task.FilePath); err == nil {
		return nil, newTaskError("invalid_input", "task:%s already exists in project '%s'", spec.Name, projectName)
	}
	if task.Feature == "" && task.Parent != "" {
		if parent, err := resolveTaskRef(reg, projectName, task.Parent); err == nil {
			task.Feature = strings.TrimSpace(parent.Feature)
		}
	}
	if task.Feature == "" {
		task.Feature = ensureMiscGoal(reg, projectName, spec.Actor)
	}
	data, err := encodeTask(task)
	if err != nil {
		return nil, err
	}
	if err := writeFileExclusive(task.FilePath, data, 0o644); err != nil {
		if os.IsExist(err) {
			return nil, newTaskError("invalid_input", "task:%s already exists in project '%s'", spec.Name, projectName)
		}
		return nil, fmt.Errorf("failed to create task: %w", err)
	}
	return task, nil
}

// resolveDependencyNames maps dependency refs to task names, de-duplicated.
// A ref in current, the task's stored dependencies, stays as it is when its
// task is gone; any other unknown ref is refused.
func resolveDependencyNames(reg *registry.Registry, projectName, taskName string, refs, current []string) ([]string, error) {
	names := []string{}
	seen := map[string]bool{}
	for _, ref := range refs {
		ref = strings.TrimSpace(ref)
		if ref == "" {
			continue
		}
		dep, err := resolveTaskRef(reg, projectName, ref)
		if err != nil && containsString(current, ref) {
			dep = &Task{Name: ref}
		} else if err != nil {
			return nil, newTaskError("not_found", "dependency task '%s' not found in project '%s'", ref, projectName)
		}
		if dep.Name == taskName {
			return nil, newTaskError("invalid_input", "task '%s' cannot depend on itself", taskName)
		}
		if !seen[dep.Name] {
			seen[dep.Name] = true
			names = append(names, dep.Name)
		}
	}
	return names, nil
}

var slugUnsafe = regexp.MustCompile(`[^a-z0-9]+`)

// uniqueTaskName derives a file-safe task name from a subject, adding a
// numeric suffix when the name is taken.
func uniqueTaskName(reg *registry.Registry, projectName, subject string) string {
	base := strings.Trim(slugUnsafe.ReplaceAllString(strings.ToLower(subject), "-"), "-")
	if len(base) > 48 {
		base = strings.TrimRight(base[:48], "-")
	}
	if base == "" {
		base = "task"
	}
	name := base
	for i := 2; ; i++ {
		if _, err := os.Stat(getTaskPath(reg, projectName, name)); os.IsNotExist(err) {
			return name
		}
		name = fmt.Sprintf("%s-%d", base, i)
	}
}

// deleteTask removes a task with its claim and comments. A task with children
// is refused: they would keep the name of a parent that is gone. The caller
// must hold the project lock.
func deleteTask(reg *registry.Registry, projectName string, task *Task) error {
	tasks, err := loadProjectTasks(reg, projectName)
	if err != nil {
		return fmt.Errorf("failed to load tasks: %w", err)
	}
	if children := childNames(task, tasks); len(children) > 0 {
		return newTaskError("conflict", "cannot delete '%s': it is the parent of %s; delete them or clear their parent first (update <task> --parent \"\")", task.Name, strings.Join(children, ", "))
	}
	return removeTask(reg, projectName, task)
}

// cleanTasks deletes those of the listed tasks that are still completed,
// children before their parents, and returns how many. A task that still has
// a child afterwards is kept and named. The caller must hold the project lock.
func cleanTasks(reg *registry.Registry, projectName string, listed []*Task) (int, []string, error) {
	// Read again: another agent may have changed a task since it was listed.
	left, err := loadProjectTasks(reg, projectName)
	if err != nil {
		return 0, nil, fmt.Errorf("failed to load tasks: %w", err)
	}
	todo := map[string]bool{}
	for _, t := range listed {
		todo[t.Name] = true
	}
	deleted := 0
	for progress := true; progress; {
		progress = false
		for _, t := range append([]*Task{}, left...) {
			if !todo[t.Name] || t.Status != "completed" || len(childNames(t, left)) > 0 {
				continue
			}
			delete(todo, t.Name)
			change := beginTaskChange(reg, projectName, t, logActor(""))
			if err := removeTask(reg, projectName, t); err != nil {
				change.commitOnDisk("task.deleted", t.FilePath, err)
				fmt.Printf("  Failed to delete %s: %v\n", t.Name, err)
				continue
			}
			change.commit("task.deleted", nil, "clean", nil)
			deleted++
			progress = true
			left = slices.DeleteFunc(left, func(other *Task) bool { return other == t })
		}
	}
	var kept []string
	for _, t := range left {
		if todo[t.Name] && t.Status == "completed" {
			kept = append(kept, t.Name)
		}
	}
	return deleted, kept, nil
}

func removeTask(reg *registry.Registry, projectName string, task *Task) error {
	if err := os.Remove(task.FilePath); err != nil {
		if os.IsNotExist(err) {
			return newTaskError("not_found", "task '%s' was already deleted from project '%s'", task.Name, projectName)
		}
		return fmt.Errorf("failed to delete task: %w", err)
	}
	if err := dropTaskAssignments(reg, projectName, task.ID); err != nil {
		return fmt.Errorf("failed to update assignments: %w", err)
	}
	if err := removeTaskComments(reg, projectName, task.ID); err != nil {
		return fmt.Errorf("failed to remove comments: %w", err)
	}
	return nil
}

// releaseClaim removes a task's claim and puts it back to pending if it was
// in progress. The caller must hold the project lock.
func releaseClaim(reg *registry.Registry, projectName string, task *Task) error {
	assignments, err := loadTaskAssignments(reg, projectName)
	if err != nil {
		return fmt.Errorf("failed to load assignments: %w", err)
	}
	if _, held := assignments[task.ID]; !held {
		return newTaskError("not_found", "task '%s' is not assigned in project '%s'", task.Name, projectName)
	}
	delete(assignments, task.ID)
	if err := saveTaskAssignments(reg, projectName, assignments); err != nil {
		return fmt.Errorf("failed to save assignments: %w", err)
	}
	return releaseTask(task)
}
