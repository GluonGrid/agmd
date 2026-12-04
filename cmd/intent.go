package cmd

import (
	"fmt"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"agmd/pkg/registry"

	"github.com/spf13/cobra"
)

var (
	intentWhen       string
	intentFor        string
	intentDo         string
	intentWhy        string
	intentContext    string
	intentLinks      []string
	intentProject    string
	intentTask       string
	intentOwner      string
	intentExpires    string
	intentOnNegative string
	intentAuto       string
	intentSuspectedF bool
	intentStatusF    string
	intentNote       string
	intentInvalidF   string
	intentRunChecks  bool
)

var intentCmd = &cobra.Command{
	Use:   "intent",
	Short: "Promises with a trigger: when X, do Y",
	PersistentPreRun: func(cmd *cobra.Command, args []string) {
		cmd.SilenceUsage = true
		cmd.SilenceErrors = true
	},
	Long: `Intents: recorded promises "when X, do Y" with a trigger a program can check.

Files: ~/.agmd/intent/<project>/<id>.md (intent/_/ without a project).
Every change writes an intent.* record to the journal.

Triggers (--when):
` + intentTriggerForms + `
--for 24h is short for at: now plus 24 hours. Anything else is refused.

Status: suspected | waiting | fired | running | done | expired | cancelled | invalid

A waiting intent fires once, when its event is logged (agmd log add, or a
task.* record agmd writes itself); events are matched by --ref in any
project. At add it looks back: a task: or human: whose task is already
done, or an event already in the journal, fires at once. An event trigger
not found stays "checked: null" for agent-run to check (intent due lists
it). A negative outcome (mr.closed, ...) fires headed "did not happen", or
cancels with --on-negative cancel. --expires defaults to 14d (at most
90d); 'intent due' sets expired.

Commands:
  add         --when T --do "..." [--why --context --link --project --task
              --owner --expires --on-negative tell|cancel --auto CMD]
  add         --suspected --do "<the sentence>" [--project P]
  list        [--project P] [--status S|open|all] [--json]
  show        <id>
  done        <id> [--note "..."]
  reschedule  <id> --when T [--expires 14d]
  cancel      <id> [--why "..."]
  confirm     <id> --when T [--do "..."]      (a suspected one becomes real)
  dismiss     <id>                            (a suspected one was no promise)
  due         [--run-checks] [--json]         (for agent-run)
  checked     <id> [--invalid "<why>"]        (agent-run: lookback done)
  run         <id>                            (agent-run: fired -> running, or exit 5)
  delivered   <id>                            (agent-run: the owner has it)

Who may change a trigger (reschedule, confirm): the orchestrator and the
user any intent; anyone else only its own, never into check:, and it loses
its --auto. trigger_by/trigger_at record who set it; a check: runs only
when trigger_by is orchestrator or user.

Exit codes: 2 bad arguments or trigger, 3 not found, 5 not allowed in the
intent's status, or not for this actor (forbidden).`,
}

var intentAddCmd = &cobra.Command{
	Use:   "add",
	Short: "Record a promise; prints its id and status",
	Long: `Record a promise and print "<id> <status>".

--when is required (but with --suspected): one of
` + intentTriggerForms + `
--for 24h is short for at: now plus 24 hours.

A task: or human: trigger belongs to the project of its task (--project
may be left out). --owner is orchestrator, user or job-<jid> (default: the
actor when it is a job, else orchestrator). The actor ($AGMD_ACTOR, else
"cli") is created_by; a check: trigger or --auto from anyone but
orchestrator or user is set invalid by 'intent due'. --do, --why and
--context are one line each (line breaks become spaces).

Examples:
  agmd intent add --when 'mr:agents!84:merged' --do "Push the app-52 tag" \
    --why "CI builds the app only on app-* tags" --project agents --task android-intent-view
  agmd intent add --for 24h --do "Ask the user whether the fix holds"
  agmd intent add --suspected --do "I'll check the logs tomorrow"`,
	Args: cobra.NoArgs,
	RunE: runIntentAdd,
}

var intentListCmd = &cobra.Command{
	Use:   "list",
	Short: "List intents (open ones: not done, not cancelled)",
	Args:  cobra.NoArgs,
	RunE:  runIntentList,
}

var intentShowCmd = &cobra.Command{
	Use:   "show <id>",
	Short: "Show one intent",
	Args:  cobra.ExactArgs(1),
	RunE:  runIntentShow,
}

var intentDoneCmd = &cobra.Command{
	Use:   "done <id>",
	Short: "The promise was kept",
	Args:  cobra.ExactArgs(1),
	RunE:  runIntentDone,
}

var intentRescheduleCmd = &cobra.Command{
	Use:   "reschedule <id>",
	Short: "Wait again, for a new trigger (renews an expired one)",
	Args:  cobra.ExactArgs(1),
	RunE:  runIntentReschedule,
}

var intentCancelCmd = &cobra.Command{
	Use:   "cancel <id>",
	Short: "Drop the promise",
	Args:  cobra.ExactArgs(1),
	RunE:  runIntentCancel,
}

var intentConfirmCmd = &cobra.Command{
	Use:   "confirm <id>",
	Short: "A suspected promise is real: give it its trigger",
	Args:  cobra.ExactArgs(1),
	RunE:  runIntentConfirm,
}

var intentDismissCmd = &cobra.Command{
	Use:   "dismiss <id>",
	Short: "A suspected promise was no promise",
	Args:  cobra.ExactArgs(1),
	RunE:  runIntentDismiss,
}

var intentCheckedCmd = &cobra.Command{
	Use:   "checked <id>",
	Short: "agent-run: the lookback of an event trigger is done (--invalid: the thing does not exist)",
	Args:  cobra.ExactArgs(1),
	RunE:  runIntentChecked,
}

var intentRunCmd = &cobra.Command{
	Use:   "run <id>",
	Short: "agent-run: about to run the --auto command (fired -> running, else exit 5)",
	Args:  cobra.ExactArgs(1),
	RunE:  runIntentRun,
}

var intentDeliveredCmd = &cobra.Command{
	Use:   "delivered <id>",
	Short: "agent-run: the owner was told",
	Args:  cobra.ExactArgs(1),
	RunE:  runIntentDelivered,
}

func init() {
	rootCmd.AddCommand(intentCmd)
	intentCmd.AddCommand(intentAddCmd, intentListCmd, intentShowCmd, intentDoneCmd, intentRescheduleCmd,
		intentCancelCmd, intentConfirmCmd, intentDismissCmd, intentDueCmd, intentCheckedCmd,
		intentRunCmd, intentDeliveredCmd)

	f := intentAddCmd.Flags()
	f.StringVar(&intentWhen, "when", "", "The trigger (see the forms above)")
	f.StringVar(&intentFor, "for", "", "Short for at: now plus this (24h, 3d)")
	f.StringVar(&intentDo, "do", "", "What to do when it fires (one line)")
	f.StringVar(&intentWhy, "why", "", "Why (one line)")
	f.StringVar(&intentContext, "context", "", "What is needed to act after forgetting everything (one line)")
	f.StringArrayVar(&intentLinks, "link", nil, "A link (repeatable)")
	f.StringVar(&intentProject, "project", "", "Project (none: intent/_/)")
	f.StringVar(&intentTask, "task", "", "The task it belongs to (name, or project/name)")
	f.StringVar(&intentOwner, "owner", "", "orchestrator, user or job-<jid>")
	f.StringVar(&intentExpires, "expires", "", "Expires after this (default 14d, at most 90d)")
	f.StringVar(&intentOnNegative, "on-negative", "tell", "On a negative outcome: tell or cancel")
	f.StringVar(&intentAuto, "auto", "", "A command agent-run may run when it fires (allowlisted there)")
	f.BoolVar(&intentSuspectedF, "suspected", false, "A promise seen in prose, no trigger yet")
	f.BoolVar(&taskJSON, "json", false, "Output as JSON")

	intentListCmd.Flags().StringVar(&intentProject, "project", "", "Only this project (_ = none)")
	intentListCmd.Flags().StringVar(&intentStatusF, "status", "open", "A status, open or all")
	intentListCmd.Flags().BoolVar(&taskJSON, "json", false, "Output as JSON")
	intentShowCmd.Flags().BoolVar(&taskJSON, "json", false, "Output as JSON")
	intentDoneCmd.Flags().StringVar(&intentNote, "note", "", "What was done (one line)")
	intentRescheduleCmd.Flags().StringVar(&intentWhen, "when", "", "The new trigger")
	intentRescheduleCmd.Flags().StringVar(&intentFor, "for", "", "Short for at: now plus this")
	intentRescheduleCmd.Flags().StringVar(&intentExpires, "expires", "", "Expires after this (default 14d)")
	intentCancelCmd.Flags().StringVar(&intentWhy, "why", "", "Why it is dropped")
	intentConfirmCmd.Flags().StringVar(&intentWhen, "when", "", "The trigger")
	intentConfirmCmd.Flags().StringVar(&intentFor, "for", "", "Short for at: now plus this")
	intentConfirmCmd.Flags().StringVar(&intentDo, "do", "", "A better wording of what to do")
	intentConfirmCmd.Flags().StringVar(&intentExpires, "expires", "", "Expires after this (default 14d)")
	intentCheckedCmd.Flags().StringVar(&intentInvalidF, "invalid", "", "The thing does not exist: why (sets invalid)")
	for _, c := range []*cobra.Command{intentDoneCmd, intentRescheduleCmd, intentCancelCmd, intentConfirmCmd,
		intentDismissCmd, intentCheckedCmd, intentRunCmd, intentDeliveredCmd} {
		c.Flags().BoolVar(&taskJSON, "json", false, "Output as JSON")
	}
}

// oneLine folds line breaks and runs of spaces into one space.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

var intentDurationRE = regexp.MustCompile(`^([0-9]+)([dw])$`)

// parseIntentDuration reads 14d, 2w, 36h, 90m (more than zero).
func parseIntentDuration(flag, raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	var d time.Duration
	if m := intentDurationRE.FindStringSubmatch(raw); m != nil {
		unit := 24 * time.Hour
		if m[2] == "w" {
			unit *= 7
		}
		// A huge count would wrap around int64 into a short duration.
		n, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil || n > int64(math.MaxInt64/unit) {
			return 0, newTaskError("invalid_input", "invalid --%s '%s': too long", flag, raw)
		}
		d = time.Duration(n) * unit
	} else {
		var err error
		if d, err = time.ParseDuration(raw); err != nil {
			return 0, newTaskError("invalid_input", "invalid --%s '%s': use a duration like 14d, 2w, 36h or 90m", flag, raw)
		}
	}
	if d <= 0 {
		return 0, newTaskError("invalid_input", "--%s must be more than zero", flag)
	}
	return d, nil
}

var ownerJobRE = regexp.MustCompile(`^job-[A-Za-z0-9][A-Za-z0-9._-]*$`)

// setIntentTrigger gives in the trigger of --when or --for and its expiry,
// and clears what a former trigger left (fired, delivered, checked).
func setIntentTrigger(reg *registry.Registry, in *Intent, when, forDur, expires string, now time.Time) (intentTrigger, error) {
	when, forDur = strings.TrimSpace(when), strings.TrimSpace(forDur)
	switch {
	case when != "" && forDur != "":
		return intentTrigger{}, newTaskError("invalid_input", "give --when or --for, not both")
	case forDur != "":
		d, err := parseIntentDuration("for", forDur)
		if err != nil {
			return intentTrigger{}, err
		}
		if d < time.Second {
			return intentTrigger{}, newTaskError("invalid_input", "--for must be 1s or more")
		}
		// at: has whole seconds. Cut down, not up: with d of 1s or more
		// the time stays in the future, and --for 90d stays within 90 days.
		when = "at:" + now.Add(d).Truncate(time.Second).Format(time.RFC3339)
	case when == "":
		return intentTrigger{}, newTaskError("invalid_input", "--when is required: one of\n%s", intentTriggerForms)
	}
	tr, err := parseTrigger(when)
	if err != nil {
		return tr, err
	}
	if tr.taskBased() && in.Project != "" && in.Project != tr.Project {
		return tr, newTaskError("invalid_input", "%s belongs to project '%s', not '%s'", when, tr.Project, in.Project)
	}
	if err := checkNewTrigger(reg, &tr, now); err != nil {
		return tr, err
	}
	expiry := defaultIntentExpiry
	if strings.TrimSpace(expires) != "" {
		if expiry, err = parseIntentDuration("expires", expires); err != nil {
			return tr, err
		}
		if expiry > maxIntentWindow {
			return tr, newTaskError("invalid_input", "--expires is at most 90d")
		}
	}
	expiresAt := now.Add(expiry)
	if tr.Kind == "at" && !expiresAt.After(tr.At) {
		if strings.TrimSpace(expires) != "" {
			return tr, newTaskError("invalid_input", "--expires ends before %s", tr.String())
		}
		expiresAt = tr.At.Add(24 * time.Hour)
	}
	if tr.taskBased() {
		in.Project = tr.Project
	}
	in.When = tr.String()
	in.ExpiresAt = taskTimestamp(expiresAt)
	in.Checked, in.Fired, in.Delivered = nil, nil, nil
	return tr, nil
}

// armIntent is the lookback of a waiting intent: the task's state for
// task: and human:, the journal for an event trigger. What already
// happened fires it at once. at: and check: need no lookback. Returns the
// records of what changed. The caller holds the intent lock.
func armIntent(reg *registry.Registry, in *Intent, tr intentTrigger, now time.Time) ([]*logRecord, error) {
	stamp := taskTimestamp(now)
	switch {
	case tr.taskBased():
		in.Checked = &stamp
		return settleTaskIntent(reg, in, tr, nil, now), nil
	case tr.Ref != "":
		rec, outcome, detail, err := lookbackEvent(reg, tr)
		if err != nil || rec == nil {
			return nil, err
		}
		in.Checked = &stamp
		return []*logRecord{fireIntent(in, outcome, rec.ID, detail+" already, at "+rec.T, now)}, nil
	default:
		in.Checked = &stamp
	}
	return nil, nil
}

func runIntentAdd(cmd *cobra.Command, args []string) error {
	now := taskNow().UTC()
	in := &Intent{
		Status:     intentWaiting,
		OnNegative: strings.TrimSpace(intentOnNegative),
		Owner:      strings.TrimSpace(intentOwner),
		Auto:       oneLine(intentAuto),
		CreatedBy:  logActor(""),
		CreatedAt:  taskTimestamp(now),
		Turn:       currentTurnID(now),
		Do:         oneLine(intentDo),
		Why:        oneLine(intentWhy),
		Context:    oneLine(intentContext),
	}
	for _, l := range intentLinks {
		in.Links = append(in.Links, strings.Fields(l)...)
	}
	if in.Do == "" {
		return newTaskError("invalid_input", "--do is required: what to do when it fires")
	}
	if in.OnNegative != "tell" && in.OnNegative != "cancel" {
		return newTaskError("invalid_input", "--on-negative is tell or cancel")
	}
	switch {
	case in.Owner == "" && strings.HasPrefix(in.CreatedBy, "job-"):
		in.Owner = in.CreatedBy
	case in.Owner == "":
		in.Owner = "orchestrator"
	case in.Owner != "orchestrator" && in.Owner != "user" && !ownerJobRE.MatchString(in.Owner):
		return newTaskError("invalid_input", "--owner is orchestrator, user or job-<jid>")
	}
	if intentSuspectedF && (intentWhen != "" || intentFor != "" || in.Auto != "") {
		return newTaskError("invalid_input", "--suspected takes no --when, --for or --auto (confirm gives the trigger)")
	}

	reg, err := registry.New()
	if err != nil {
		return fmt.Errorf("failed to load registry: %w", err)
	}
	project, taskRef := strings.TrimSpace(intentProject), strings.TrimSpace(intentTask)
	if p, t, ok := parseTaskRef(taskRef); ok {
		if err := validateTaskRefParts(p, t); err != nil {
			return err
		}
		if project != "" && project != p {
			return newTaskError("invalid_input", "--task %s names project '%s', but --project is '%s'", taskRef, p, project)
		}
		project, taskRef = p, t
	}
	if project != "" {
		if err := requireProject(reg, project); err != nil {
			return err
		}
	}
	in.Project = project

	unlock, err := lockIntents(reg)
	if err != nil {
		return err
	}
	defer unlock()

	var tr intentTrigger
	if intentSuspectedF {
		in.Status = intentSuspected
		in.ExpiresAt = taskTimestamp(now.Add(defaultIntentExpiry))
		if intentExpires != "" {
			d, err := parseIntentDuration("expires", intentExpires)
			if err != nil {
				return err
			}
			if d > maxIntentWindow {
				return newTaskError("invalid_input", "--expires is at most 90d")
			}
			in.ExpiresAt = taskTimestamp(now.Add(d))
		}
	} else {
		if tr, err = setIntentTrigger(reg, in, intentWhen, intentFor, intentExpires, now); err != nil {
			return err
		}
		in.TriggerBy, in.TriggerAt = in.CreatedBy, in.CreatedAt
	}
	if taskRef != "" {
		if in.Project == "" {
			return newTaskError("invalid_input", "--task needs --project (or --task project/task)")
		}
		if err := validateName("task", taskRef); err != nil {
			return err
		}
		task, err := resolveTaskRef(reg, in.Project, taskRef)
		if err != nil {
			return err
		}
		in.Task = task.Name
	}

	// The id first (records name it), then the lookback, then one write:
	// a failed lookback leaves no intent behind.
	if err := assignIntentID(reg, in, now); err != nil {
		return err
	}
	recs := []*logRecord{intentRecord(in, "intent.created", in.Do, map[string]any{"status": in.Status, "owner": in.Owner})}
	if !intentSuspectedF {
		armed, err := armIntent(reg, in, tr, now)
		if err != nil {
			return err
		}
		recs = append(recs, armed...)
	}
	if err := createIntent(reg, in, now); err != nil {
		return err
	}
	writeIntentRecords(reg, recs)
	return printIntentResult(in, "")
}

// requireProject: a project agmd knows (it has a task folder).
func requireProject(reg *registry.Registry, project string) error {
	if err := validateTaskProject(project); err != nil {
		return err
	}
	if _, err := os.Stat(getTaskDir(reg, project)); err != nil {
		return newTaskError("not_found", "project '%s' not found", project)
	}
	return nil
}

// printIntentResult prints "<id> <status>" and what fired it, or the
// intent as JSON. note replaces the detail ("already done").
func printIntentResult(in *Intent, note string) error {
	if taskJSON {
		return printJSON(in)
	}
	line := in.ID + " " + in.Status
	switch {
	case note != "":
		line += " (" + note + ")"
	case in.Fired != nil && (in.Status == intentFired || in.Status == intentCancelled):
		line += " (" + in.Fired.Outcome + ": " + in.Fired.Detail + ")"
	}
	fmt.Println(line)
	return nil
}

func runIntentList(cmd *cobra.Command, args []string) error {
	reg, err := registry.New()
	if err != nil {
		return fmt.Errorf("failed to load registry: %w", err)
	}
	status := strings.TrimSpace(intentStatusF)
	known := status == "open" || status == "all"
	for _, s := range intentStatuses {
		known = known || s == status
	}
	if !known {
		return newTaskError("invalid_input", "--status is open, all or one of %s", strings.Join(intentStatuses, ", "))
	}
	var dirs []string
	if p := strings.TrimSpace(intentProject); p != "" {
		if err := validateName("project", p); err != nil {
			return err
		}
		dirs = []string{p}
	}
	list := []*Intent{}
	for _, in := range loadIntents(reg, dirs...) {
		if status == "all" || (status == "open" && intentOpen(in.Status)) || in.Status == status {
			list = append(list, in)
		}
	}
	if taskJSON {
		return printJSON(struct {
			Intents []*Intent `json:"intents"`
		}{list})
	}
	if len(list) == 0 {
		fmt.Println("No intents.")
	}
	for _, in := range list {
		fmt.Println(formatIntentLine(in))
	}
	return nil
}

// formatIntentLine: id, status, project/task, trigger, do, expiry.
func formatIntentLine(in *Intent) string {
	where := intentDirName(in.Project)
	if in.Task != "" {
		where += "/" + in.Task
	}
	status := in.Status
	if in.Fired != nil && in.Status == intentFired && in.Fired.Outcome == outcomeNegative {
		status += " (did not happen)"
	}
	when := in.When
	if when == "" {
		when = "-"
	}
	parts := []string{in.ID, status, where, when, "do: " + in.Do}
	if (in.Status == intentWaiting || in.Status == intentSuspected) && len(in.ExpiresAt) >= 10 {
		parts = append(parts, "(expires "+in.ExpiresAt[:10]+")")
	}
	if in.CreatedBy != "orchestrator" && in.CreatedBy != "user" && in.CreatedBy != "" {
		parts = append(parts, "[filed by "+in.CreatedBy+"]")
	}
	return strings.Join(parts, "  ")
}

func runIntentShow(cmd *cobra.Command, args []string) error {
	reg, err := registry.New()
	if err != nil {
		return fmt.Errorf("failed to load registry: %w", err)
	}
	in, err := findIntent(reg, args[0])
	if err != nil {
		return err
	}
	if taskJSON {
		return printJSON(in)
	}
	raw, err := os.ReadFile(intentPath(reg, in))
	if err != nil {
		return err
	}
	fmt.Print(string(raw))
	return nil
}
