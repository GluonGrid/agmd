package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"agmd/pkg/registry"

	"github.com/spf13/cobra"
)

// logEventTypes are the events others may report with `log add` (design,
// section 2.4). task.*, rule.* and intent.* records are agmd's own.
var logEventTypes = map[string]bool{
	"job.queued": true, "job.no_task": true, "job.started": true, "job.beat": true,
	"job.parked": true, "job.resumed": true, "job.ended": true,
	"mr.opened": true, "mr.reviewed": true, "mr.merged": true, "mr.closed": true,
	"deploy.ok": true, "deploy.rolled_back": true,
	"decision.filed": true, "decision.answered": true, "decision.continued": true, "decision.closed": true,
	"human.done": true, "human.reopened": true,
	"schedule.fired": true, "artifact.shared": true,
	"turn.opened": true, "turn.prompt": true, "turn.declared": true, "turn.tool": true,
	"turn.denied": true, "turn.would_deny": true, "turn.closed": true,
	"ledger.error": true,
}

var (
	logType    string
	logProject string
	logTask    string
	logRef     string
	logKey     string
	logActorF  string
	logWhy     string
	logData    string
	logTurn    string
	logSince   string
	logLimit   int
	logShadow  bool
)

var logCmd = &cobra.Command{
	Use:   "log",
	Short: "The journal: what happened to the board",
	PersistentPreRun: func(cmd *cobra.Command, args []string) {
		cmd.SilenceUsage = true
		cmd.SilenceErrors = true
	},
	Long: `The journal: an append-only record of what happened, kept by agmd.

Every agmd command that changes a task writes a task.* record by itself
(task.created, task.status, task.claimed, task.released, task.commented,
task.comment_deleted, task.updated, task.reopened, task.replaced,
task.moved, task.deleted, task.dep) with the changed fields before and
after. Others report outside events (jobs, merge requests, deploys,
decisions, turns) with 'log add'.

Files: ~/.agmd/log/<project>/<YYYY-MM>.jsonl; records without a project in
log/_/, turn.* records in log/_turn/.

Commands:
  add   --type T [--project P --task T --ref R --key K --actor A --why W --data JSON]
  list  [--project P --task T --type 'mr.*' --turn ID --since ISO --limit N] (newest first)
  show  <id>

Exit codes of 'add': 0 written (or the key was already there: the first
record's id is printed), 2 bad arguments or an unknown type, 3 the task does
not exist (the event is still written, with "task_missing": true), 5 the
rule refused (written as rule.refused).

Rules (an event with --task changes the task, in the same lock):
  job.queued         claim for job-<jid>, in_progress (held by a live other
                     claim: refused; data.force takes it over)
  job.beat           heartbeat of job-<jid>'s claims
  job.ended          release what job-<jid> still holds, comment
  mr.opened          hold in-review-<repo>-mr<n> (data.review=false:
                     merge-wait-...), comment the link; takes back a
                     task its own job (data.job) completed within 24h
  mr.reviewed        hold merge-wait-<repo>-mr<n>, comment the verdict
  mr.merged          completed (also under a live job's claim), comment
                     "Merged: <url>"
  mr.closed          release this request's hold, comment
  decision.answered  with data.settles=true: completed, comment the answer
  deploy.*           comment on an open task (a completed one: journal only)
A rule that would change or comment a completed task is refused; the same
terminal event again (another key) is journal-only. job.queued, mr.opened
and mr.reviewed after the end of their job or request: rule.skipped, exit 0.
--shadow writes rule.would and changes nothing.

Intents: mr.merged/closed, job.ended, decision.*, deploy.* (matched by
--ref) and every task.* record fire the waiting intents they match (see
'agmd intent --help'). A shadow event fires nothing.`,
}

var logAddCmd = &cobra.Command{
	Use:   "add",
	Short: "Report an event; prints its id",
	Long: `Report an outside event to the journal and print its id.

--key is the idempotency key, per task: when that project's journal already
holds it for the same task, nothing is written and the first record's id is
printed (exit 0). The same key for two tasks applies to each once. A
--shadow report keeps its key apart: the live report of the same event still
runs. Keys are kept for good. --actor defaults to $AGMD_ACTOR, else "cli". The turn id is
read from $AGMD_TURN_FILE (ignored when older than 6 hours). --why and
--data pass through the word list of $AGMD_REDACT.

Rules read --ref (job:<jid>, 'mr:<repo>!<n>') and --data: url, review,
verdict, status (job.ended), force (job.queued), settles and answer
(decision.answered). See 'agmd log --help' for the table. --shadow writes
rule.would with what the rule would do and changes nothing.

Examples:
  agmd log add --type mr.merged --project agents --task android-intent-view \
    --ref 'mr:agents!84' --key 'mr.merged:agents!84' --actor agent-run \
    --why "Merged: <url>" --data '{"by":"user"}'`,
	Args: cobra.NoArgs,
	RunE: runLogAdd,
}

var logListCmd = &cobra.Command{
	Use:   "list",
	Short: "List journal records, newest first",
	Long: `List journal records, newest first.

Without --project every project's journal and the one without a project are
read; turn records only with --turn or a --type that matches turn.*.
--type takes a pattern (mr.*). --since takes 2026-11-30 or an RFC 3339 time.
--limit 0 lists everything (default 50). Lines that are not records are
skipped and counted ("1 unreadable line" on stderr; "unreadable" in JSON).`,
	Args: cobra.NoArgs,
	RunE: runLogList,
}

var logShowCmd = &cobra.Command{
	Use:   "show <id>",
	Short: "Show one journal record",
	Args:  cobra.ExactArgs(1),
	RunE:  runLogShow,
}

func init() {
	rootCmd.AddCommand(logCmd)
	logCmd.AddCommand(logAddCmd, logListCmd, logShowCmd)

	logAddCmd.Flags().StringVar(&logType, "type", "", "Event type (job.*, mr.*, deploy.*, decision.*, ...)")
	logAddCmd.Flags().StringVar(&logProject, "project", "", "Project of the event (none: the journal log/_/)")
	logAddCmd.Flags().StringVar(&logTask, "task", "", "Task name or id (needs --project, or project/task)")
	logAddCmd.Flags().StringVar(&logRef, "ref", "", "The outside thing: mr:<repo>!<n>, job:<jid>, ...")
	logAddCmd.Flags().StringVar(&logKey, "key", "", "Idempotency key: a repeat writes nothing and prints the first id")
	logAddCmd.Flags().StringVar(&logActorF, "actor", "", "Who caused it (default $AGMD_ACTOR or \"cli\")")
	logAddCmd.Flags().StringVar(&logWhy, "why", "", "One line a human can read")
	logAddCmd.Flags().StringVar(&logData, "data", "", "A JSON object with details")
	logAddCmd.Flags().BoolVar(&logShadow, "shadow", false, "Write rule.would instead of applying the rule")
	logAddCmd.Flags().BoolVar(&taskJSON, "json", false, "Output as JSON")

	logListCmd.Flags().StringVar(&logProject, "project", "", "Only this project's journal (_ = no project, _turn = turns)")
	logListCmd.Flags().StringVar(&logTask, "task", "", "Only records of this task (name, or project/name)")
	logListCmd.Flags().StringVar(&logType, "type", "", "Only this type or pattern (mr.*)")
	logListCmd.Flags().StringVar(&logTurn, "turn", "", "Only records of this turn (an id or its start)")
	logListCmd.Flags().StringVar(&logSince, "since", "", "Only records at or after this time (2026-11-30 or RFC 3339)")
	logListCmd.Flags().IntVar(&logLimit, "limit", 50, "At most N records, the newest (0 = all)")
	logListCmd.Flags().BoolVar(&taskJSON, "json", false, "Output as JSON")

	logShowCmd.Flags().BoolVar(&taskJSON, "json", false, "Output as JSON")
}

func runLogAdd(cmd *cobra.Command, args []string) error {
	typ := strings.TrimSpace(logType)
	if typ == "" {
		return newTaskError("invalid_input", "--type is required")
	}
	if !logEventTypes[typ] {
		return newTaskError("invalid_input", "unknown event type '%s' (task.*, rule.*, intent.* and track.* are written by agmd itself)", typ)
	}
	project, taskRef := strings.TrimSpace(logProject), strings.TrimSpace(logTask)
	if p, t, ok := parseTaskRef(taskRef); ok {
		if project != "" && project != p {
			return newTaskError("invalid_input", "--task %s names project '%s', but --project is '%s'", taskRef, p, project)
		}
		project, taskRef = p, t
	}
	if taskRef != "" && project == "" {
		return newTaskError("invalid_input", "--task needs --project (or --task project/task)")
	}
	if taskRef != "" {
		if err := validateName("task", taskRef); err != nil {
			return err
		}
	}
	if project != "" {
		if err := validateName("project", project); err != nil {
			return err
		}
		if err := refuseJournalProject(project); err != nil {
			return err
		}
	}
	var data json.RawMessage
	var obj map[string]any
	if strings.TrimSpace(logData) != "" {
		if err := json.Unmarshal([]byte(logData), &obj); err != nil || obj == nil {
			return newTaskError("invalid_input", "--data must be a JSON object")
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, []byte(logData)); err != nil {
			return newTaskError("invalid_input", "--data must be a JSON object")
		}
		data = compact.Bytes()
	}

	reg, err := registry.New()
	if err != nil {
		return fmt.Errorf("failed to load registry: %w", err)
	}
	rec := &logRecord{
		Type:    typ,
		Key:     strings.TrimSpace(logKey),
		Project: project,
		Task:    taskRef,
		Actor:   logActor(""),
		Ref:     strings.TrimSpace(logRef),
		Why:     strings.TrimSpace(logWhy),
		Data:    data,
		Shadow:  logShadow,
	}
	if reservedKey(rec.Key) {
		return newTaskError("invalid_input", "--key must not start with '%s' or '%s' (agmd's own index lines)", logEndPrefix, logShadowPrefix)
	}
	if a := strings.TrimSpace(logActorF); a != "" {
		rec.Actor = a
	}
	// The project lock keeps the task check (and, later, the rules) one step
	// with the write. A project that has no folder has no task to lock.
	if project != "" {
		if _, statErr := os.Stat(getTaskDir(reg, project)); statErr == nil {
			unlock, err := lockProject(reg, project)
			if err != nil {
				return err
			}
			defer unlock()
		}
	}
	var task *Task
	if taskRef != "" {
		if t, err := resolveTaskRef(reg, project, taskRef); err == nil {
			task, rec.Task = t, t.Name
		} else {
			rec.TaskMissing = true
		}
	}

	// A repeat is known before the rule runs: it changes nothing.
	id, repeat, err := lookupLogKey(reg, rec)
	if err != nil {
		return err
	}
	var res *ruleResult
	var ruleErr error
	if !repeat {
		id, repeat, res, ruleErr = addEventWithRule(reg, rec, task, obj, logShadow)
		if id == "" {
			return ruleErr
		}
	}
	if taskJSON {
		if err := printJSON(struct {
			OK     bool        `json:"ok"`
			ID     string      `json:"id"`
			Repeat bool        `json:"repeat,omitempty"`
			Rule   *ruleResult `json:"rule,omitempty"`
		}{OK: ruleErr == nil, ID: id, Repeat: repeat, Rule: res}); err != nil {
			return err
		}
	} else if res != nil {
		fmt.Println(id + " " + formatRuleResult(res))
	} else {
		fmt.Println(id)
	}
	if ruleErr != nil {
		return ruleErr
	}
	if rec.TaskMissing && !repeat {
		return newTaskError("not_found", "task '%s' not found in project '%s' (the event is recorded as %s)", taskRef, project, id)
	}
	return nil
}

func runLogList(cmd *cobra.Command, args []string) error {
	reg, err := registry.New()
	if err != nil {
		return fmt.Errorf("failed to load registry: %w", err)
	}
	project, taskName := strings.TrimSpace(logProject), strings.TrimSpace(logTask)
	if p, t, ok := parseTaskRef(taskName); ok {
		if project != "" && project != p {
			return newTaskError("invalid_input", "--task %s names project '%s', but --project is '%s'", taskName, p, project)
		}
		project, taskName = p, t
	}
	if project != "" {
		if err := validateName("project", project); err != nil {
			return err
		}
	}
	typePattern := strings.TrimSpace(logType)
	if typePattern != "" {
		if _, err := path.Match(typePattern, ""); err != nil {
			return newTaskError("invalid_input", "invalid --type pattern '%s'", typePattern)
		}
	}
	var since time.Time
	if s := strings.TrimSpace(logSince); s != "" {
		if since, err = parseLogSince(s); err != nil {
			return err
		}
	}
	if logLimit < 0 {
		return newTaskError("invalid_input", "--limit must be 0 or more")
	}

	root := getLogRoot(reg)
	var dirs []string
	if project != "" {
		dirs = []string{project}
	} else {
		entries, _ := os.ReadDir(root)
		withTurns := strings.TrimSpace(logTurn) != "" || (typePattern != "" && typeMayMatchTurn(typePattern))
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") || (e.Name() == logTurnDir && !withTurns) {
				continue
			}
			dirs = append(dirs, e.Name())
		}
	}

	var records []*logRecord
	unreadable := 0
	sinceMonth := ""
	if !since.IsZero() {
		sinceMonth = since.UTC().Format("2006-01")
	}
	for _, dir := range dirs {
		for _, file := range journalFiles(filepath.Join(root, dir)) {
			if sinceMonth != "" && strings.TrimSuffix(filepath.Base(file), ".jsonl") < sinceMonth {
				continue
			}
			recs, bad, err := readJournalFile(file)
			if err != nil {
				return err
			}
			unreadable += bad
			for _, rec := range recs {
				if logRecordMatches(rec, taskName, typePattern, since) {
					records = append(records, rec)
				}
			}
		}
	}
	// Oldest first by the time in the id; records of one journal keep their
	// file order. Then newest first.
	sort.SliceStable(records, func(i, j int) bool {
		return logIDTime(records[i].ID) < logIDTime(records[j].ID)
	})
	for i, j := 0, len(records)-1; i < j; i, j = i+1, j-1 {
		records[i], records[j] = records[j], records[i]
	}
	if logLimit > 0 && len(records) > logLimit {
		records = records[:logLimit]
	}

	if taskJSON {
		if records == nil {
			records = []*logRecord{}
		}
		return printJSON(struct {
			Records    []*logRecord `json:"records"`
			Unreadable int          `json:"unreadable"`
		}{records, unreadable})
	}
	if len(records) == 0 {
		fmt.Println("No records.")
	}
	for _, rec := range records {
		fmt.Println(formatLogRecord(rec))
	}
	if unreadable > 0 {
		fmt.Fprintf(os.Stderr, "%d unreadable line%s\n", unreadable, plural(unreadable))
	}
	return nil
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func logRecordMatches(rec *logRecord, taskName, typePattern string, since time.Time) bool {
	if taskName != "" && rec.Task != taskName {
		return false
	}
	if typePattern != "" {
		if ok, _ := path.Match(typePattern, rec.Type); !ok {
			return false
		}
	}
	if turn := strings.TrimSpace(logTurn); turn != "" && (rec.Turn == "" || !strings.HasPrefix(rec.Turn, turn)) {
		return false
	}
	if !since.IsZero() {
		t, err := time.Parse(time.RFC3339, rec.T)
		if err != nil || t.Before(since) {
			return false
		}
	}
	return true
}

// typeMayMatchTurn: does a --type pattern ask for turn records?
func typeMayMatchTurn(pattern string) bool {
	return strings.HasPrefix(pattern, "turn.") || strings.HasPrefix(pattern, "*") || pattern == "turn*"
}

func parseLogSince(s string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t, nil
	}
	return time.Time{}, newTaskError("invalid_input", "invalid --since '%s': use 2026-11-30 or 2026-11-30T05:10:00Z", s)
}

// formatLogRecord is one line: time, id, type, project/task, the changes,
// why and actor.
func formatLogRecord(rec *logRecord) string {
	parts := []string{rec.T, rec.ID, rec.Type}
	where := rec.Project
	if where == "" {
		where = "-"
	}
	if rec.Task != "" {
		where += "/" + rec.Task
	}
	parts = append(parts, where)
	if changes := formatLogChanges(rec); changes != "" {
		parts = append(parts, changes)
	}
	if rec.TaskMissing {
		parts = append(parts, "(task missing)")
	}
	if len(rec.Data) > 0 {
		parts = append(parts, string(rec.Data))
	}
	if rec.Why != "" {
		parts = append(parts, "- "+rec.Why)
	}
	if rec.Actor != "" {
		parts = append(parts, "["+rec.Actor+"]")
	}
	return strings.Join(parts, "  ")
}

func formatLogChanges(rec *logRecord) string {
	keys := map[string]bool{}
	for k := range rec.Before {
		keys[k] = true
	}
	for k := range rec.After {
		keys[k] = true
	}
	names := make([]string, 0, len(keys))
	for k := range keys {
		names = append(names, k)
	}
	sort.Strings(names)
	var out []string
	for _, k := range names {
		b, hasB := rec.Before[k]
		a, hasA := rec.After[k]
		switch {
		case hasB && hasA:
			out = append(out, fmt.Sprintf("%s: %s -> %s", k, logValue(b), logValue(a)))
		case hasA:
			out = append(out, fmt.Sprintf("%s: %s", k, logValue(a)))
		default:
			out = append(out, fmt.Sprintf("%s: %s -> (deleted)", k, logValue(b)))
		}
	}
	return strings.Join(out, "; ")
}

func logValue(v any) string {
	if s, ok := v.(string); ok {
		if s == "" {
			return `""`
		}
		return s
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(raw)
}

func runLogShow(cmd *cobra.Command, args []string) error {
	id := strings.TrimSpace(args[0])
	month, ok := logIDMonth(id)
	if !ok {
		return newTaskError("invalid_input", "invalid record id '%s'", id)
	}
	reg, err := registry.New()
	if err != nil {
		return fmt.Errorf("failed to load registry: %w", err)
	}
	root := getLogRoot(reg)
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		recs, _, err := readJournalFile(filepath.Join(root, e.Name(), month+".jsonl"))
		if err != nil {
			return err
		}
		for _, rec := range recs {
			if rec.ID == id {
				if taskJSON {
					return printJSON(rec)
				}
				raw, err := json.MarshalIndent(rec, "", "  ")
				if err != nil {
					return err
				}
				fmt.Println(string(raw))
				return nil
			}
		}
	}
	return newTaskError("not_found", "record '%s' not found", id)
}
