package cmd

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"agmd/pkg/registry"

	"github.com/spf13/cobra"
)

// `agmd track`: the declaration of a turn (design, section 5.2): project,
// task or "no task because", and one line of what the orchestrator is about
// to do. It changes no task: it writes one track.declared record and prints
// "recorded <id>". The hook handlers read the id; agmd knows nothing about
// hooks.

var (
	trackProject string
	trackTask    string
	trackNoTask  string
	trackIntent  string
)

const (
	trackIntentMin = 8
	trackIntentMax = 200
	trackNoTaskMin = 12
)

var trackCmd = &cobra.Command{
	Use:   "track",
	Short: "Declare a turn: project, task or why none, and what you are about to do",
	Long: `Declare a turn: project, task (or why there is none) and one line of what
you are about to do. Writes one track.declared record to the journal and
prints "recorded <id>"; changes no task. Run it again when the turn moves to
another project or task.

  agmd track -p agents -t android-intent-view -i "Start the worker for the intents list"
  agmd track -p agents --no-task "the user asks for a one-off disk check" -i "Check the disk"
  agmd track --no-task "restart of a stuck watch, no project" -i "Restart the watch"

-i is required, 8 to 200 characters, one line. -t must be an open task of
-p (or -t project/task); --no-task needs 12 characters.

Exit codes: 2 a missing, too short or too long flag; 3 unknown project or
task; 4 the task is completed.`,
	Args: cobra.NoArgs,
	PersistentPreRun: func(cmd *cobra.Command, args []string) {
		cmd.SilenceUsage = true
		cmd.SilenceErrors = true
	},
	RunE: runTrack,
}

func init() {
	rootCmd.AddCommand(trackCmd)
	trackCmd.Flags().StringVarP(&trackProject, "project", "p", "", "Project")
	trackCmd.Flags().StringVarP(&trackTask, "task", "t", "", "The open task the turn works on")
	trackCmd.Flags().StringVar(&trackNoTask, "no-task", "", "Why the turn has no task (12 characters or more)")
	trackCmd.Flags().StringVarP(&trackIntent, "intent", "i", "", "What you are about to do, one line (8 to 200 characters)")
}

// validateTaskRefParts checks both halves of a project/task reference:
// neither may be empty ("agents/", "/fix") or unsafe.
func validateTaskRefParts(project, task string) error {
	if strings.TrimSpace(project) == "" || strings.TrimSpace(task) == "" {
		return newTaskError("invalid_input", "'%s/%s' needs a project and a task name", project, task)
	}
	if err := validateName("project", project); err != nil {
		return err
	}
	return validateName("task", task)
}

func runTrack(cmd *cobra.Command, args []string) error {
	intent, noTask := strings.TrimSpace(trackIntent), strings.TrimSpace(trackNoTask)
	project, taskRef := strings.TrimSpace(trackProject), strings.TrimSpace(trackTask)
	switch n := utf8.RuneCountInString(intent); {
	case intent == "":
		return newTaskError("invalid_input", `-i is required: what you are about to do, one line`)
	case strings.ContainsAny(intent, "\r\n"):
		return newTaskError("invalid_input", "-i must be one line")
	case n < trackIntentMin || n > trackIntentMax:
		return newTaskError("invalid_input", "-i must be %d to %d characters (it has %d)", trackIntentMin, trackIntentMax, n)
	}
	switch {
	case taskRef != "" && noTask != "":
		return newTaskError("invalid_input", "give -t or --no-task, not both")
	case taskRef == "" && noTask == "":
		return newTaskError("invalid_input", `give -t <task> or --no-task "<why the turn needs no task>"`)
	case noTask != "" && utf8.RuneCountInString(noTask) < trackNoTaskMin:
		return newTaskError("invalid_input", "--no-task needs %d characters or more: say why", trackNoTaskMin)
	case strings.ContainsAny(noTask, "\r\n"):
		return newTaskError("invalid_input", "--no-task must be one line")
	}
	if p, t, ok := parseTaskRef(taskRef); ok {
		// "agents/" (an unset variable) names no task: refuse it rather
		// than fall through to a declaration with no task and no reason.
		if err := validateTaskRefParts(p, t); err != nil {
			return err
		}
		if project != "" && project != p {
			return newTaskError("invalid_input", "-t %s names project '%s', but -p is '%s'", taskRef, p, project)
		}
		project, taskRef = p, t
	}
	if taskRef != "" && project == "" {
		return newTaskError("invalid_input", "-t needs -p (or -t project/task)")
	}

	reg, err := registry.New()
	if err != nil {
		return fmt.Errorf("failed to load registry: %w", err)
	}
	if project != "" {
		if err := requireProject(reg, project); err != nil {
			return err
		}
	}
	rec := &logRecord{Type: "track.declared", Project: project, Actor: logActor(""), Why: intent}
	if taskRef != "" {
		if err := validateName("task", taskRef); err != nil {
			return err
		}
		task, err := resolveTaskRef(reg, project, taskRef)
		if err != nil {
			return err
		}
		if task.Status == "completed" {
			return newTaskError("completed", "completed: reopen it or name another (task '%s')", task.Name)
		}
		rec.Task = task.Name
	} else {
		raw, err := json.Marshal(map[string]string{"no_task": noTask})
		if err != nil {
			return err
		}
		rec.Data = raw
	}
	id, _, err := writeLogRecord(reg, rec)
	if err != nil {
		return err
	}
	fmt.Println("recorded " + id)
	return nil
}
