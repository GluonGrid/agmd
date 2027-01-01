package cmd

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"agmd/pkg/registry"

	"github.com/fatih/color"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

// Task represents a task with its metadata
type Task struct {
	Name      string   `yaml:"-"`
	ID        string   `yaml:"id,omitempty"`
	Subject   string   `yaml:"subject"`
	Status    string   `yaml:"status"`
	Priority  int      `yaml:"priority,omitempty"` // 0-4 (P0=critical, P4=backlog)
	Type      string   `yaml:"type,omitempty"`     // bug, feature, task, chore
	Feature   string   `yaml:"feature,omitempty"`
	DependsOn []string `yaml:"depends_on"`
	Human     bool     `yaml:"human,omitempty"` // a step only the human can do; never handed to agents
	// Check is a shell command for a human task: exit 0 means the step is
	// done, and `task check` completes the task (see task_check.go).
	Check string `yaml:"check,omitempty"`
	// Run holds free string settings for starting a worker on the task
	// (profile, model, effort, ...); see task_run_fields.go.
	Run map[string]string `yaml:"run,omitempty"`
	// Card marks the user's own card (always a human task). Parent is the
	// task one level up in the same project, Due the day it must be done by, Day
	// the day the user chose to look at it, Order and DayOrder its place among
	// its siblings and in its day; see task_card.go.
	Card     bool     `yaml:"card,omitempty"`
	Parent   string   `yaml:"parent,omitempty"`
	Due      string   `yaml:"due,omitempty"`
	Day      string   `yaml:"day,omitempty"`
	Labels   []string `yaml:"labels,omitempty"`
	Order    *int     `yaml:"order,omitempty"`
	DayOrder *int     `yaml:"day_order,omitempty"`
	// ReplacedBy names the task that replaced this one; Replaces lists the
	// tasks this one replaced (see task_replace.go).
	ReplacedBy string   `yaml:"replaced_by,omitempty"`
	Replaces   []string `yaml:"replaces,omitempty"`
	// Timestamps are RFC 3339 UTC strings. Tasks written before they existed
	// have none; leave them empty rather than inventing values.
	CreatedAt   string `yaml:"created_at,omitempty"`
	UpdatedAt   string `yaml:"updated_at,omitempty"`
	CompletedAt string `yaml:"completed_at,omitempty"`
	// CompletionCountsAt is set by `task status completed --hold`: before
	// this time the completion does not release dependents (see
	// dependencySatisfied).
	CompletionCountsAt string `yaml:"completion_counts_at,omitempty"`
	Content            string `yaml:"-"`
	FilePath           string `yaml:"-"`
	ProjectName        string `yaml:"-"`
}

// Valid task types
var validTaskTypes = map[string]bool{
	"bug":     true,
	"feature": true,
	"task":    true,
	"chore":   true,
}

// Valid stored task statuses (computed statuses like "ready"/"blocked" are derived).
var validTaskStatuses = map[string]bool{
	"pending":     true,
	"in_progress": true,
	"completed":   true,
}

// ComputedStatus represents the computed status of a task
type ComputedStatus string

const (
	StatusReady      ComputedStatus = "ready"
	StatusBlocked    ComputedStatus = "blocked"
	StatusInProgress ComputedStatus = "in_progress"
	StatusCompleted  ComputedStatus = "completed"
)

// Shared flags for task subcommands
var taskProject string
var taskRepoPath string
var taskJSON bool
var taskFeature string
var taskAll bool
var taskForce bool
var taskContent string
var taskBlockedBy string
var taskDependsOn string
var taskNoEditor bool
var taskRaw bool
var taskStatus string
var taskTree bool
var taskPriority int
var taskType string
var taskFilterPriority string
var taskFilterType string
var taskWorkflowID string
var taskWorktreePath string
var taskUnassignAll bool
var taskHuman bool
var taskCheck string
var taskNoHuman bool
var taskSort string

type taskAssignment struct {
	TaskID       string `json:"task_id"`
	TaskName     string `json:"task_name"`
	WorkflowID   string `json:"workflow_id"`
	WorktreePath string `json:"worktree_path,omitempty"`
	UpdatedAt    string `json:"updated_at"`
}

type codedTaskError struct {
	Code     string
	Message  string
	ExitCode int
}

func (e *codedTaskError) Error() string {
	return e.Message
}

func (e *codedTaskError) ErrorCode() string {
	return e.Code
}

func (e *codedTaskError) ExitStatus() int {
	if e.ExitCode <= 0 {
		return 1
	}
	return e.ExitCode
}

func newTaskError(code, format string, args ...interface{}) error {
	exitCode := 1
	switch code {
	case "invalid_input":
		exitCode = 2
	case "not_found":
		exitCode = 3
	case "project_mismatch", "completed":
		exitCode = 4
	case "invalid_transition", "rule_refused", "forbidden":
		exitCode = 5
	case "conflict":
		exitCode = 6
	}
	return &codedTaskError{
		Code:     code,
		Message:  fmt.Sprintf(format, args...),
		ExitCode: exitCode,
	}
}

func printJSON(payload interface{}) error {
	encoder := json.NewEncoder(os.Stdout)
	return encoder.Encode(payload)
}

var taskCmd = &cobra.Command{
	Use:   "task",
	Short: "Manage project tasks",
	// Arguments are valid once this runs, so later failures are runtime
	// errors: print the error alone, not the usage text, to keep agent
	// output short.
	// Execute prints the error itself (as JSON with --json), so cobra must not.
	PersistentPreRun: func(cmd *cobra.Command, args []string) {
		cmd.SilenceUsage = true
		cmd.SilenceErrors = true
	},
	Long: `Task board for agents and humans. Read this once per session.

Tasks: ~/.agmd/task/<project>/<name>.md. Project = main repo folder name
(worktrees share it); override with --project or --repo-path.
Refer to a task by name or id. Priority -p 0-4 (P0 critical, P2 default).
Type -t bug|feature|task|chore. Status pending|in_progress|completed;
computed: ready, blocked (unfinished dependency), in_progress, completed.

Commands:
  read          list [--all --status S --feature F --human|--no-human --tree]
                show <t> [--raw], show --all, next (peek)
  create        new <t> --content "..." [--subject S -p N -t T --feature F]
  change        update <t> [--content|--content-file|--subject|-p|-t|--feature]
  dependencies  dep add <t> <dep>, dep remove <t> <dep>
  lifecycle     next --claim, heartbeat, comment, status, unassign,
                reopen, replace, move, delete, clean
  human tasks   new <t> --human [--check CMD], list --human, check
  cards         new <t> --human --card [--parent T --due D --day D], list --card
  goals         --feature is the goal (none: miscellaneous); agmd goal --help
  checks        check (human-task checks), lint [--all] (forgotten or
                mislabelled; open tasks only unless --all)
  other         assign, emoji, web

Change a task: one 'update' call sets any mix of text and fields under the
project lock. Completed tasks need --force. Never edit task files by hand.

Dependencies: 'dep add <t> <dep>' makes <t> wait for <dep> (cycles refused);
'dep remove <t> <dep>' drops it. A blocked task is never handed out.
'new <t> --depends-on a,b' sets them at creation.

Claiming: 'next --claim --workflow-id W' atomically claims the best ready
task, or resumes the one W holds. Claims idle over 2h ($AGMD_CLAIM_TTL) can
be taken over: keep them alive with 'heartbeat [<t>] --workflow-id W' or
'comment <t> "..." --author W'. Finish: 'status <t> completed'. Give up:
'unassign <t>' (back to pending).

Human tasks (--human) are never handed to agents. 'check' runs their --check
commands and completes those that exit 0.

Undo: 'reopen <t>' undoes a completion while no dependent is claimed or
done; 'status <t> completed --hold 2m' delays releasing dependents.
'replace <old> --by <new>' closes <old> and moves its dependents to <new>.
'move <t> --to-project P' keeps id and comments; refused with dependencies.
'comment <t> --delete N' deletes comment #N (yours, or --force).
History: every change is journaled; 'agmd log list --task <p>/<t>'.

JSON: --json on every command; errors are one JSON line on stderr.
Exit codes: 0 ok, 1 other, 2 invalid_input, 3 not_found (also: nothing to
claim), 4 project_mismatch or completed (comment on a completed task,
only with AGMD_COMPLETED_COMMENT=refuse), 5 invalid_transition, 6 conflict.

Examples:
  agmd task next --claim --workflow-id W --json | jq -r .task.name
  agmd task update fix-auth -p 0 --content "Repro: ..." --json
  agmd task new deploy --content "Deploy" && agmd task dep add deploy fix-auth
  agmd task list --json | jq '.tasks[] | {name, computed_status, dependencies}'

Aliases (compatibility, prefer the names above): edit = update,
blocked-by = dep add, unblock = dep remove, new --blocked-by = --depends-on.
Details: agmd task <command> --help`,
}

var taskListCmd = &cobra.Command{
	Use:     "list",
	Aliases: []string{"ls"},
	Short:   "List tasks for current project",
	Long: `List tasks for the current project, auto-sorted by priority then status.

Tasks are sorted: P0 → P4, then ready → in_progress → blocked → completed.
Use --sort age to list the oldest-created tasks first instead.
Completed tasks are hidden by default (use --all to show).

Filters:
  --feature     Filter by feature/session
  --status      Filter by computed status (ready, blocked, in_progress, completed)
  --priority    Filter by priority (0-4 or P0-P4)
  --type        Filter by type (bug, feature, task, chore)
  --card        Only the user's own cards (--no-card hides them)

Examples:
  agmd task list                            # List active tasks
  agmd task ls                              # Same (alias)
  agmd task list --all                      # Include completed tasks
  agmd task list --feature auth             # Only tasks for "auth" feature
  agmd task list --status ready             # Only ready tasks
  agmd task list --priority 0               # Only critical tasks (P0)
  agmd task list --type bug                 # Only bugs
  agmd task list --type bug --priority 0    # Critical bugs only
  agmd task list --tree                     # Show dependency tree
  agmd task list --json --tree              # JSON with dependency edges
  agmd task list --sort age                 # Oldest tasks first
  agmd task list --card --json              # The user's own cards, as JSON
  agmd task list --project myproj           # List tasks for specific project`,
	RunE: runTaskList,
}

var taskNewCmd = &cobra.Command{
	Use:   "new <name>",
	Short: "Create a new task",
	Long: `Create a new task for the current project.

Priority levels: 0=critical, 1=high, 2=medium (default), 3=low, 4=backlog
Task types: bug, feature, task (default), chore

The subject is the title every screen shows; without --subject it is the first
sentence of the text. --feature is the task's goal (see 'agmd goal'). Without
it a task with a --parent goes into its parent's goal, any other into
'miscellaneous', which is made when first needed.

Dependencies are added with 'agmd task dep add'. --blocked-by (or its
synonym --depends-on) is a compatibility shorthand that sets them at creation,
in the same step: use it when the task must never be ready without them.

--card marks the user's own card on My board; it needs --human. --parent
<task> (same project, cycles refused), --due YYYY-MM-DD, --day YYYY-MM-DD
(the day the user wants it on; hidden while its goal has a day), --labels a,b,
--order N and --day-order N may be set on any task.

Examples:
  agmd task new setup-db --content "Set up database"
  agmd task new fix-auth -t bug -p 0 --content "Critical auth bug"
  agmd task new add-dark-mode -t feature -p 2 --content "Add dark mode"
  agmd task new create-api --content "Create API" && agmd task dep add create-api setup-db
  agmd task new deploy --blocked-by merge-pr --content "Deploy"   # blocked from the start
  agmd task new setup-db --feature auth --content "Set up auth DB"
  agmd task new merge-pr --human --check "gh pr view 12 --json state -q .state | grep -qx MERGED"
  agmd task new pick-colours --human --card --parent website --due 2027-01-15 --labels design
  echo "Task description" | agmd task new setup-db`,
	Args: cobra.ExactArgs(1),
	RunE: runTaskNew,
}

var taskShowCmd = &cobra.Command{
	Use:   "show <task-id-or-name>",
	Short: "Show task content",
	Long: `Display the content of a task.

Examples:
  agmd task show setup-db                       # Show single task
  agmd task show setup-db --raw                 # Include frontmatter
  agmd task show --all                          # Show all tasks for project
  agmd task show --all --feature auth           # Show all tasks for feature
  agmd task show --all --project myproj         # Show all tasks for specific project`,
	ValidArgsFunction: completeTaskName,
	RunE:              runTaskShow,
}

var taskDeleteCmd = &cobra.Command{
	Use:     "delete <task-id-or-name>",
	Aliases: []string{"del", "rm"},
	Short:   "Delete a task",
	Long: `Delete a task from the current project.

A task that is the parent of others is refused with "conflict" (status 6):
delete its children or clear their parent first (update <child> --parent "").
Tasks that depended on the deleted task no longer wait for it.

Examples:
  agmd task delete setup-db             # Delete with confirmation
  agmd task rm setup-db                 # Same (alias)
  agmd task delete setup-db --force     # Skip confirmation
  agmd task delete setup-db --project x # Delete from specific project`,
	Args:              cobra.ExactArgs(1),
	ValidArgsFunction: completeTaskName,
	RunE:              runTaskDelete,
}

var taskStatusCmd = &cobra.Command{
	Use:   "status <task-id-or-name> <status>",
	Short: "Update task status",
	Long: `Update the status of a task.

Valid statuses: pending, in_progress, completed

A completed task cannot change status again; 'agmd task reopen' undoes a
completion while nothing was built on it. With --hold (e.g. 10s, 2m, max 1h)
the task is completed at once, but its dependents stay blocked until the hold
has passed, so a mis-tap can be reopened before any agent claims them.

Examples:
  agmd task status setup-db pending
  agmd task status setup-db in_progress
  agmd task status setup-db completed
  agmd task status merge-pr completed --hold 2m`,
	Args:              cobra.ExactArgs(2),
	ValidArgsFunction: completeTaskStatus,
	RunE:              runTaskStatus,
}

var taskCleanCmd = &cobra.Command{
	Use:   "clean",
	Short: "Delete all completed tasks",
	Long: `Delete all completed tasks for the current project.

This permanently removes all tasks with status "completed", except a parent
that still has a child which is not deleted; it is named as kept.
Use --force to skip the confirmation prompt.

Examples:
  agmd task clean                # Delete completed tasks (with confirmation)
  agmd task clean --force        # Skip confirmation`,
	RunE: runTaskClean,
}

var taskAssignCmd = &cobra.Command{
	Use:               "assign <task-id-or-name>",
	Short:             "Assign a task to a workflow",
	Args:              cobra.ExactArgs(1),
	ValidArgsFunction: completeTaskName,
	RunE:              runTaskAssign,
}

var taskUnassignCmd = &cobra.Command{
	Use:   "unassign [task-id-or-name]",
	Short: "Release task claims (in_progress tasks go back to pending)",
	Args: func(cmd *cobra.Command, args []string) error {
		if taskUnassignAll {
			if len(args) != 0 {
				return newTaskError("invalid_input", "do not pass a task argument when using --all")
			}
			if strings.TrimSpace(taskWorkflowID) == "" {
				return newTaskError("invalid_input", "--workflow-id is required with --all")
			}
			return nil
		}
		if len(args) != 1 {
			return newTaskError("invalid_input", "specify a task id/name or use --workflow-id <id> --all")
		}
		if strings.TrimSpace(taskWorkflowID) != "" {
			return newTaskError("invalid_input", "--workflow-id can only be used with --all")
		}
		return nil
	},
	ValidArgsFunction: completeTaskName,
	RunE:              runTaskUnassign,
}

func init() {
	rootCmd.AddCommand(taskCmd)
	taskCmd.AddCommand(taskListCmd)
	taskCmd.AddCommand(taskNewCmd)
	taskCmd.AddCommand(taskShowCmd)
	taskCmd.AddCommand(taskDeleteCmd)
	taskCmd.AddCommand(taskStatusCmd)
	taskCmd.AddCommand(taskCleanCmd)
	taskCmd.AddCommand(taskAssignCmd)
	taskCmd.AddCommand(taskUnassignCmd)
	taskCmd.PersistentFlags().BoolVar(&taskJSON, "json", false, "Output machine-readable JSON")
	// 'agmd task --help' is the one-screen agent reference: print the Long
	// text alone, without cobra's generated command list, which repeats it.
	// Subcommands keep the default help.
	defaultHelp := taskCmd.HelpFunc()
	taskCmd.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		if cmd != taskCmd {
			defaultHelp(cmd, args)
			return
		}
		fmt.Fprintln(cmd.OutOrStdout(), cmd.Long)
	})

	// Add --project/--repo-path and --feature flags to subcommands that need them
	taskListCmd.Flags().StringVar(&taskProject, "project", "", "Project name (stable selector, overrides automatic resolution)")
	taskListCmd.Flags().StringVar(&taskRepoPath, "repo-path", "", "Resolve project from this repository path (worktree-aware)")
	taskListCmd.Flags().StringVar(&taskFeature, "feature", "", "Filter tasks by feature")
	taskListCmd.Flags().BoolVarP(&taskAll, "all", "a", false, "Include completed tasks")
	taskListCmd.Flags().StringVar(&taskStatus, "status", "", "Filter by computed status (ready, blocked, in_progress, completed)")
	taskListCmd.RegisterFlagCompletionFunc("status", completeListStatusFlag)
	taskListCmd.Flags().BoolVar(&taskTree, "tree", false, "Show dependency tree visualization (with --json: add dependency edges)")
	taskListCmd.Flags().StringVarP(&taskFilterPriority, "priority", "p", "", "Filter by priority (0-4 or P0-P4)")
	taskListCmd.Flags().StringVarP(&taskFilterType, "type", "t", "", "Filter by type (bug, feature, task, chore)")
	taskListCmd.Flags().BoolVar(&taskHuman, "human", false, "Only show tasks for the human")
	taskListCmd.Flags().BoolVar(&taskNoHuman, "no-human", false, "Hide tasks for the human")
	taskListCmd.Flags().BoolVar(&taskCard, "card", false, "Only show the user's own cards")
	taskListCmd.Flags().BoolVar(&taskNoCard, "no-card", false, "Hide the user's own cards")
	taskListCmd.Flags().StringVar(&taskSort, "sort", "priority", "Sort order: priority (P0 first, then status) or age (oldest created first)")
	taskListCmd.RegisterFlagCompletionFunc("priority", completePriorityFlag)
	taskListCmd.RegisterFlagCompletionFunc("type", completeTypeFlag)

	taskNewCmd.Flags().StringVar(&taskProject, "project", "", "Project name (stable selector, overrides automatic resolution)")
	taskNewCmd.Flags().StringVar(&taskRepoPath, "repo-path", "", "Resolve project from this repository path (worktree-aware)")
	taskNewCmd.Flags().StringVar(&taskFeature, "feature", "", "The task's goal (default: its parent's, else miscellaneous)")
	taskNewCmd.Flags().StringVar(&taskUpdateSubject, "subject", "", "Title (default: the first sentence of the text)")
	taskNewCmd.Flags().StringVar(&taskContent, "content", "", "Task content/description")
	taskNewCmd.Flags().StringVar(&taskBlockedBy, "blocked-by", "", "Comma-separated list of task dependencies (compatibility; prefer 'task dep add')")
	taskNewCmd.Flags().StringVar(&taskDependsOn, "depends-on", "", "Synonym of --blocked-by (compatibility)")
	taskNewCmd.Flags().BoolVar(&taskNoEditor, "no-editor", false, "Don't open editor after creating")
	taskNewCmd.Flags().IntVarP(&taskPriority, "priority", "p", 2, "Priority (0=critical, 1=high, 2=medium, 3=low, 4=backlog)")
	taskNewCmd.Flags().StringVarP(&taskType, "type", "t", "task", "Type (bug, feature, task, chore)")
	taskNewCmd.Flags().BoolVar(&taskHuman, "human", false, "A step only the human can do; agents never claim it")
	taskNewCmd.Flags().StringVar(&taskCheck, "check", "", "With --human: shell command whose exit 0 means the step is done (see 'task check')")
	taskNewCmd.Flags().StringArrayVar(&taskSetFields, "set", nil, "Set a run field, run.<key>=<value> (repeatable)")
	addCardFlags(taskNewCmd)
	taskNewCmd.RegisterFlagCompletionFunc("priority", completePriorityFlag)
	taskNewCmd.RegisterFlagCompletionFunc("type", completeTypeFlag)

	taskShowCmd.Flags().StringVar(&taskProject, "project", "", "Project name (stable selector, overrides automatic resolution)")
	taskShowCmd.Flags().StringVar(&taskRepoPath, "repo-path", "", "Resolve project from this repository path (worktree-aware)")
	taskShowCmd.Flags().StringVar(&taskFeature, "feature", "", "Filter tasks by feature")
	taskShowCmd.Flags().BoolVarP(&taskAll, "all", "a", false, "Show all tasks for project")
	taskShowCmd.Flags().BoolVar(&taskRaw, "raw", false, "Include frontmatter in output")

	taskDeleteCmd.Flags().StringVar(&taskProject, "project", "", "Project name (stable selector, overrides automatic resolution)")
	taskDeleteCmd.Flags().StringVar(&taskRepoPath, "repo-path", "", "Resolve project from this repository path (worktree-aware)")
	taskDeleteCmd.Flags().BoolVarP(&taskForce, "force", "f", false, "Skip confirmation prompt")

	taskStatusCmd.Flags().StringVar(&taskProject, "project", "", "Project name (stable selector, overrides automatic resolution)")
	taskStatusCmd.Flags().StringVar(&taskRepoPath, "repo-path", "", "Resolve project from this repository path (worktree-aware)")

	taskCleanCmd.Flags().StringVar(&taskProject, "project", "", "Project name (stable selector, overrides automatic resolution)")
	taskCleanCmd.Flags().StringVar(&taskRepoPath, "repo-path", "", "Resolve project from this repository path (worktree-aware)")
	taskCleanCmd.Flags().BoolVarP(&taskForce, "force", "f", false, "Skip confirmation prompt")

	taskAssignCmd.Flags().StringVar(&taskProject, "project", "", "Project name (stable selector, overrides automatic resolution)")
	taskAssignCmd.Flags().StringVar(&taskRepoPath, "repo-path", "", "Resolve project from this repository path (worktree-aware)")
	taskAssignCmd.Flags().StringVar(&taskWorkflowID, "workflow-id", "", "Workflow identifier for this assignment")
	taskAssignCmd.Flags().StringVar(&taskWorktreePath, "worktree-path", "", "Optional worktree path metadata")
	taskAssignCmd.Flags().BoolVar(&taskForce, "force", false, "Take over a task already assigned to another workflow")
	taskAssignCmd.MarkFlagRequired("workflow-id") //nolint:errcheck

	taskUnassignCmd.Flags().StringVar(&taskProject, "project", "", "Project name (stable selector, overrides automatic resolution)")
	taskUnassignCmd.Flags().StringVar(&taskRepoPath, "repo-path", "", "Resolve project from this repository path (worktree-aware)")
	taskUnassignCmd.Flags().StringVar(&taskWorkflowID, "workflow-id", "", "Workflow identifier to unassign from all tasks (requires --all)")
	taskUnassignCmd.Flags().BoolVar(&taskUnassignAll, "all", false, "Unassign all tasks matching --workflow-id")
}

// getProjectName returns the project name from explicit selector or repository path.
func getProjectName() (string, error) {
	if taskProject != "" {
		if err := validateName("project", taskProject); err != nil {
			return "", err
		}
		return taskProject, nil
	}

	targetPath := taskRepoPath
	explicitRepoPath := taskRepoPath != ""
	if targetPath == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("failed to get current directory: %w", err)
		}
		targetPath = cwd
	}

	canonicalRepoPath, err := resolveCanonicalRepoPath(targetPath)
	if err != nil {
		if explicitRepoPath {
			return "", newTaskError("invalid_input", "invalid --repo-path '%s': %v", taskRepoPath, err)
		}
		absPath, absErr := filepath.Abs(targetPath)
		if absErr != nil {
			return "", fmt.Errorf("failed to resolve project path '%s': %w", targetPath, absErr)
		}
		return filepath.Base(absPath), nil
	}
	return filepath.Base(canonicalRepoPath), nil
}

// resolveCanonicalRepoPath resolves path to canonical repo root.
// In worktrees, this maps to the main repo path from git common dir.
func resolveCanonicalRepoPath(path string) (string, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}

	commonDir, err := gitRevParse(absPath, "--path-format=absolute", "--git-common-dir")
	if err == nil && commonDir != "" {
		normalized := filepath.Clean(commonDir)
		if filepath.Base(normalized) == ".git" {
			return filepath.Dir(normalized), nil
		}
	}

	topLevel, topErr := gitRevParse(absPath, "--path-format=absolute", "--show-toplevel")
	if topErr == nil && topLevel != "" {
		return filepath.Clean(topLevel), nil
	}

	if err != nil {
		return "", err
	}
	return "", topErr
}

func gitRevParse(path string, args ...string) (string, error) {
	gitArgs := append([]string{"-C", path, "rev-parse"}, args...)
	out, err := exec.Command("git", gitArgs...).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("git rev-parse failed for '%s': %s", path, msg)
	}
	return strings.TrimSpace(string(out)), nil
}

func computeTaskID(projectName, taskName string) string {
	sum := sha256.Sum256([]byte(projectName + "::" + taskName))
	return "tsk_" + hex.EncodeToString(sum[:8])
}

func ensureTaskIdentity(task *Task, projectName string) {
	task.ProjectName = projectName
	if task.ID == "" {
		task.ID = computeTaskID(projectName, task.Name)
	}
}

type taskJSONItem struct {
	ID                  string              `json:"id"`
	Name                string              `json:"name"`
	Project             string              `json:"project"`
	Subject             string              `json:"subject"`
	Status              string              `json:"status"`
	ComputedStatus      string              `json:"computed_status"`
	Priority            int                 `json:"priority"`
	Type                string              `json:"type"`
	Feature             string              `json:"feature,omitempty"`
	Goal                string              `json:"goal"`
	Owner               string              `json:"owner"`
	Day                 string              `json:"day"`
	Human               bool                `json:"human,omitempty"`
	Check               string              `json:"check,omitempty"`
	Run                 map[string]string   `json:"run,omitempty"`
	Card                bool                `json:"card,omitempty"`
	Parent              string              `json:"parent,omitempty"`
	Due                 string              `json:"due,omitempty"`
	Labels              []string            `json:"labels,omitempty"`
	Order               *int                `json:"order,omitempty"`
	DayOrder            *int                `json:"day_order,omitempty"`
	ReplacedBy          string              `json:"replaced_by,omitempty"`
	Replaces            []string            `json:"replaces,omitempty"`
	DependsOn           []string            `json:"depends_on"`
	Dependencies        []taskDependencyRef `json:"dependencies"`
	PendingDependencies []string            `json:"pending_dependencies,omitempty"`
	CreatedAt           string              `json:"created_at,omitempty"`
	UpdatedAt           string              `json:"updated_at,omitempty"`
	CompletedAt         string              `json:"completed_at,omitempty"`
	HoldUntil           string              `json:"hold_until,omitempty"`
	Assignment          *taskAssignment     `json:"assignment,omitempty"`
	Content             string              `json:"content,omitempty"`
	Comments            []taskComment       `json:"comments,omitempty"`
	Notes               []taskNoteRef       `json:"notes,omitempty"`
	NotesHint           string              `json:"notes_hint,omitempty"`
}

type taskListJSONPayload struct {
	Project string         `json:"project"`
	Feature string         `json:"feature,omitempty"`
	Tasks   []taskJSONItem `json:"tasks"`
	Counts  struct {
		Total      int `json:"total"`
		Ready      int `json:"ready"`
		Blocked    int `json:"blocked"`
		InProgress int `json:"in_progress"`
		Completed  int `json:"completed"`
	} `json:"counts"`
}

type taskMutationJSONPayload struct {
	OK      bool   `json:"ok"`
	Action  string `json:"action"`
	Project string `json:"project"`
	Task    string `json:"task,omitempty"`
	ID      string `json:"id,omitempty"`
	Status  string `json:"status,omitempty"`
	// HoldUntil is set when a completion only counts from a later time.
	HoldUntil string `json:"hold_until,omitempty"`
}

func taskToJSONItem(task *Task, taskMap map[string]*Task, assignments map[string]taskAssignment, goals *goalSet, includeContent bool) taskJSONItem {
	taskType := task.Type
	if taskType == "" {
		taskType = "task"
	}
	status := computeTaskStatus(task, taskMap)
	item := taskJSONItem{
		ID:             task.ID,
		Name:           task.Name,
		Project:        task.ProjectName,
		Subject:        task.Subject,
		Status:         task.Status,
		ComputedStatus: string(status),
		Priority:       task.Priority,
		Type:           taskType,
		Feature:        task.Feature,
		Goal:           goals.goalName(task),
		Owner:          taskOwner(task),
		Day:            goals.shownDay(task),
		Human:          task.Human,
		Check:          task.Check,
		Run:            task.Run,
		Card:           task.Card,
		Parent:         task.Parent,
		Due:            task.Due,
		Labels:         task.Labels,
		Order:          task.Order,
		DayOrder:       task.DayOrder,
		ReplacedBy:     task.ReplacedBy,
		Replaces:       task.Replaces,
		DependsOn:      task.DependsOn,
		Dependencies:   resolveTaskDependencies(task, taskMap),
		CreatedAt:      task.CreatedAt,
		UpdatedAt:      task.UpdatedAt,
		CompletedAt:    task.CompletedAt,
	}
	if until, held := completionHeldUntil(task, taskNow()); held {
		item.HoldUntil = until.Format(time.RFC3339)
	}
	if status == StatusBlocked {
		item.PendingDependencies = getPendingDependencies(task, taskMap)
	}
	if assignment, exists := assignments[task.ID]; exists {
		assignmentCopy := assignment
		item.Assignment = &assignmentCopy
	}
	if includeContent {
		item.Content = task.Content
	}
	return item
}

func buildTaskListJSON(projectName, feature string, tasks []*Task, taskMap map[string]*Task, assignments map[string]taskAssignment, goals *goalSet, includeContent bool) taskListJSONPayload {
	payload := taskListJSONPayload{
		Project: projectName,
		Feature: feature,
		Tasks:   make([]taskJSONItem, 0, len(tasks)),
	}
	for _, task := range tasks {
		status := computeTaskStatus(task, taskMap)
		switch status {
		case StatusReady:
			payload.Counts.Ready++
		case StatusBlocked:
			payload.Counts.Blocked++
		case StatusInProgress:
			payload.Counts.InProgress++
		case StatusCompleted:
			payload.Counts.Completed++
		}
		payload.Tasks = append(payload.Tasks, taskToJSONItem(task, taskMap, assignments, goals, includeContent))
	}
	payload.Counts.Total = len(tasks)
	return payload
}

func parseTaskRef(name string) (string, string, bool) {
	if !strings.Contains(name, "/") {
		return "", name, false
	}
	parts := strings.SplitN(name, "/", 2)
	return parts[0], parts[1], true
}

func resolveTaskRef(reg *registry.Registry, projectName, taskRef string) (*Task, error) {
	// Fast path for name lookup.
	if !strings.HasPrefix(taskRef, "tsk_") {
		taskPath := getTaskPath(reg, projectName, taskRef)
		if _, err := os.Stat(taskPath); err == nil {
			task, loadErr := loadTask(taskPath)
			if loadErr != nil {
				return nil, fmt.Errorf("failed to load task: %w", loadErr)
			}
			ensureTaskIdentity(task, projectName)
			return task, nil
		}
	}

	// ID or fallback lookup.
	tasks, err := loadProjectTasks(reg, projectName)
	if err != nil {
		return nil, fmt.Errorf("failed to load tasks: %w", err)
	}
	for _, task := range tasks {
		if task.ID == taskRef || task.Name == taskRef {
			return task, nil
		}
	}
	return nil, newTaskError("not_found", "task '%s' not found in project '%s'", taskRef, projectName)
}

func resolveTaskProjectAndRef(taskArg string) (string, string, error) {
	projectFromArg, taskRef, hasProjectInArg := parseTaskRef(taskArg)
	if hasProjectInArg && taskProject != "" && projectFromArg != taskProject {
		return "", "", newTaskError(
			"project_mismatch",
			"task reference '%s' does not match --project '%s'",
			projectFromArg,
			taskProject,
		)
	}

	projectName := taskProject
	if hasProjectInArg {
		projectName = projectFromArg
	}
	if projectName == "" {
		resolved, err := getProjectName()
		if err != nil {
			return "", "", err
		}
		projectName = resolved
	}
	return projectName, taskRef, nil
}

// getTaskPath returns the path to a task file
func getTaskPath(reg *registry.Registry, projectName, taskName string) string {
	return filepath.Join(reg.BasePath, "task", projectName, taskName+".md")
}

// getTaskDir returns the path to a project's task directory
func getTaskDir(reg *registry.Registry, projectName string) string {
	return filepath.Join(reg.BasePath, "task", projectName)
}

func getTaskAssignmentsPath(reg *registry.Registry, projectName string) string {
	return filepath.Join(getTaskDir(reg, projectName), "assignments.json")
}

func loadTaskAssignments(reg *registry.Registry, projectName string) (map[string]taskAssignment, error) {
	assignmentsPath := getTaskAssignmentsPath(reg, projectName)
	raw, err := os.ReadFile(assignmentsPath)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]taskAssignment{}, nil
		}
		return nil, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return map[string]taskAssignment{}, nil
	}
	assignments := map[string]taskAssignment{}
	if err := json.Unmarshal(raw, &assignments); err != nil {
		return nil, fmt.Errorf("invalid assignments file: %w", err)
	}
	return assignments, nil
}

func saveTaskAssignments(reg *registry.Registry, projectName string, assignments map[string]taskAssignment) error {
	taskDir := getTaskDir(reg, projectName)
	if err := os.MkdirAll(taskDir, 0o755); err != nil {
		return err
	}
	assignmentsPath := getTaskAssignmentsPath(reg, projectName)
	encoded, err := json.MarshalIndent(assignments, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	return writeFileAtomic(assignmentsPath, encoded, 0o644)
}

// releaseTask puts an unclaimed in_progress task back to pending, so that
// `task next --claim` can hand it out again. The caller must hold the project
// lock.
func releaseTask(task *Task) error {
	if task.Status != "in_progress" {
		return nil
	}
	task.Status = "pending"
	if err := saveTask(task); err != nil {
		return fmt.Errorf("failed to save task: %w", err)
	}
	return nil
}

// dropTaskAssignments removes assignments for the given task IDs. The caller
// must hold the project lock.
func dropTaskAssignments(reg *registry.Registry, projectName string, taskIDs ...string) error {
	if len(taskIDs) == 0 {
		return nil
	}
	assignments, err := loadTaskAssignments(reg, projectName)
	if err != nil {
		return err
	}
	changed := false
	for _, id := range taskIDs {
		if _, ok := assignments[id]; ok {
			delete(assignments, id)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return saveTaskAssignments(reg, projectName, assignments)
}

// loadTask loads a task from file
func loadTask(filePath string) (*Task, error) {
	content, err := os.ReadFile(filePath)
	if err != nil {
		return nil, err
	}

	task := &Task{
		FilePath: filePath,
		Name:     strings.TrimSuffix(filepath.Base(filePath), ".md"),
	}

	// Parse frontmatter
	frontmatter, body, err := extractTaskFrontmatter(content)
	if err != nil {
		return nil, err
	}

	if len(frontmatter) > 0 {
		if err := yaml.Unmarshal(frontmatter, task); err != nil {
			return nil, fmt.Errorf("invalid frontmatter: %w", err)
		}
	}

	// Set defaults
	if task.Status == "" {
		task.Status = "pending"
	}
	if task.DependsOn == nil {
		task.DependsOn = []string{}
	}
	if task.Card {
		task.Human = true // also in a file edited by hand: agents never get a card
	}

	task.Content = strings.TrimSpace(string(body))
	ensureTaskIdentity(task, filepath.Base(filepath.Dir(filePath)))
	return task, nil
}

// extractTaskFrontmatter extracts YAML frontmatter from content
func extractTaskFrontmatter(content []byte) ([]byte, []byte, error) {
	if len(content) < 4 || string(content[:4]) != "---\n" {
		return nil, content, nil
	}

	// Find closing ---
	rest := content[4:]
	idx := strings.Index(string(rest), "\n---")
	if idx == -1 {
		return nil, content, nil
	}

	frontmatter := rest[:idx]
	body := rest[idx+4:]
	if len(body) > 0 && body[0] == '\n' {
		body = body[1:]
	}

	return frontmatter, body, nil
}

// saveTask saves a task to file, stamping updated_at.
func saveTask(task *Task) error {
	task.UpdatedAt = taskTimestamp(taskNow())
	data, err := encodeTask(task)
	if err != nil {
		return err
	}
	return writeFileAtomic(task.FilePath, data, 0644)
}

// loadProjectTasks loads all tasks for a project
func loadProjectTasks(reg *registry.Registry, projectName string) ([]*Task, error) {
	taskDir := getTaskDir(reg, projectName)

	entries, err := os.ReadDir(taskDir)
	if err != nil {
		if os.IsNotExist(err) {
			return []*Task{}, nil
		}
		return nil, err
	}

	var tasks []*Task
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}

		taskPath := filepath.Join(taskDir, entry.Name())
		task, err := loadTask(taskPath)
		if err != nil {
			continue
		}
		ensureTaskIdentity(task, projectName)
		tasks = append(tasks, task)
	}

	return tasks, nil
}

// computeTaskStatus computes the effective status of a task
func computeTaskStatus(task *Task, allTasks map[string]*Task) ComputedStatus {
	// If already completed or in_progress, return as-is
	if task.Status == "completed" {
		return StatusCompleted
	}
	if task.Status == "in_progress" {
		return StatusInProgress
	}

	if len(getPendingDependencies(task, allTasks)) > 0 {
		return StatusBlocked
	}

	return StatusReady
}

// sortTasksByPriorityAndStatus sorts tasks: P0 -> P4, then ready -> in_progress -> blocked -> completed
func sortTasksByPriorityAndStatus(tasks []*Task, allTasks map[string]*Task) []*Task {
	// Compute status for each task
	type taskWithStatus struct {
		task   *Task
		status ComputedStatus
	}

	tasksWithStatus := make([]taskWithStatus, len(tasks))
	for i, t := range tasks {
		tasksWithStatus[i] = taskWithStatus{
			task:   t,
			status: computeTaskStatus(t, allTasks),
		}
	}

	// Sort by priority first, then by status
	statusPriority := map[ComputedStatus]int{
		StatusReady:      0,
		StatusInProgress: 1,
		StatusBlocked:    2,
		StatusCompleted:  3,
	}

	sort.SliceStable(tasksWithStatus, func(i, j int) bool {
		// First compare by priority (lower is higher priority)
		if tasksWithStatus[i].task.Priority != tasksWithStatus[j].task.Priority {
			return tasksWithStatus[i].task.Priority < tasksWithStatus[j].task.Priority
		}
		// Then by status
		return statusPriority[tasksWithStatus[i].status] < statusPriority[tasksWithStatus[j].status]
	})

	// Extract sorted tasks
	sorted := make([]*Task, len(tasks))
	for i, ts := range tasksWithStatus {
		sorted[i] = ts.task
	}
	return sorted
}

// sortTasksByAge orders tasks oldest-created first. Tasks without created_at
// (written before timestamps existed) keep their order at the end.
func sortTasksByAge(tasks []*Task) {
	sort.SliceStable(tasks, func(i, j int) bool {
		ci, cj := tasks[i].CreatedAt, tasks[j].CreatedAt
		if ci == "" || cj == "" {
			return ci != "" && cj == ""
		}
		return ci < cj
	})
}

// getPendingDependencies returns the list of pending dependencies
func getPendingDependencies(task *Task, allTasks map[string]*Task) []string {
	var pending []string
	now := taskNow()
	for _, dep := range task.DependsOn {
		if dependencyBlocks(task, dep, allTasks, now) {
			pending = append(pending, dep)
		}
	}
	return pending
}

// filterTasksByHuman keeps only human tasks (human=true) or only agent tasks.
func filterTasksByHuman(tasks []*Task, human bool) []*Task {
	var filtered []*Task
	for _, t := range tasks {
		if t.Human == human {
			filtered = append(filtered, t)
		}
	}
	return filtered
}

// filterTasksByFeature returns only tasks matching the given feature
func filterTasksByFeature(tasks []*Task, feature string) []*Task {
	var filtered []*Task
	for _, t := range tasks {
		if strings.EqualFold(t.Feature, feature) {
			filtered = append(filtered, t)
		}
	}
	return filtered
}

// parsePriority parses priority from string (0-4 or P0-P4)
func parsePriority(s string) (int, error) {
	s = strings.ToUpper(strings.TrimSpace(s))
	// Handle P0-P4 format
	if len(s) == 2 && s[0] == 'P' {
		s = string(s[1])
	}
	// Parse as integer
	if len(s) == 1 && s[0] >= '0' && s[0] <= '4' {
		return int(s[0] - '0'), nil
	}
	return 0, fmt.Errorf("invalid priority '%s'. Use 0-4 or P0-P4", s)
}

// humanTag marks a task only the human can do in plain-text lists.
func humanTag(t *Task) string {
	if !t.Human {
		return ""
	}
	return " " + color.New(color.FgCyan).Sprint("[human]")
}

// formatPriorityType returns a colored "P0:bug" style tag
// Only shows non-default values (P2 and task are defaults)
func formatPriorityType(priority int, taskType string) string {
	red := color.New(color.FgRed, color.Bold).SprintFunc()
	yellow := color.New(color.FgYellow).SprintFunc()
	dim := color.New(color.Faint).SprintFunc()
	magenta := color.New(color.FgMagenta).SprintFunc()

	// Normalize type
	if taskType == "" {
		taskType = "task"
	}

	// Check what's non-default
	hasPriority := priority != 2
	hasType := taskType != "task"

	if !hasPriority && !hasType {
		return ""
	}

	// Build the tag
	var tag string
	if hasPriority && hasType {
		tag = fmt.Sprintf("P%d:%s", priority, taskType)
	} else if hasPriority {
		tag = fmt.Sprintf("P%d", priority)
	} else {
		tag = taskType
	}

	// Color based on priority (or type if no priority)
	switch {
	case priority == 0:
		return red(tag)
	case priority == 1:
		return yellow(tag)
	case priority == 3 || priority == 4:
		return dim(tag)
	case taskType == "bug":
		return red(tag)
	case taskType == "feature":
		return magenta(tag)
	case taskType == "chore":
		return dim(tag)
	default:
		return tag
	}
}

// buildDependencyTree prints tasks in a tree format showing dependency chains
func printDependencyTree(tasks []*Task, taskMap map[string]*Task, showAll bool, featureFilter string) {
	green := color.New(color.FgGreen).SprintFunc()
	blue := color.New(color.FgBlue).SprintFunc()
	red := color.New(color.FgRed).SprintFunc()
	dim := color.New(color.Faint).SprintFunc()
	yellow := color.New(color.FgYellow).SprintFunc()

	// Find root tasks (tasks with no dependencies or whose deps are all outside the displayed set)
	taskSet := make(map[string]bool)
	for _, t := range tasks {
		taskSet[t.Name] = true
	}

	// Build children map (reverse of depends_on)
	children := make(map[string][]string)
	rootSet := make(map[string]bool)
	for _, t := range tasks {
		isRoot := true
		for _, dep := range t.DependsOn {
			if taskSet[dep] {
				children[dep] = append(children[dep], t.Name)
				isRoot = false
			}
		}
		if isRoot {
			rootSet[t.Name] = true
		}
	}

	// Sort roots by priority first, then status
	sortRoots := func(roots []string) {
		sort.SliceStable(roots, func(i, j int) bool {
			ti := taskMap[roots[i]]
			tj := taskMap[roots[j]]
			// First by priority (lower is higher priority)
			if ti.Priority != tj.Priority {
				return ti.Priority < tj.Priority
			}
			// Then by status
			si := computeTaskStatus(ti, taskMap)
			sj := computeTaskStatus(tj, taskMap)
			statusOrder := map[ComputedStatus]int{StatusReady: 0, StatusInProgress: 1, StatusBlocked: 2, StatusCompleted: 3}
			return statusOrder[si] < statusOrder[sj]
		})
	}

	// Print tree recursively
	printed := make(map[string]bool)
	var printNode func(name string, prefix string, isLast bool, isRoot bool)
	printNode = func(name string, prefix string, isLast bool, isRoot bool) {
		if printed[name] {
			return
		}
		printed[name] = true

		t := taskMap[name]
		if t == nil {
			return
		}

		status := computeTaskStatus(t, taskMap)
		// In tree view, always show completed tasks - they're needed to understand the dependency chain

		// Status indicator
		var indicator string
		switch status {
		case StatusReady:
			indicator = green("●")
		case StatusInProgress:
			indicator = blue("●")
		case StatusBlocked:
			indicator = red("●")
		case StatusCompleted:
			indicator = dim("✓")
		}

		// Priority:type tag (e.g., "P0:bug", "P1", "chore")
		prioType := formatPriorityType(t.Priority, t.Type)
		if prioType != "" {
			prioType = " " + prioType
		}
		prioType += humanTag(t)

		if isRoot {
			fmt.Printf("  %s%s %s\n", indicator, prioType, t.Name)
		} else {
			connector := "├── "
			if isLast {
				connector = "└── "
			}
			fmt.Printf("  %s%s%s%s %s\n", prefix, connector, indicator, prioType, t.Name)
		}

		// Get children and sort them by priority then status
		kids := children[name]
		sort.SliceStable(kids, func(i, j int) bool {
			ti := taskMap[kids[i]]
			tj := taskMap[kids[j]]
			if ti == nil || tj == nil {
				return false
			}
			// First by priority (lower is higher priority)
			if ti.Priority != tj.Priority {
				return ti.Priority < tj.Priority
			}
			// Then by status
			si := computeTaskStatus(ti, taskMap)
			sj := computeTaskStatus(tj, taskMap)
			statusOrder := map[ComputedStatus]int{StatusReady: 0, StatusInProgress: 1, StatusBlocked: 2, StatusCompleted: 3}
			return statusOrder[si] < statusOrder[sj]
		})

		// Child prefix
		var childPrefix string
		if isRoot {
			childPrefix = ""
		} else if isLast {
			childPrefix = prefix + "    "
		} else {
			childPrefix = prefix + "│   "
		}

		for i, child := range kids {
			printNode(child, childPrefix, i == len(kids)-1, false)
		}
	}

	// Group ALL tasks by feature (not just roots)
	featureGroups := make(map[string][]*Task)
	var featureOrder []string
	seenFeatures := make(map[string]bool)

	for _, t := range tasks {
		feature := t.Feature
		// If feature filter is applied, skip grouping
		if featureFilter != "" {
			feature = featureFilter
		}
		if !seenFeatures[feature] {
			seenFeatures[feature] = true
			featureOrder = append(featureOrder, feature)
		}
		featureGroups[feature] = append(featureGroups[feature], t)
	}

	// Sort features: non-empty first (alphabetically), then empty
	sort.SliceStable(featureOrder, func(i, j int) bool {
		fi, fj := featureOrder[i], featureOrder[j]
		if fi == "" && fj != "" {
			return false
		}
		if fi != "" && fj == "" {
			return true
		}
		return fi < fj
	})

	// Print each feature group
	for i, feature := range featureOrder {
		featureTasks := featureGroups[feature]

		// Build local task set and children map for this feature
		localTaskSet := make(map[string]bool)
		for _, t := range featureTasks {
			localTaskSet[t.Name] = true
		}

		// Find roots within this feature (tasks whose deps are outside this feature)
		localChildren := make(map[string][]string)
		var localRoots []string
		for _, t := range featureTasks {
			isLocalRoot := true
			for _, dep := range t.DependsOn {
				if localTaskSet[dep] {
					localChildren[dep] = append(localChildren[dep], t.Name)
					isLocalRoot = false
				}
			}
			if isLocalRoot {
				localRoots = append(localRoots, t.Name)
			}
		}

		// Sort local roots
		sortRoots(localRoots)

		// Print feature header (skip if feature filter is applied)
		if featureFilter == "" {
			if feature != "" {
				fmt.Printf("%s\n", yellow(feature+"/"))
			} else {
				fmt.Printf("%s\n", dim("(no feature)"))
			}
		}

		// Override children map for local printing
		oldChildren := children
		children = localChildren

		// Print trees for this feature
		for _, root := range localRoots {
			printNode(root, "", false, true)
		}

		// Restore children map
		children = oldChildren

		// Reset printed map for next feature group
		printed = make(map[string]bool)

		// Add spacing between feature groups
		if i < len(featureOrder)-1 {
			fmt.Println()
		}
	}

	// Legend
	fmt.Printf("\n%s  ready  %s  in_progress  %s  blocked  %s  completed\n",
		green("●"), blue("●"), red("●"), dim("✓"))
}

// printTasksGroupedByFeature prints tasks grouped by feature
func printTasksGroupedByFeature(tasks []*Task, taskMap map[string]*Task, showAll bool,
	green, blue, red, yellow, dim func(a ...interface{}) string) {

	// Group tasks by feature
	featureGroups := make(map[string][]*Task)
	var featureOrder []string
	seenFeatures := make(map[string]bool)

	for _, t := range tasks {
		feature := t.Feature
		if feature == "" {
			feature = "" // empty string for no feature
		}
		if !seenFeatures[feature] {
			seenFeatures[feature] = true
			featureOrder = append(featureOrder, feature)
		}
		featureGroups[feature] = append(featureGroups[feature], t)
	}

	// Sort feature order: non-empty features first (alphabetically), then empty
	sort.SliceStable(featureOrder, func(i, j int) bool {
		if featureOrder[i] == "" && featureOrder[j] != "" {
			return false
		}
		if featureOrder[i] != "" && featureOrder[j] == "" {
			return true
		}
		return featureOrder[i] < featureOrder[j]
	})

	// Print each feature group
	for _, feature := range featureOrder {
		groupTasks := featureGroups[feature]

		// Count active tasks in this group
		activeInGroup := 0
		for _, t := range groupTasks {
			status := computeTaskStatus(t, taskMap)
			if status != StatusCompleted {
				activeInGroup++
			}
		}

		// Skip empty groups (all completed and not showing all)
		if activeInGroup == 0 && !showAll {
			continue
		}

		// Print feature header
		if feature != "" {
			fmt.Printf("%s\n", yellow(feature+"/"))
		} else {
			// Only print header if there are also feature groups
			hasFeatureGroups := false
			for _, f := range featureOrder {
				if f != "" {
					hasFeatureGroups = true
					break
				}
			}
			if hasFeatureGroups {
				fmt.Printf("%s\n", dim("(no feature)"))
			}
		}

		// Print tasks in this group
		for _, t := range groupTasks {
			status := computeTaskStatus(t, taskMap)

			// Skip completed unless --all
			if status == StatusCompleted && !showAll {
				continue
			}

			// Status badge
			var statusBadge string
			switch status {
			case StatusReady:
				statusBadge = green("[ready]")
			case StatusInProgress:
				statusBadge = blue("[in_progress]")
			case StatusBlocked:
				statusBadge = red("[blocked]")
			case StatusCompleted:
				statusBadge = dim("[completed]") + " ✓"
			}

			// Priority:type tag
			prioType := formatPriorityType(t.Priority, t.Type)
			if prioType != "" {
				prioType = " " + prioType
			}
			prioType += humanTag(t)

			// Indent if under a feature group
			indent := ""
			if feature != "" || len(featureOrder) > 1 {
				indent = "  "
			}

			fmt.Printf("%s%s%s %s\n", indent, statusBadge, prioType, t.Name)

			// Content preview (first line)
			if t.Content != "" {
				lines := strings.SplitN(t.Content, "\n", 2)
				preview := strings.TrimSpace(lines[0])
				if preview != "" {
					fmt.Printf("%s  %s\n", indent, dim(preview))
				}
			}

			if t.ReplacedBy != "" {
				fmt.Printf("%s  %s replaced by %s\n", indent, dim("↳"), t.ReplacedBy)
			}

			// Pending dependencies
			if status == StatusBlocked {
				pending := getPendingDependencies(t, taskMap)
				if len(pending) > 0 {
					fmt.Printf("%s  %s waiting: %s\n", indent, yellow("↳"), strings.Join(pending, ", "))
				}
			}
		}

		fmt.Println()
	}
}

// --- Subcommand implementations ---

func runTaskList(cmd *cobra.Command, args []string) error {
	green := color.New(color.FgGreen).SprintFunc()
	yellow := color.New(color.FgYellow).SprintFunc()
	blue := color.New(color.FgBlue).SprintFunc()
	red := color.New(color.FgRed).SprintFunc()
	cyan := color.New(color.FgCyan).SprintFunc()
	dim := color.New(color.Faint).SprintFunc()

	reg, err := registry.New()
	if err != nil {
		return fmt.Errorf("failed to load registry: %w", err)
	}

	projectName, err := getProjectName()
	if err != nil {
		return err
	}

	tasks, err := loadProjectTasks(reg, projectName)
	if err != nil {
		return fmt.Errorf("failed to load tasks: %w", err)
	}
	assignments, err := loadTaskAssignments(reg, projectName)
	if err != nil {
		return fmt.Errorf("failed to load assignments: %w", err)
	}

	if taskHuman && taskNoHuman {
		return newTaskError("invalid_input", "cannot use --human with --no-human")
	}
	if taskCard && taskNoCard {
		return newTaskError("invalid_input", "cannot use --card with --no-card")
	}

	goals := readGoals(reg, projectName, tasks)

	// Filter by feature if specified
	if taskFeature != "" {
		tasks = filterTasksByFeature(tasks, taskFeature)
	}
	if taskHuman || taskNoHuman {
		tasks = filterTasksByHuman(tasks, taskHuman)
	}
	if taskCard || taskNoCard {
		tasks = filterTasksByCard(tasks, taskCard)
	}

	if len(tasks) == 0 {
		if taskJSON {
			return printTaskListJSON(projectName, tasks, map[string]*Task{}, assignments, goals)
		}
		if taskFeature != "" {
			fmt.Printf("%s No tasks for project '%s' with feature '%s'\n", yellow("!"), projectName, taskFeature)
		} else {
			fmt.Printf("%s No tasks for project '%s'\n", yellow("!"), projectName)
		}
		fmt.Println("\nCreate a task:")
		fmt.Printf("  agmd task new my-task --content \"Description\"\n")
		return nil
	}

	// Build task map for dependency resolution (use all project tasks for dep resolution)
	allTasks, _ := loadProjectTasks(reg, projectName)
	taskMap := make(map[string]*Task)
	for _, t := range allTasks {
		taskMap[t.Name] = t
	}

	// Filter by status if specified
	if taskStatus != "" {
		validStatuses := map[string]ComputedStatus{
			"ready":       StatusReady,
			"blocked":     StatusBlocked,
			"in_progress": StatusInProgress,
			"completed":   StatusCompleted,
		}
		target, ok := validStatuses[strings.ToLower(taskStatus)]
		if !ok {
			return fmt.Errorf("invalid status '%s'. Use: ready, blocked, in_progress, or completed", taskStatus)
		}
		var filtered []*Task
		for _, t := range tasks {
			if computeTaskStatus(t, taskMap) == target {
				filtered = append(filtered, t)
			}
		}
		tasks = filtered

		// Implicitly show completed when filtering for them
		if target == StatusCompleted {
			taskAll = true
		}
	}

	// Filter by priority if specified
	if taskFilterPriority != "" {
		priority, err := parsePriority(taskFilterPriority)
		if err != nil {
			return err
		}
		var filtered []*Task
		for _, t := range tasks {
			if t.Priority == priority {
				filtered = append(filtered, t)
			}
		}
		tasks = filtered
	}

	// Filter by type if specified
	if taskFilterType != "" {
		if !validTaskTypes[taskFilterType] {
			return fmt.Errorf("invalid type '%s'. Use: bug, feature, task, or chore", taskFilterType)
		}
		var filtered []*Task
		for _, t := range tasks {
			// Empty type defaults to "task"
			taskType := t.Type
			if taskType == "" {
				taskType = "task"
			}
			if taskType == taskFilterType {
				filtered = append(filtered, t)
			}
		}
		tasks = filtered
	}

	// Sort by priority then status, or by age on request
	sorted := sortTasksByPriorityAndStatus(tasks, taskMap)
	switch strings.ToLower(taskSort) {
	case "", "priority":
	case "age":
		sortTasksByAge(sorted)
	default:
		return newTaskError("invalid_input", "invalid --sort '%s'. Use: priority or age", taskSort)
	}
	visible := sorted
	if !taskAll {
		filtered := make([]*Task, 0, len(sorted))
		for _, task := range sorted {
			if computeTaskStatus(task, taskMap) != StatusCompleted {
				filtered = append(filtered, task)
			}
		}
		visible = filtered
	}
	if taskJSON {
		return printTaskListJSON(projectName, visible, taskMap, assignments, goals)
	}

	// Count by status
	completedCount := 0
	for _, t := range sorted {
		if computeTaskStatus(t, taskMap) == StatusCompleted {
			completedCount++
		}
	}

	// Header
	activeCount := len(tasks) - completedCount
	if taskFeature != "" {
		fmt.Printf("\nTasks for: %s [%s] (%d active", cyan(projectName), yellow(taskFeature), activeCount)
	} else {
		fmt.Printf("\nTasks for: %s (%d active", cyan(projectName), activeCount)
	}
	if completedCount > 0 {
		fmt.Printf(", %d completed", completedCount)
	}
	fmt.Printf(")\n\n")

	// Tree view
	if taskTree {
		printDependencyTree(tasks, taskMap, taskAll, taskFeature)
		return nil
	}

	// Group tasks by feature (only when not filtering by feature)
	if taskFeature == "" {
		printTasksGroupedByFeature(sorted, taskMap, taskAll, green, blue, red, yellow, dim)
		return nil
	}

	// Print tasks (when filtering by feature - no grouping needed)
	for _, t := range sorted {
		status := computeTaskStatus(t, taskMap)

		// Skip completed unless --all
		if status == StatusCompleted && !taskAll {
			continue
		}

		// Status badge
		var statusBadge string
		switch status {
		case StatusReady:
			statusBadge = green("[ready]")
		case StatusInProgress:
			statusBadge = blue("[in_progress]")
		case StatusBlocked:
			statusBadge = red("[blocked]")
		case StatusCompleted:
			statusBadge = dim("[completed]") + " ✓"
		}

		// Priority:type tag (e.g., "P0:bug", "P1", "chore")
		prioType := formatPriorityType(t.Priority, t.Type)
		if prioType != "" {
			prioType = " " + prioType
		}
		prioType += humanTag(t)

		fmt.Printf("%s%s %s\n", statusBadge, prioType, t.Name)

		// Subject (if different from name)
		if t.Subject != "" && t.Subject != slugTitle(t.Name) {
			fmt.Printf("  %s\n", t.Subject)
		}

		// Content preview (first line)
		if t.Content != "" {
			lines := strings.SplitN(t.Content, "\n", 2)
			preview := strings.TrimSpace(lines[0])
			if preview != "" && preview != t.Subject {
				fmt.Printf("  %s\n", dim(preview))
			}
		}

		if t.ReplacedBy != "" {
			fmt.Printf("  %s replaced by %s\n", dim("↳"), t.ReplacedBy)
		}

		// Pending dependencies
		if status == StatusBlocked {
			pending := getPendingDependencies(t, taskMap)
			if len(pending) > 0 {
				fmt.Printf("  %s waiting: %s\n", yellow("↳"), strings.Join(pending, ", "))
			}
		}

		fmt.Println()
	}

	return nil
}

func runTaskNew(cmd *cobra.Command, args []string) error {
	green := color.New(color.FgGreen).SprintFunc()
	blue := color.New(color.FgBlue).SprintFunc()

	name := args[0]

	reg, err := registry.New()
	if err != nil {
		return fmt.Errorf("failed to load registry: %w", err)
	}

	projectName, err := getProjectName()
	if err != nil {
		return err
	}

	runFields, err := parseRunFieldFlags(taskSetFields, nil)
	if err != nil {
		return err
	}
	cardFields, err := readCardFlags(cmd)
	if err != nil {
		return err
	}

	subject := strings.TrimSpace(taskUpdateSubject)
	if subject == "" && cmd.Flags().Changed("subject") {
		return newTaskError("invalid_input", "--subject cannot be empty")
	}

	// Determine content source
	content := taskContent
	if content == "" && !isTerminal(os.Stdin) {
		stdinContent, err := io.ReadAll(os.Stdin)
		if err != nil {
			return fmt.Errorf("failed to read from stdin: %w", err)
		}
		content = string(stdinContent)
	}

	unlock, err := lockProject(reg, projectName)
	if err != nil {
		return err
	}
	task, err := createTask(reg, projectName, newTaskSpec{
		Name:      name,
		Subject:   subject,
		Actor:     logActor(""),
		Content:   content,
		Priority:  taskPriority,
		Type:      taskType,
		Feature:   taskFeature,
		Human:     taskHuman,
		Check:     taskCheck,
		Run:       runFields.Set,
		Card:      cardFields,
		DependsOn: strings.Split(taskBlockedBy+","+taskDependsOn, ","),
	})
	if err == nil {
		beginTaskChange(reg, projectName, nil, logActor("")).commit("task.created", task, "", nil)
	}
	unlock() // before the editor: never hold the lock while waiting for the user
	if err != nil {
		return err
	}
	filePath := task.FilePath
	taskID := task.ID

	// Build info message
	if taskJSON {
		return printJSON(taskMutationJSONPayload{
			OK:      true,
			Action:  "new",
			Project: projectName,
			Task:    name,
			ID:      taskID,
			Status:  "pending",
		})
	}

	infoMsg := fmt.Sprintf("%s Created task:%s (project: %s", green("ok"), name, projectName)
	if taskPriority != 2 {
		infoMsg += fmt.Sprintf(", P%d", taskPriority)
	}
	if taskType != "task" {
		infoMsg += fmt.Sprintf(", %s", taskType)
	}
	if taskHuman {
		infoMsg += ", for: human"
	}
	if strings.TrimSpace(taskCheck) != "" {
		infoMsg += ", checked automatically"
	}
	infoMsg += ")"
	fmt.Println(infoMsg)
	printHiddenDay(reg, projectName, task, cardFields)

	// Open editor unless --no-editor or content was provided
	if taskNoEditor || taskContent != "" || !isTerminal(os.Stdin) {
		fmt.Printf("%s %s\n", blue("->"), filePath)
		return nil
	}

	fmt.Printf("%s Opening editor...\n", blue("->"))
	return openInEditor(filePath)
}

func runTaskShow(cmd *cobra.Command, args []string) error {
	dim := color.New(color.Faint).SprintFunc()

	reg, err := registry.New()
	if err != nil {
		return fmt.Errorf("failed to load registry: %w", err)
	}

	// Handle "agmd task show --all"
	if taskAll {
		return runTaskShowAll(reg)
	}

	if len(args) == 0 {
		return newTaskError("invalid_input", "specify a task name or use --all")
	}

	name := args[0]
	projectName, taskRef, err := resolveTaskProjectAndRef(name)
	if err != nil {
		return err
	}
	task, err := resolveTaskRef(reg, projectName, taskRef)
	if err != nil {
		return err
	}

	if taskRaw {
		raw, readErr := os.ReadFile(task.FilePath)
		if readErr != nil {
			return fmt.Errorf("failed to read task: %w", readErr)
		}
		fmt.Print(string(raw))
		return nil
	}
	// Dependencies are judged against their own status, so load the siblings.
	tasks, err := loadProjectTasks(reg, projectName)
	if err != nil {
		return fmt.Errorf("failed to load tasks: %w", err)
	}
	taskMap := buildTaskMap(tasks)
	assignments, err := loadTaskAssignments(reg, projectName)
	if err != nil {
		return fmt.Errorf("failed to load assignments: %w", err)
	}

	goals := readGoals(reg, projectName, tasks)
	item := taskToJSONItem(task, taskMap, assignments, goals, true)
	if err := attachComments(reg, &item); err != nil {
		return fmt.Errorf("failed to load comments: %w", err)
	}
	attachNotes(reg, &item)
	if taskJSON {
		return printJSON(item)
	}

	fmt.Printf("%s %s\n", dim("subject:"), task.Subject)
	if until, held := completionHeldUntil(task, taskNow()); held {
		fmt.Printf("%s %s (%s)\n", dim("status:"), task.Status, formatHoldNote(until))
	} else {
		fmt.Printf("%s %s\n", dim("status:"), task.Status)
	}
	// Always show priority for non-default (P2 is default)
	if task.Priority != 2 {
		fmt.Printf("%s P%d\n", dim("priority:"), task.Priority)
	}
	if task.Type != "" && task.Type != "task" {
		fmt.Printf("%s %s\n", dim("type:"), task.Type)
	}
	if task.Feature != "" {
		fmt.Printf("%s %s\n", dim("feature:"), task.Feature)
		if g := goals.find(task.Feature); g != nil {
			onDay := ""
			if g.Day != "" {
				onDay = " (day " + g.Day + ")"
			}
			fmt.Printf("%s %s%s\n", dim("goal:"), g.Title, onDay)
		}
	}
	fmt.Printf("%s %s\n", dim("owner:"), item.Owner)
	if task.Human {
		fmt.Printf("%s human\n", dim("for:"))
	}
	if task.Check != "" {
		fmt.Printf("%s %s\n", dim("check:"), task.Check)
	}
	if len(task.Run) > 0 {
		fmt.Printf("%s %s\n", dim("run:"), formatRunFields(task.Run))
	}
	printCardFields(task, item.Day, dim)
	if task.ReplacedBy != "" {
		fmt.Printf("%s %s\n", dim("replaced by:"), task.ReplacedBy)
	}
	if len(task.Replaces) > 0 {
		fmt.Printf("%s %s\n", dim("replaces:"), strings.Join(task.Replaces, ", "))
	}
	if len(task.DependsOn) > 0 {
		fmt.Printf("%s %s\n", dim("depends_on:"), strings.Join(task.DependsOn, ", "))
	}
	if assignment, exists := assignments[task.ID]; exists {
		fmt.Printf("%s %s\n", dim("workflow_id:"), assignment.WorkflowID)
		if assignment.WorktreePath != "" {
			fmt.Printf("%s %s\n", dim("worktree_path:"), assignment.WorktreePath)
		}
	}
	for _, ts := range []struct{ label, value string }{
		{"created_at:", task.CreatedAt},
		{"updated_at:", task.UpdatedAt},
		{"completed_at:", task.CompletedAt},
	} {
		if ts.value != "" {
			fmt.Printf("%s %s\n", dim(ts.label), ts.value)
		}
	}
	if task.Content != "" {
		fmt.Printf("\n%s\n", task.Content)
	}
	printTaskNotes(item.Notes)
	printTaskComments(item.Comments)

	return nil
}

func runTaskShowAll(reg *registry.Registry) error {
	dim := color.New(color.Faint).SprintFunc()
	cyan := color.New(color.FgCyan).SprintFunc()

	projectName, err := getProjectName()
	if err != nil {
		return err
	}

	tasks, err := loadProjectTasks(reg, projectName)
	if err != nil {
		return fmt.Errorf("failed to load tasks: %w", err)
	}
	assignments, err := loadTaskAssignments(reg, projectName)
	if err != nil {
		return fmt.Errorf("failed to load assignments: %w", err)
	}

	goals := readGoals(reg, projectName, tasks)

	// Filter by feature if specified
	if taskFeature != "" {
		tasks = filterTasksByFeature(tasks, taskFeature)
	}

	if len(tasks) == 0 {
		if taskJSON {
			emptyTaskMap := map[string]*Task{}
			return printJSON(buildTaskListJSON(projectName, taskFeature, tasks, emptyTaskMap, assignments, goals, true))
		}
		if taskFeature != "" {
			return newTaskError("not_found", "no tasks found for project '%s' with feature '%s'", projectName, taskFeature)
		}
		return newTaskError("not_found", "no tasks found for project '%s'", projectName)
	}

	// Build task map and sort
	taskMap := make(map[string]*Task)
	for _, t := range tasks {
		taskMap[t.Name] = t
	}
	sorted := sortTasksByPriorityAndStatus(tasks, taskMap)
	if taskJSON {
		return printJSON(buildTaskListJSON(projectName, taskFeature, sorted, taskMap, assignments, goals, true))
	}

	fmt.Printf("Tasks for: %s\n\n", cyan(projectName))

	for i, t := range sorted {
		status := computeTaskStatus(t, taskMap)

		fmt.Printf("%s %s [%s]\n", dim("---"), t.Name, string(status))
		fmt.Printf("%s %s\n", dim("subject:"), t.Subject)
		fmt.Printf("%s %s\n", dim("status:"), t.Status)
		if t.Priority != 0 {
			fmt.Printf("%s P%d\n", dim("priority:"), t.Priority)
		}
		if t.Type != "" && t.Type != "task" {
			fmt.Printf("%s %s\n", dim("type:"), t.Type)
		}
		if t.Feature != "" {
			fmt.Printf("%s %s\n", dim("feature:"), t.Feature)
		}
		fmt.Printf("%s %s\n", dim("owner:"), taskOwner(t))
		if t.Human {
			fmt.Printf("%s human\n", dim("for:"))
		}
		if len(t.DependsOn) > 0 {
			fmt.Printf("%s %s\n", dim("depends_on:"), strings.Join(t.DependsOn, ", "))
		}
		if assignment, exists := assignments[t.ID]; exists {
			fmt.Printf("%s %s\n", dim("workflow_id:"), assignment.WorkflowID)
			if assignment.WorktreePath != "" {
				fmt.Printf("%s %s\n", dim("worktree_path:"), assignment.WorktreePath)
			}
		}
		if t.Content != "" {
			fmt.Printf("\n%s\n", t.Content)
		}
		if i < len(sorted)-1 {
			fmt.Println()
		}
	}

	return nil
}

func runTaskClean(cmd *cobra.Command, args []string) error {
	green := color.New(color.FgGreen).SprintFunc()
	yellow := color.New(color.FgYellow).SprintFunc()

	reg, err := registry.New()
	if err != nil {
		return fmt.Errorf("failed to load registry: %w", err)
	}

	projectName, err := getProjectName()
	if err != nil {
		return err
	}

	tasks, err := loadProjectTasks(reg, projectName)
	if err != nil {
		return fmt.Errorf("failed to load tasks: %w", err)
	}

	// Find completed tasks
	var completedTasks []*Task
	for _, t := range tasks {
		if t.Status == "completed" {
			completedTasks = append(completedTasks, t)
		}
	}

	if len(completedTasks) == 0 {
		if taskJSON {
			return printJSON(taskMutationJSONPayload{
				OK:      true,
				Action:  "clean",
				Project: projectName,
			})
		}
		fmt.Printf("%s No completed tasks to clean in project '%s'\n", yellow("!"), projectName)
		return nil
	}

	// Show what will be deleted
	if !taskJSON {
		fmt.Printf("Found %d completed task(s) to delete:\n", len(completedTasks))
		for _, t := range completedTasks {
			fmt.Printf("  - %s\n", t.Name)
		}
	}

	// Confirmation prompt (unless --force)
	if !taskForce {
		if taskJSON {
			return newTaskError("invalid_input", "task clean requires --force when --json is enabled")
		}
		fmt.Printf("\n%s This will permanently delete these tasks.\n", yellow("⚠"))
		fmt.Print("\nAre you sure? (y/N): ")

		var response string
		fmt.Scanln(&response)
		response = strings.ToLower(strings.TrimSpace(response))

		if response != "y" && response != "yes" {
			fmt.Println("\nCancelled.")
			return nil
		}
	}

	unlock, err := lockProject(reg, projectName)
	if err != nil {
		return err
	}
	defer unlock()

	deleted, kept, err := cleanTasks(reg, projectName, completedTasks)
	if err != nil {
		return err
	}

	if taskJSON {
		return printJSON(struct {
			OK      bool     `json:"ok"`
			Action  string   `json:"action"`
			Project string   `json:"project"`
			Deleted int      `json:"deleted"`
			Kept    []string `json:"kept,omitempty"`
		}{
			OK:      true,
			Action:  "clean",
			Project: projectName,
			Deleted: deleted,
			Kept:    kept,
		})
	}

	if len(kept) > 0 {
		fmt.Printf("%s Kept %s: still the parent of other tasks\n", yellow("!"), strings.Join(kept, ", "))
	}
	fmt.Printf("%s Deleted %d completed task(s)\n", green("✓"), deleted)

	return nil
}

func runTaskDelete(cmd *cobra.Command, args []string) error {
	green := color.New(color.FgGreen).SprintFunc()
	blue := color.New(color.FgBlue).SprintFunc()
	yellow := color.New(color.FgYellow).SprintFunc()

	taskArg := args[0]

	reg, err := registry.New()
	if err != nil {
		return fmt.Errorf("failed to load registry: %w", err)
	}

	projectName, taskRef, err := resolveTaskProjectAndRef(taskArg)
	if err != nil {
		return err
	}

	task, err := resolveTaskRef(reg, projectName, taskRef)
	if err != nil {
		return err
	}
	name := task.Name
	taskPath := task.FilePath
	taskID := task.ID

	// Show what will be deleted
	if !taskJSON {
		fmt.Printf("%s Deleting task:%s (project: %s)\n", blue("→"), name, projectName)
		fmt.Printf("  Path: %s\n", taskPath)
	}

	// Confirmation prompt (unless --force)
	if !taskForce {
		if taskJSON {
			return newTaskError("invalid_input", "task delete requires --force when --json is enabled")
		}
		fmt.Printf("\n%s This will permanently delete this task.\n", yellow("⚠"))
		fmt.Print("\nAre you sure? (y/N): ")

		var response string
		fmt.Scanln(&response)
		response = strings.ToLower(strings.TrimSpace(response))

		if response != "y" && response != "yes" {
			fmt.Println("\nCancelled.")
			return nil
		}
	}

	unlock, err := lockProject(reg, projectName)
	if err != nil {
		return err
	}
	defer unlock()

	// The task was read before the prompt: record the state that is deleted.
	current := task
	if fresh, loadErr := loadTask(task.FilePath); loadErr == nil {
		current = fresh
	}
	change := beginTaskChange(reg, projectName, current, logActor(""))
	if err := deleteTask(reg, projectName, task); err != nil {
		if !isNotFound(err) {
			change.commitOnDisk("task.deleted", task.FilePath, err)
		}
		return err
	}
	change.commit("task.deleted", nil, "", nil)

	if taskJSON {
		return printJSON(taskMutationJSONPayload{
			OK:      true,
			Action:  "delete",
			Project: projectName,
			Task:    name,
			ID:      taskID,
		})
	}

	fmt.Printf("%s Deleted task:%s\n", green("✓"), name)
	return nil
}

// setTaskStatus validates newStatus and applies it to task, enforcing the
// completed -> non-completed transition guard. It mutates task.Status but does
// not persist the task; callers are responsible for saving. Shared by the CLI
// status command and the web PATCH handler so validation stays identical.
func setTaskStatus(task *Task, newStatus string) error {
	newStatus = strings.ToLower(newStatus)

	if !validTaskStatuses[newStatus] {
		return newTaskError("invalid_input", "invalid status '%s'. Use: pending, in_progress, or completed", newStatus)
	}

	if task.Status == "completed" && newStatus != "completed" {
		return newTaskError(
			"invalid_transition",
			"invalid status transition for task '%s': completed -> %s",
			task.Name,
			newStatus,
		)
	}

	if newStatus == "completed" && task.Status != "completed" {
		task.CompletedAt = taskTimestamp(taskNow())
		task.CompletionCountsAt = ""
	}
	task.Status = newStatus
	return nil
}

func runTaskStatus(cmd *cobra.Command, args []string) error {
	green := color.New(color.FgGreen).SprintFunc()

	taskArg := args[0]
	newStatus := strings.ToLower(args[1])

	// Validate status before touching the registry to preserve CLI behavior.
	if !validTaskStatuses[newStatus] {
		return newTaskError("invalid_input", "invalid status '%s'. Use: pending, in_progress, or completed", newStatus)
	}
	hold, err := parseCompletionHold(taskHold, newStatus)
	if err != nil {
		return err
	}

	reg, err := registry.New()
	if err != nil {
		return fmt.Errorf("failed to load registry: %w", err)
	}

	projectName, taskRef, err := resolveTaskProjectAndRef(taskArg)
	if err != nil {
		return err
	}

	unlock, err := lockProject(reg, projectName)
	if err != nil {
		return err
	}
	defer unlock()

	task, err := resolveTaskRef(reg, projectName, taskRef)
	if err != nil {
		return err
	}
	taskName := task.Name

	if hold > 0 && task.Status == "completed" {
		// Dependents may already have been claimed: a hold now would not undo that.
		return newTaskError("invalid_transition", "task '%s' is already completed; --hold only applies when completing", taskName)
	}
	change := beginTaskChange(reg, projectName, task, logActor(""))
	if err := setTaskStatus(task, newStatus); err != nil {
		return err
	}
	if hold > 0 {
		applyCompletionHold(task, hold, taskNow())
	}
	if err := saveTask(task); err != nil {
		return fmt.Errorf("failed to save task: %w", err)
	}
	change.commit("task.status", task, "", nil)
	holdUntil, held := completionHeldUntil(task, taskNow())

	if taskJSON {
		payload := taskMutationJSONPayload{
			OK:      true,
			Action:  "status",
			Project: projectName,
			Task:    taskName,
			ID:      task.ID,
			Status:  newStatus,
		}
		if held {
			payload.HoldUntil = holdUntil.Format(time.RFC3339)
		}
		return printJSON(payload)
	}

	if held {
		fmt.Printf("%s Updated task '%s' status to '%s' (%s)\n", green("✓"), taskName, newStatus, formatHoldNote(holdUntil))
		return nil
	}
	fmt.Printf("%s Updated task '%s' status to '%s'\n", green("✓"), taskName, newStatus)
	return nil
}

func runTaskAssign(cmd *cobra.Command, args []string) error {
	green := color.New(color.FgGreen).SprintFunc()

	if strings.TrimSpace(taskWorkflowID) == "" {
		return newTaskError("invalid_input", "--workflow-id is required")
	}

	reg, err := registry.New()
	if err != nil {
		return fmt.Errorf("failed to load registry: %w", err)
	}
	projectName, taskRef, err := resolveTaskProjectAndRef(args[0])
	if err != nil {
		return err
	}

	unlock, err := lockProject(reg, projectName)
	if err != nil {
		return err
	}
	defer unlock()

	task, err := resolveTaskRef(reg, projectName, taskRef)
	if err != nil {
		return err
	}

	if task.Human {
		return newTaskError("conflict", "task '%s' is for the human: agents can't be assigned to it", task.Name)
	}

	assignments, err := loadTaskAssignments(reg, projectName)
	if err != nil {
		return fmt.Errorf("failed to load assignments: %w", err)
	}

	workflowID := strings.TrimSpace(taskWorkflowID)
	if existing, ok := assignments[task.ID]; ok && existing.WorkflowID != workflowID && !taskForce {
		return newTaskError("conflict", "task '%s' is already assigned to workflow '%s' (use --force to take it over)", task.Name, existing.WorkflowID)
	}

	change := beginTaskChange(reg, projectName, task, logActor(workflowID))
	assignment := taskAssignment{
		TaskID:       task.ID,
		TaskName:     task.Name,
		WorkflowID:   workflowID,
		WorktreePath: strings.TrimSpace(taskWorktreePath),
		UpdatedAt:    time.Now().UTC().Format(time.RFC3339),
	}
	assignments[task.ID] = assignment

	if err := saveTaskAssignments(reg, projectName, assignments); err != nil {
		return fmt.Errorf("failed to save assignments: %w", err)
	}
	change.commit("task.claimed", task, "", nil)

	if taskJSON {
		return printJSON(struct {
			OK         bool           `json:"ok"`
			Action     string         `json:"action"`
			Project    string         `json:"project"`
			Task       string         `json:"task"`
			ID         string         `json:"id"`
			Assignment taskAssignment `json:"assignment"`
		}{
			OK:         true,
			Action:     "assign",
			Project:    projectName,
			Task:       task.Name,
			ID:         task.ID,
			Assignment: assignment,
		})
	}

	fmt.Printf("%s Assigned task '%s' to workflow '%s'\n", green("✓"), task.Name, assignment.WorkflowID)
	return nil
}

func runTaskUnassign(cmd *cobra.Command, args []string) error {
	green := color.New(color.FgGreen).SprintFunc()

	reg, err := registry.New()
	if err != nil {
		return fmt.Errorf("failed to load registry: %w", err)
	}
	if taskUnassignAll {
		projectName, projectErr := getProjectName()
		if projectErr != nil {
			return projectErr
		}
		unlock, lockErr := lockProject(reg, projectName)
		if lockErr != nil {
			return lockErr
		}
		defer unlock()
		assignments, loadErr := loadTaskAssignments(reg, projectName)
		if loadErr != nil {
			return fmt.Errorf("failed to load assignments: %w", loadErr)
		}
		removed := 0
		workflowID := strings.TrimSpace(taskWorkflowID)
		var released []string
		for key, assignment := range assignments {
			if assignment.WorkflowID == workflowID {
				delete(assignments, key)
				released = append(released, assignment.TaskName)
				removed++
			}
		}
		if removed == 0 {
			return newTaskError("not_found", "no assignments found for workflow '%s' in project '%s'", workflowID, projectName)
		}
		sort.Strings(released)
		changes := map[string]*taskChange{}
		for _, name := range released {
			if task, loadErr := loadTask(getTaskPath(reg, projectName, name)); loadErr == nil {
				changes[name] = beginTaskChange(reg, projectName, task, logActor(""))
			}
		}
		if saveErr := saveTaskAssignments(reg, projectName, assignments); saveErr != nil {
			return fmt.Errorf("failed to save assignments: %w", saveErr)
		}
		// Every claim is gone already: a task that fails to go back to
		// pending still gets the record of what did change, and the others
		// are still released.
		var releaseFailed error
		for _, name := range released {
			path := getTaskPath(reg, projectName, name)
			if task, loadErr := loadTask(path); loadErr == nil {
				change := changes[name]
				if releaseErr := releaseTask(task); releaseErr != nil {
					if releaseFailed == nil {
						releaseFailed = releaseErr
					}
					if change != nil {
						change.commitOnDisk("task.released", path, releaseErr)
					}
					continue
				}
				if change != nil {
					change.commit("task.released", task, "", nil)
				}
			}
		}
		if releaseFailed != nil {
			return releaseFailed
		}
		if taskJSON {
			return printJSON(struct {
				OK         bool   `json:"ok"`
				Action     string `json:"action"`
				Project    string `json:"project"`
				WorkflowID string `json:"workflow_id"`
				Removed    int    `json:"removed"`
			}{
				OK:         true,
				Action:     "unassign",
				Project:    projectName,
				WorkflowID: workflowID,
				Removed:    removed,
			})
		}
		fmt.Printf("%s Unassigned %d task(s) from workflow '%s'\n", green("✓"), removed, workflowID)
		return nil
	}

	projectName, taskRef, projectErr := resolveTaskProjectAndRef(args[0])
	if projectErr != nil {
		return projectErr
	}
	unlock, lockErr := lockProject(reg, projectName)
	if lockErr != nil {
		return lockErr
	}
	defer unlock()
	task, taskErr := resolveTaskRef(reg, projectName, taskRef)
	if taskErr != nil {
		return taskErr
	}

	change := beginTaskChange(reg, projectName, task, logActor(""))
	if releaseErr := releaseClaim(reg, projectName, task); releaseErr != nil {
		change.commitOnDisk("task.released", task.FilePath, releaseErr)
		return releaseErr
	}
	change.commit("task.released", task, "", nil)

	if taskJSON {
		return printJSON(taskMutationJSONPayload{
			OK:      true,
			Action:  "unassign",
			Project: projectName,
			Task:    task.Name,
			ID:      task.ID,
		})
	}
	fmt.Printf("%s Unassigned task '%s'\n", green("✓"), task.Name)
	return nil
}
