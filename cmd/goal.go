package cmd

import (
	"fmt"
	"reflect"
	"strings"

	"agmd/pkg/registry"

	"github.com/fatih/color"
	"github.com/spf13/cobra"
)

var (
	goalNewTitle string
	goalDay      string
)

var goalCmd = &cobra.Command{
	Use:   "goal",
	Short: "Manage a project's goals; their order is the roadmap",
	Long: `The goals of a project: Project > Goal > Task > Sub-task.

A task's goal is its feature value ('agmd task new <t> --feature <goal>'),
compared without case. A goal has a title, a place in the order of the project's
goals, and a day; it is done when all its tasks are completed. They are kept in
~/.agmd/task/<project>/goals/<goal>.md. A feature nobody made a goal of is listed
too, without an order, after those that have one.

Tasks filed without a goal go to 'miscellaneous', which is made when first
needed and is always last.

While a goal is on a day, its tasks show no day of their own.

  list [--all]                 the open goals in order (--all: the done ones too)
  show GOAL                    one goal with its tasks
  new GOAL [--title T] [--day YYYY-MM-DD]   a new goal, placed last
  update GOAL [--title T] [--day D]         --day "" clears it
  move GOAL up|down|first|last
  move GOAL before|after OTHER

Project = main repo folder name; override with --project or --repo-path.
--json on every command. Exit codes as for 'agmd task'.

Examples:
  agmd goal new v1-launch --title "V1 launch"
  agmd goal move v1-launch before quiz-builder
  agmd goal update v1-launch --day 2027-01-15
  agmd goal list --project agents --json`,
	PersistentPreRun: func(cmd *cobra.Command, args []string) {
		cmd.SilenceUsage = true
		cmd.SilenceErrors = true
	},
}

var goalListCmd = &cobra.Command{
	Use:     "list",
	Aliases: []string{"ls"},
	Short:   "List the project's goals in order",
	Args:    cobra.NoArgs,
	RunE:    runGoalList,
}

var goalShowCmd = &cobra.Command{
	Use:               "show <goal>",
	Short:             "Show a goal with its tasks",
	Args:              cobra.ExactArgs(1),
	ValidArgsFunction: completeGoalName,
	RunE:              runGoalShow,
}

var goalNewCmd = &cobra.Command{
	Use:   "new <goal>",
	Short: "Make a goal, placed last",
	Long: `Make a goal, placed last (before miscellaneous). The name is the feature value
of its tasks; a feature already in use becomes a goal with its tasks in it.

Example:
  agmd goal new v1-launch --title "V1 launch"`,
	Args: cobra.ExactArgs(1),
	RunE: runGoalNew,
}

var goalUpdateCmd = &cobra.Command{
	Use:               "update <goal>",
	Short:             "Change a goal's title or day",
	Args:              cobra.ExactArgs(1),
	ValidArgsFunction: completeGoalName,
	RunE:              runGoalUpdate,
}

var goalMoveCmd = &cobra.Command{
	Use:   "move <goal> up|down|first|last | before|after <other>",
	Short: "Change a goal's place in the roadmap",
	Long: `Change a goal's place in the roadmap. up and down pass the next open goal;
done goals in between are skipped. miscellaneous is always last.

Goals that had no order yet get one as far as the move needs it.`,
	Args:              cobra.RangeArgs(2, 3),
	ValidArgsFunction: completeGoalName,
	RunE:              runGoalMove,
}

func init() {
	rootCmd.AddCommand(goalCmd)
	goalCmd.AddCommand(goalListCmd, goalShowCmd, goalNewCmd, goalUpdateCmd, goalMoveCmd)
	goalCmd.PersistentFlags().StringVar(&taskProject, "project", "", "Project name (stable selector, overrides automatic resolution)")
	goalCmd.PersistentFlags().StringVar(&taskRepoPath, "repo-path", "", "Resolve project from this repository path (worktree-aware)")
	goalCmd.PersistentFlags().BoolVar(&taskJSON, "json", false, "Output machine-readable JSON")
	goalListCmd.Flags().BoolVarP(&taskAll, "all", "a", false, "Include goals that are done")
	for _, c := range []*cobra.Command{goalNewCmd, goalUpdateCmd} {
		c.Flags().StringVar(&goalNewTitle, "title", "", "The goal's title (default: made from its name)")
		c.Flags().StringVar(&goalDay, "day", "", "The day it is put on, YYYY-MM-DD (empty string clears it)")
	}
}

type goalJSONItem struct {
	Name      string    `json:"name"`
	Project   string    `json:"project"`
	Title     string    `json:"title"`
	Order     *int      `json:"order,omitempty"`
	Day       string    `json:"day"`
	Done      bool      `json:"done"`
	Counts    webCounts `json:"counts"`
	CreatedAt string    `json:"created_at,omitempty"`
	UpdatedAt string    `json:"updated_at,omitempty"`
}

type goalMutationJSONPayload struct {
	OK      bool         `json:"ok"`
	Action  string       `json:"action"`
	Project string       `json:"project"`
	Goal    goalJSONItem `json:"goal"`
}

func goalToJSONItem(projectName string, goal *Goal, taskMap map[string]*Task) goalJSONItem {
	item := goalJSONItem{
		Name: goal.Name, Project: projectName, Title: goal.Title, Order: goal.Order, Day: goal.Day,
		Done: goal.done(), CreatedAt: goal.CreatedAt, UpdatedAt: goal.UpdatedAt,
	}
	for _, t := range goal.Tasks {
		item.Counts.Total++
		switch computeTaskStatus(t, taskMap) {
		case StatusReady:
			item.Counts.Ready++
		case StatusBlocked:
			item.Counts.Blocked++
		case StatusInProgress:
			item.Counts.InProgress++
		case StatusCompleted:
			item.Counts.Completed++
		}
	}
	return item
}

// goalContext resolves the project and loads its tasks and goals. With lock
// it holds the project lock until unlock is called, and a goal file that cannot
// be read is an error: writing beside it could lose what it says.
func goalContext(lock bool) (reg *registry.Registry, set *goalSet, taskMap map[string]*Task, unlock func(), err error) {
	unlock = func() {}
	if reg, err = registry.New(); err != nil {
		return nil, nil, nil, unlock, fmt.Errorf("failed to load registry: %w", err)
	}
	projectName, err := getProjectName()
	if err != nil {
		return nil, nil, nil, unlock, err
	}
	if lock {
		if unlock, err = lockProject(reg, projectName); err != nil {
			return nil, nil, nil, func() {}, err
		}
	}
	tasks, err := loadProjectTasks(reg, projectName)
	if err != nil {
		return nil, nil, nil, unlock, fmt.Errorf("failed to load tasks: %w", err)
	}
	if lock {
		if set, err = loadGoals(reg, projectName, tasks); err != nil {
			return nil, nil, nil, unlock, fmt.Errorf("failed to load goals: %w", err)
		}
	} else {
		set = readGoals(reg, projectName, tasks)
	}
	return reg, set, buildTaskMap(tasks), unlock, nil
}

func (s *goalSet) mustFind(name string) (*Goal, error) {
	if goal := s.find(name); goal != nil {
		return goal, nil
	}
	return nil, newTaskError("not_found", "goal '%s' not found in project '%s'", name, s.project)
}

// readGoalFlags validates --title and --day; nil means not given.
func readGoalFlags(cmd *cobra.Command) (title, day *string, err error) {
	if cmd.Flags().Changed("title") {
		t := strings.TrimSpace(goalNewTitle)
		if t == "" || strings.ContainsAny(t, "\n\r") {
			return nil, nil, newTaskError("invalid_input", "--title must be one line and not empty")
		}
		title = &t
	}
	if cmd.Flags().Changed("day") {
		if day, err = parseDayFlag("--day", goalDay); err != nil {
			return nil, nil, err
		}
	}
	return title, day, nil
}

func runGoalList(cmd *cobra.Command, args []string) error {
	_, set, taskMap, _, err := goalContext(false)
	if err != nil {
		return err
	}
	items := []goalJSONItem{}
	for _, goal := range set.goals {
		if taskAll || !goal.done() {
			items = append(items, goalToJSONItem(set.project, goal, taskMap))
		}
	}
	if taskJSON {
		return printJSON(struct {
			Project string         `json:"project"`
			Goals   []goalJSONItem `json:"goals"`
		}{set.project, items})
	}
	if len(items) == 0 {
		fmt.Printf("No goals in project '%s'\n", set.project)
		return nil
	}
	for _, item := range items {
		place := "-"
		if item.Order != nil {
			place = formatNumber(item.Order)
		}
		fmt.Printf("%3s  %s\n", place, formatGoalLine(item))
	}
	return nil
}

// formatGoalLine: "v1-launch  V1 launch  3/5 done  day 2027-01-15".
func formatGoalLine(item goalJSONItem) string {
	dim := color.New(color.Faint).SprintFunc()
	line := fmt.Sprintf("%s  %s  %s", item.Name, item.Title, dim(fmt.Sprintf("%d/%d done", item.Counts.Completed, item.Counts.Total)))
	if item.Done {
		line += " ✓"
	}
	if item.Day != "" {
		line += "  " + color.New(color.FgCyan).Sprint("day "+item.Day)
	}
	return line
}

func runGoalShow(cmd *cobra.Command, args []string) error {
	reg, set, taskMap, _, err := goalContext(false)
	if err != nil {
		return err
	}
	goal, err := set.mustFind(args[0])
	if err != nil {
		return err
	}
	assignments, err := loadTaskAssignments(reg, set.project)
	if err != nil {
		return fmt.Errorf("failed to load assignments: %w", err)
	}
	tasks := sortTasksInGoal(goal.Tasks, taskMap)
	item := goalToJSONItem(set.project, goal, taskMap)
	if taskJSON {
		return printJSON(struct {
			taskListJSONPayload
			Goal goalJSONItem `json:"goal"`
		}{buildTaskListJSON(set.project, goal.Name, tasks, taskMap, assignments, set, false), item})
	}
	dim := color.New(color.Faint).SprintFunc()
	fmt.Println(formatGoalLine(item))
	if item.Order != nil {
		fmt.Printf("%s %s\n", dim("order:"), formatNumber(item.Order))
	}
	for _, t := range tasks {
		fmt.Printf("  [%s] %s  %s\n", computeTaskStatus(t, taskMap), t.Name, t.Subject)
	}
	return nil
}

func runGoalNew(cmd *cobra.Command, args []string) error {
	name := strings.TrimSpace(args[0])
	if err := validateGoalName(name); err != nil {
		return err
	}
	title, day, err := readGoalFlags(cmd)
	if err != nil {
		return err
	}
	reg, set, taskMap, unlock, err := goalContext(true)
	defer unlock()
	if err != nil {
		return err
	}
	goal := set.find(name)
	if goal == nil {
		goal = &Goal{Name: name, Title: goalTitle(name)}
		set.add(goal)
	}
	if goal.Stored {
		return newTaskError("invalid_input", "goal '%s' already exists in project '%s'", goal.Name, set.project)
	}
	goal.CreatedAt = taskTimestamp(taskNow())
	if title != nil {
		goal.Title = *title
	}
	if day != nil {
		goal.Day = *day
	}
	changed := []*Goal{goal}
	if !goal.isMisc() {
		if changed, err = set.place(goal, "last", nil); err != nil {
			return err
		}
	}
	if err := saveGoals(reg, set, goal, changed, "goal.created", nil); err != nil {
		return err
	}
	return printGoalMutation(set.project, "new", "Created", goal, taskMap)
}

func runGoalUpdate(cmd *cobra.Command, args []string) error {
	title, day, err := readGoalFlags(cmd)
	if err != nil {
		return err
	}
	if title == nil && day == nil {
		return newTaskError("invalid_input", "specify at least one of --title or --day")
	}
	reg, set, taskMap, unlock, err := goalContext(true)
	defer unlock()
	if err != nil {
		return err
	}
	goal, err := set.mustFind(args[0])
	if err != nil {
		return err
	}
	if err := validateGoalName(goal.Name); err != nil {
		return err // a feature in use may be no file name
	}
	before := goalSnapshot(goal)
	if title != nil {
		goal.Title = *title
	}
	if day != nil {
		goal.Day = *day
	}
	if !reflect.DeepEqual(before, goalSnapshot(goal)) || !goal.Stored {
		if err := saveGoals(reg, set, goal, []*Goal{goal}, "goal.updated", before); err != nil {
			return err
		}
	}
	return printGoalMutation(set.project, "update", "Updated", goal, taskMap)
}

func runGoalMove(cmd *cobra.Command, args []string) error {
	where := args[1]
	switch where {
	case "before", "after":
		if len(args) != 3 {
			return newTaskError("invalid_input", "'%s' needs the other goal: agmd goal move %s %s <other>", where, args[0], where)
		}
	case "up", "down", "first", "last":
		if len(args) != 2 {
			return newTaskError("invalid_input", "'%s' takes no other goal", where)
		}
	default:
		return newTaskError("invalid_input", "invalid place '%s'. Use: up, down, first, last, before <other> or after <other>", where)
	}
	reg, set, taskMap, unlock, err := goalContext(true)
	defer unlock()
	if err != nil {
		return err
	}
	goal, err := set.mustFind(args[0])
	if err != nil {
		return err
	}
	var other *Goal
	if len(args) == 3 {
		if other, err = set.mustFind(args[2]); err != nil {
			return err
		}
	}
	before := goalSnapshot(goal)
	changed, err := set.place(goal, where, other)
	if err != nil {
		return err
	}
	if err := saveGoals(reg, set, goal, changed, "goal.moved", before); err != nil {
		return err
	}
	return printGoalMutation(set.project, "move", "Moved", goal, taskMap)
}

func printGoalMutation(projectName, action, verb string, goal *Goal, taskMap map[string]*Task) error {
	item := goalToJSONItem(projectName, goal, taskMap)
	if taskJSON {
		return printJSON(goalMutationJSONPayload{OK: true, Action: action, Project: projectName, Goal: item})
	}
	place := ""
	if goal.Order != nil {
		place = " (order " + formatNumber(goal.Order) + ")"
	}
	fmt.Printf("%s %s goal '%s'%s\n", color.New(color.FgGreen).Sprint("✓"), verb, goal.Name, place)
	return nil
}

// completeGoalName completes a goal's name, and the other goal of `move`.
func completeGoalName(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	none := cobra.ShellCompDirectiveNoFileComp
	move := cmd.Name() == "move"
	if len(args) == 1 && move {
		return []string{"up", "down", "first", "last", "before", "after"}, none
	}
	if len(args) > 0 && !(len(args) == 2 && move) {
		return nil, none
	}
	_, set, _, _, err := goalContext(false)
	if err != nil {
		return nil, none
	}
	var names []string
	for _, g := range set.goals {
		if strings.HasPrefix(g.Name, toComplete) {
			names = append(names, g.Name)
		}
	}
	return names, none
}
