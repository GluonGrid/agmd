package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"agmd/pkg/registry"
)

// The triggers of an intent (design 4.1). Every --when has one of these
// forms; free text is refused with the list.
//
//	mr:<repo>!<n>:merged         mr.merged; negative mr.closed
//	job:<jid>:done               job.ended with status done; negative any other
//	task:<project>/<task>:completed  the task completed (hold over); negative: gone
//	human:<project>/<task>:done  the same for a human task; negative: reopened, gone
//	decision:<token>:answered    decision.answered or .continued; negative .closed
//	deploy:<repo>:ok             deploy.ok; negative deploy.rolled_back
//	at:<time with zone>          the clock, at `intent due`
//	check:<shell>                exit 0, at `intent due --run-checks`
//
// Events are matched by their --ref (mr:<repo>!<n>, job:<jid>,
// decision:<token>, deploy:<repo>@<sha>), in any project's journal. task:
// and human: follow the task's state, read when one of its task.* records
// is written and at every `intent due`.

const intentTriggerForms = `  mr:<repo>!<n>:merged
  job:<jid>:done
  task:<project>/<task>:completed
  human:<project>/<task>:done
  decision:<token>:answered
  deploy:<repo>:ok
  at:<time with zone, e.g. 2026-12-04T09:00:00+01:00>
  check:<shell command, exit 0 = happened>`

type intentTrigger struct {
	Kind    string // mr, job, task, human, decision, deploy, at, check
	Ref     string // the --ref of the events: mr:<repo>!<n>, job:<jid>, decision:<tok>, deploy:<repo>
	Project string // task, human
	Task    string
	At      time.Time
	Shell   string
}

var (
	triggerMRRE       = regexp.MustCompile(`^mr:([^!\s:]+)!([0-9]+):merged$`)
	triggerJobRE      = regexp.MustCompile(`^job:([A-Za-z0-9][A-Za-z0-9._-]*):done$`)
	triggerTaskRE     = regexp.MustCompile(`^(task|human):([^/\s:]+)/([^/\s:]+):(completed|done)$`)
	triggerDecisionRE = regexp.MustCompile(`^decision:([A-Za-z0-9][A-Za-z0-9._-]*):answered$`)
	triggerDeployRE   = regexp.MustCompile(`^deploy:([^@\s:]+):ok$`)
)

func triggerError(when, why string) error {
	if why != "" {
		why = " (" + why + ")"
	}
	return newTaskError("invalid_input", "invalid --when '%s'%s: use one of\n%s", when, why, intentTriggerForms)
}

// parseTrigger reads a --when. It checks the form only; checkNewTrigger
// checks what must hold for a new one (a future time, an existing task).
func parseTrigger(when string) (intentTrigger, error) {
	when = strings.TrimSpace(when)
	switch {
	case strings.HasPrefix(when, "at:"):
		at, err := time.Parse(time.RFC3339, strings.TrimPrefix(when, "at:"))
		if err != nil {
			return intentTrigger{}, triggerError(when, "a time with its zone, RFC 3339")
		}
		return intentTrigger{Kind: "at", At: at}, nil
	case strings.HasPrefix(when, "check:"):
		shell := strings.TrimSpace(strings.TrimPrefix(when, "check:"))
		if shell == "" {
			return intentTrigger{}, triggerError(when, "an empty command")
		}
		return intentTrigger{Kind: "check", Shell: shell}, nil
	}
	if m := triggerMRRE.FindStringSubmatch(when); m != nil {
		return intentTrigger{Kind: "mr", Ref: "mr:" + m[1] + "!" + m[2]}, nil
	}
	if m := triggerJobRE.FindStringSubmatch(when); m != nil {
		return intentTrigger{Kind: "job", Ref: "job:" + m[1]}, nil
	}
	if m := triggerTaskRE.FindStringSubmatch(when); m != nil {
		if (m[1] == "task") != (m[4] == "completed") {
			return intentTrigger{}, triggerError(when, m[1]+": ends in :"+map[string]string{"task": "completed", "human": "done"}[m[1]])
		}
		if validateTaskProject(m[2]) != nil || validateName("task", m[3]) != nil {
			return intentTrigger{}, triggerError(when, "not a project/task name")
		}
		return intentTrigger{Kind: m[1], Project: m[2], Task: m[3]}, nil
	}
	if m := triggerDecisionRE.FindStringSubmatch(when); m != nil {
		return intentTrigger{Kind: "decision", Ref: "decision:" + m[1]}, nil
	}
	if m := triggerDeployRE.FindStringSubmatch(when); m != nil {
		return intentTrigger{Kind: "deploy", Ref: "deploy:" + m[1]}, nil
	}
	return intentTrigger{}, triggerError(when, "")
}

func (tr intentTrigger) taskBased() bool { return tr.Kind == "task" || tr.Kind == "human" }

// String is the canonical --when.
func (tr intentTrigger) String() string {
	switch tr.Kind {
	case "mr":
		return tr.Ref + ":merged"
	case "job":
		return tr.Ref + ":done"
	case "task":
		return "task:" + tr.Project + "/" + tr.Task + ":completed"
	case "human":
		return "human:" + tr.Project + "/" + tr.Task + ":done"
	case "decision":
		return tr.Ref + ":answered"
	case "deploy":
		return tr.Ref + ":ok"
	case "at":
		return "at:" + tr.At.Format(time.RFC3339)
	case "check":
		return "check:" + tr.Shell
	}
	return ""
}

// maxIntentWindow: the longest --expires, and the farthest at: time.
const (
	maxIntentWindow     = 90 * 24 * time.Hour
	defaultIntentExpiry = 14 * 24 * time.Hour
)

// checkNewTrigger checks a trigger given to add, reschedule or confirm:
// an at: time is in the future (at most 90 days); the task of task: or
// human: exists (its canonical name is put in the trigger) and, for
// human:, is a human task.
func checkNewTrigger(reg *registry.Registry, tr *intentTrigger, now time.Time) error {
	switch tr.Kind {
	case "at":
		if !tr.At.After(now) {
			return newTaskError("invalid_input", "at: %s is not in the future", tr.At.Format(time.RFC3339))
		}
		if tr.At.Sub(now) > maxIntentWindow {
			return newTaskError("invalid_input", "at: %s is more than 90 days away", tr.At.Format(time.RFC3339))
		}
	case "task", "human":
		task, err := resolveTaskRef(reg, tr.Project, tr.Task)
		if err != nil {
			return err
		}
		tr.Task = task.Name
		if tr.Kind == "human" && !task.Human {
			return newTaskError("invalid_input", "task '%s' is not a human task: use task:%s/%s:completed", task.Name, tr.Project, task.Name)
		}
	}
	return nil
}

// intentListens: can rec fire an intent? Shadow reports never do.
func intentListens(rec *logRecord) bool {
	if rec.Shadow {
		return false
	}
	switch rec.Type {
	case "mr.merged", "mr.closed", "job.ended", "decision.answered", "decision.continued",
		"decision.closed", "deploy.ok", "deploy.rolled_back":
		return true
	}
	return strings.HasPrefix(rec.Type, "task.") && rec.Project != "" && rec.Task != ""
}

// matchEvent: the outcome rec gives an intent waiting on an event trigger;
// "" when rec is not its event.
func (tr intentTrigger) matchEvent(rec *logRecord) (outcome, detail string) {
	if rec.Shadow {
		return "", ""
	}
	switch tr.Kind {
	case "mr":
		if rec.Ref != tr.Ref {
			return "", ""
		}
		switch rec.Type {
		case "mr.merged":
			return outcomePositive, "merged"
		case "mr.closed":
			return outcomeNegative, "closed, not merged"
		}
	case "job":
		if rec.Ref != tr.Ref || rec.Type != "job.ended" {
			return "", ""
		}
		ev, _ := parseRuleEvent(rec, logRecordData(rec))
		status := ""
		if ev != nil {
			status = ev.status
		}
		if status == "done" {
			return outcomePositive, "job ended done"
		}
		if status == "" {
			status = "without a status"
		}
		return outcomeNegative, "job ended " + status
	case "decision":
		if rec.Ref != tr.Ref {
			return "", ""
		}
		switch rec.Type {
		case "decision.answered":
			return outcomePositive, "answered"
		case "decision.continued":
			return outcomePositive, "continued with the recommendation"
		case "decision.closed":
			return outcomeNegative, "closed without an answer"
		}
	case "deploy":
		if rec.Ref != tr.Ref && !strings.HasPrefix(rec.Ref, tr.Ref+"@") {
			return "", ""
		}
		switch rec.Type {
		case "deploy.ok":
			return outcomePositive, "deployed " + rec.Ref
		case "deploy.rolled_back":
			return outcomeNegative, "rolled back " + rec.Ref
		}
	}
	return "", ""
}

// taskOutcome reads the task of a task: or human: trigger: positive once
// its completion counts (dependencySatisfied), negative when it is gone
// (or, for human:, reopened by rec). A completed task replaced by another
// gives retarget: the promise moves to the new task, as its dependents do.
func (tr intentTrigger) taskOutcome(reg *registry.Registry, rec *logRecord, now time.Time) (outcome, detail, retarget string) {
	task, err := loadTask(getTaskPath(reg, tr.Project, tr.Task))
	if err != nil {
		if !os.IsNotExist(err) {
			return "", "", ""
		}
		if rec != nil && rec.Type == "task.moved" {
			return outcomeNegative, fmt.Sprintf("task %s moved to %v", tr.Task, rec.After["project"]), ""
		}
		return outcomeNegative, "task " + tr.Task + " was deleted", ""
	}
	if task.Status == "completed" && task.ReplacedBy != "" && task.ReplacedBy != tr.Task {
		return "", "", task.ReplacedBy
	}
	if dependencySatisfied(task, now) {
		if tr.Kind == "human" {
			return outcomePositive, "human task " + tr.Task + " done", ""
		}
		return outcomePositive, "task " + tr.Task + " completed", ""
	}
	if tr.Kind == "human" && rec != nil && rec.Type == "task.reopened" {
		return outcomeNegative, "human task " + tr.Task + " reopened", ""
	}
	return "", "", ""
}

// settleTaskIntent applies taskOutcome to a waiting intent, following
// replacements (at most a few). Returns the records of what changed.
func settleTaskIntent(reg *registry.Registry, in *Intent, tr intentTrigger, rec *logRecord, now time.Time) []*logRecord {
	var recs []*logRecord
	eventID := "state"
	if rec != nil {
		eventID = rec.ID
	}
	for hops := 0; hops < 10; hops++ {
		outcome, detail, retarget := tr.taskOutcome(reg, rec, now)
		if retarget != "" {
			old, oldTask := in.When, tr.Task
			tr.Task = retarget
			in.When = tr.String()
			recs = append(recs, intentRecord(in, "intent.rescheduled", "task "+oldTask+" replaced by "+retarget,
				map[string]any{"before": old}))
			rec = nil
			continue
		}
		if outcome != "" {
			recs = append(recs, fireIntent(in, outcome, eventID, detail, now))
		}
		break
	}
	return recs
}

// matchIntents fires the waiting intents rec is the event of. The caller
// holds the intent lock and has given rec its id; the event is written
// after this. It writes the intent files and returns their records, to be
// written once no journal lock is held.
func matchIntents(reg *registry.Registry, rec *logRecord) []*logRecord {
	var dirs []string
	isTask := strings.HasPrefix(rec.Type, "task.")
	if isTask {
		dirs = []string{intentDirName(rec.Project)}
	}
	now := taskNow().UTC()
	var out []*logRecord
	for _, in := range loadIntents(reg, dirs...) {
		if in.Status != intentWaiting {
			continue
		}
		tr, err := parseTrigger(in.When)
		if err != nil {
			continue
		}
		var recs []*logRecord
		if isTask {
			if !tr.taskBased() || tr.Project != rec.Project || tr.Task != rec.Task {
				continue
			}
			recs = settleTaskIntent(reg, in, tr, rec, now)
		} else if outcome, detail := tr.matchEvent(rec); outcome != "" {
			recs = []*logRecord{fireIntent(in, outcome, rec.ID, detail, now)}
		}
		if len(recs) == 0 {
			continue
		}
		if err := saveIntent(reg, in, now); err != nil {
			fmt.Fprintf(os.Stderr, "warning: intent %s was not fired: %v\n", in.ID, err)
			continue
		}
		for _, r := range recs {
			r.Actor = rec.Actor // the change is the event's
		}
		out = append(out, recs...)
	}
	return out
}

// lookbackEvent looks in every journal (not the turns) for the event of an
// event trigger that already happened: the earliest one by its time
// (eventTime), whatever journal it is in, but a merge before a close (a
// closed request may be reopened and merged; a merge is final). deploy:
// has no lookback: a promise waits for the next deploy. The caller holds
// the intent lock, so no matching event can be written in between.
func lookbackEvent(reg *registry.Registry, tr intentTrigger) (rec *logRecord, outcome, detail string, err error) {
	if tr.Ref == "" || tr.Kind == "deploy" {
		return nil, "", "", nil
	}
	root := getLogRoot(reg)
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") || e.Name() == logTurnDir {
			continue
		}
		for _, file := range journalFiles(filepath.Join(root, e.Name())) {
			recs, _, readErr := readJournalFile(file)
			if readErr != nil {
				return nil, "", "", readErr
			}
			for _, r := range recs {
				o, d := tr.matchEvent(r)
				if o == "" {
					continue
				}
				if rec == nil || lookbackBefore(r, rec) {
					rec, outcome, detail = r, o, d
				}
			}
		}
	}
	return rec, outcome, detail, nil
}

// logRecordData is a record's data as a map (nil when it has none).
func logRecordData(rec *logRecord) map[string]any {
	var data map[string]any
	if len(rec.Data) > 0 {
		json.Unmarshal(rec.Data, &data) //nolint:errcheck
	}
	return data
}

// lookbackBefore: does event a decide the lookback before event b?
func lookbackBefore(a, b *logRecord) bool {
	if (a.Type == "mr.merged") != (b.Type == "mr.merged") {
		return a.Type == "mr.merged"
	}
	ta, tb := eventTime(a), eventTime(b)
	if !ta.Equal(tb) {
		return ta.Before(tb)
	}
	return logIDTime(a.ID) < logIDTime(b.ID)
}

// eventTime is when an event happened: its data.at (the time the reporter
// read from the forge, the job, ...) when it is one, else the record's time.
func eventTime(rec *logRecord) time.Time {
	if at, ok := logRecordData(rec)["at"].(string); ok {
		if t, err := time.Parse(time.RFC3339, at); err == nil {
			return t
		}
	}
	t, _ := time.Parse(time.RFC3339, rec.T)
	return t
}
