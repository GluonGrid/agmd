package cmd

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"agmd/pkg/registry"

	"github.com/spf13/cobra"
)

// Card fields: what the user's own board (My board) needs on a task. A card
// is a human task with a mark, so everything that keeps agents off human
// tasks keeps them off cards. The other fields are allowed on any task: an
// agent task filed for a card carries the card as its parent.

const taskDueLayout = "2006-01-02"

// maxTaskLevels is how deep the parent tree goes, by design of My board.
const maxTaskLevels = 3

var taskCard bool
var taskNoCard bool
var taskParent string
var taskDue string
var taskLabels string
var taskOrder string
var taskDayOrder string
var taskDay string

// numberChange sets an optional number; Value nil clears it.
type numberChange struct {
	Value *int
}

// cardFieldChanges is what the card flags ask for; nil means unchanged, an
// empty value clears the field.
type cardFieldChanges struct {
	Card     *bool
	Parent   *string // as given; resolveTaskParent turns it into a task name
	Due      *string
	Labels   *[]string
	Order    *numberChange
	DayOrder *numberChange
	Day      *string
}

func (c cardFieldChanges) empty() bool {
	return c == cardFieldChanges{}
}

// addCardFlags registers the card fields on a command that sets them.
func addCardFlags(c *cobra.Command) {
	c.Flags().BoolVar(&taskCard, "card", false, "The user's own card on My board; needs a human task (--card=false clears it)")
	c.Flags().StringVar(&taskParent, "parent", "", "Task one level up, same project (empty string clears it)")
	c.Flags().StringVar(&taskDue, "due", "", "The day it must be done by, YYYY-MM-DD (empty string clears it)")
	c.Flags().StringVar(&taskDay, "day", "", "The day the user chose to look at it, YYYY-MM-DD, apart from --due (empty string clears it)")
	c.Flags().StringVar(&taskLabels, "labels", "", "Comma-separated labels, replacing the old ones (empty string clears them)")
	c.Flags().StringVar(&taskOrder, "order", "", "Place among its siblings, a whole number (empty string clears it)")
	c.Flags().StringVar(&taskDayOrder, "day-order", "", "Place in the list of its day, a whole number (empty string clears it)")
}

// readCardFlags validates the card flags that were given.
func readCardFlags(cmd *cobra.Command) (cardFieldChanges, error) {
	var c cardFieldChanges
	flags := cmd.Flags()
	if flags.Changed("card") {
		card := taskCard
		c.Card = &card
	}
	if flags.Changed("parent") {
		parent := strings.TrimSpace(taskParent)
		c.Parent = &parent
	}
	if flags.Changed("due") {
		due, err := parseDayFlag("--due", taskDue)
		if err != nil {
			return c, err
		}
		c.Due = due
	}
	if flags.Changed("day") {
		day, err := parseDayFlag("--day", taskDay)
		if err != nil {
			return c, err
		}
		c.Day = day
	}
	if flags.Changed("labels") {
		if strings.ContainsAny(taskLabels, "\n\r") {
			return c, newTaskError("invalid_input", "--labels must be one line")
		}
		var labels []string
		for _, label := range strings.Split(taskLabels, ",") {
			label = strings.TrimSpace(label)
			if label != "" && !containsString(labels, label) {
				labels = append(labels, label)
			}
		}
		c.Labels = &labels
	}
	var err error
	if flags.Changed("order") {
		if c.Order, err = parseNumberChange("--order", taskOrder); err != nil {
			return c, err
		}
	}
	if flags.Changed("day-order") {
		if c.DayOrder, err = parseNumberChange("--day-order", taskDayOrder); err != nil {
			return c, err
		}
	}
	return c, nil
}

// parseDayFlag checks a date flag; an empty value clears the field.
func parseDayFlag(flag, value string) (*string, error) {
	value = strings.TrimSpace(value)
	if value != "" {
		if _, err := time.Parse(taskDueLayout, value); err != nil {
			return nil, newTaskError("invalid_input", "invalid %s '%s'. Use a real date as YYYY-MM-DD", flag, value)
		}
	}
	return &value, nil
}

func parseNumberChange(flag, value string) (*numberChange, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return &numberChange{}, nil
	}
	n, err := strconv.Atoi(value)
	if err != nil {
		return nil, newTaskError("invalid_input", "invalid %s '%s'. Use a whole number", flag, value)
	}
	return &numberChange{Value: &n}, nil
}

// resolveTaskParent checks a parent reference for the task taskName and
// returns the parent's name. Another project, an unknown task, a cycle and a
// level below maxTaskLevels are refused. The caller must hold the project lock.
func resolveTaskParent(reg *registry.Registry, projectName, taskName, ref string) (string, error) {
	if ref == "" {
		return "", nil
	}
	refProject, parentRef, explicit := parseTaskRef(ref)
	if explicit && refProject != projectName {
		return "", newTaskError("project_mismatch", "parent '%s' is in project '%s', not '%s'", ref, refProject, projectName)
	}
	tasks, err := loadProjectTasks(reg, projectName)
	if err != nil {
		return "", fmt.Errorf("failed to load tasks: %w", err)
	}
	taskMap := buildTaskMap(tasks)
	parent := taskMap[parentRef]
	if parent == nil {
		return "", newTaskError("not_found", "parent task '%s' not found in project '%s'", ref, projectName)
	}
	if parent.Name == taskName {
		return "", newTaskError("invalid_input", "task '%s' cannot be its own parent", taskName)
	}
	// A new task is checked too: its name may be the parent of a task whose
	// parent was deleted.
	seen := map[string]bool{}
	for t := parent; t != nil && !seen[t.Name]; t = taskMap[t.Parent] {
		seen[t.Name] = true
		if t.Parent == taskName || (taskMap[t.Parent] != nil && taskMap[t.Parent].Name == taskName) {
			return "", newTaskError("conflict", "'%s' is already below '%s': this parent would create a cycle", parent.Name, taskName)
		}
	}
	// seen now holds the parent and everything above it.
	self := taskMap[taskName]
	if self == nil {
		self = &Task{Name: taskName, ID: computeTaskID(projectName, taskName)}
	}
	if levels := len(seen) + levelsFrom(self, tasks, map[string]bool{}); levels > maxTaskLevels {
		return "", newTaskError("conflict", "'%s' below '%s' would make %d levels: tasks go at most %d levels deep", taskName, parent.Name, levels, maxTaskLevels)
	}
	return parent.Name, nil
}

// levelsFrom counts the levels of the tree that starts at task: 1 without
// children.
func levelsFrom(task *Task, tasks []*Task, seen map[string]bool) int {
	seen[task.Name] = true
	below := 0
	for _, t := range tasks {
		if !seen[t.Name] && isChildOf(t, task) {
			below = max(below, levelsFrom(t, tasks, seen))
		}
	}
	return below + 1
}

// applyCardFields applies c to task and describes each change. The parent
// must already be resolved to a name. It refuses a card that is not for the
// human.
func applyCardFields(task *Task, c cardFieldChanges) ([]string, error) {
	var changes []string
	describe := func(what, value string) {
		if value == "" {
			changes = append(changes, what+" cleared")
		} else {
			changes = append(changes, what+" "+value)
		}
	}
	if c.Card != nil {
		task.Card = *c.Card
		if task.Card {
			changes = append(changes, "card set")
		} else {
			changes = append(changes, "card cleared")
		}
	}
	if c.Parent != nil {
		task.Parent = *c.Parent
		describe("parent", task.Parent)
	}
	if c.Due != nil {
		task.Due = *c.Due
		describe("due", task.Due)
	}
	if c.Day != nil {
		task.Day = *c.Day
		describe("day", task.Day)
	}
	if c.Labels != nil {
		task.Labels = *c.Labels
		describe("labels", strings.Join(task.Labels, ", "))
	}
	if c.Order != nil {
		task.Order = c.Order.Value
		describe("order", formatNumber(task.Order))
	}
	if c.DayOrder != nil {
		task.DayOrder = c.DayOrder.Value
		describe("day_order", formatNumber(task.DayOrder))
	}
	if task.Card && !task.Human {
		return nil, newTaskError("invalid_input", "task '%s' is a card but not for the human: a card is always a human task (add --human or clear it with --card=false)", task.Name)
	}
	return changes, nil
}

func formatNumber(n *int) string {
	if n == nil {
		return ""
	}
	return strconv.Itoa(*n)
}

// isChildOf reports whether t names parent as its parent, by name or id.
func isChildOf(t, parent *Task) bool {
	return t.Parent != "" && (t.Parent == parent.Name || t.Parent == parent.ID)
}

// childNames lists the tasks that name parent as their parent, sorted.
func childNames(parent *Task, tasks []*Task) []string {
	var names []string
	for _, t := range tasks {
		if t.Name != parent.Name && isChildOf(t, parent) {
			names = append(names, t.Name)
		}
	}
	sort.Strings(names)
	return names
}

// filterTasksByCard keeps only cards (card=true) or only other tasks.
func filterTasksByCard(tasks []*Task, card bool) []*Task {
	var filtered []*Task
	for _, t := range tasks {
		if t.Card == card {
			filtered = append(filtered, t)
		}
	}
	return filtered
}

// taskOwner says who does a task, from the two stored flags: "you" (the user's
// own card), "waits" (a step that waits on the user) or "agent".
func taskOwner(task *Task) string {
	switch {
	case task.Human && task.Card:
		return "you"
	case task.Human:
		return "waits"
	}
	return "agent"
}

// printCardFields prints the card fields that are set, for `task show`; day
// is the one the task shows (see goalSet.shownDay).
func printCardFields(task *Task, day string, dim func(a ...interface{}) string) {
	if task.Card {
		fmt.Printf("%s true\n", dim("card:"))
	}
	for _, f := range []struct{ label, value string }{
		{"parent:", task.Parent},
		{"due:", task.Due},
		{"day:", day},
		{"labels:", strings.Join(task.Labels, ", ")},
		{"order:", formatNumber(task.Order)},
		{"day_order:", formatNumber(task.DayOrder)},
	} {
		if f.value != "" {
			fmt.Printf("%s %s\n", dim(f.label), f.value)
		}
	}
}
