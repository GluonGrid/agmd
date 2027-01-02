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

// The rules: what an outside event reported with `log add` does to the task
// it names (design, agents docs/designs/tracking-intents-memory.md, 2.3).
// They run in `log add`, under the project lock, after the key check: a
// repeated key never reaches a rule.
//
// Every rule is written on the state of the task, not on what came before,
// so events may arrive in any order and twice. Two guards hold for all:
//   - a completed task gets no comment and no change: a rule that would
//     change or comment one writes rule.refused instead (exit 5). One
//     exception: mr.opened takes back a task the request's own job
//     completed (takeBackBlocker). A rule that
//     has nothing to do on a completed task (job.ended, mr.closed: it holds
//     no claim) and the deploy rules leave it alone: the event is in the
//     journal only;
//   - task.*, rule.* and intent.* records trigger no rule (ruleFor).
//
// A rule's change is written as one task.* record of the task with
// data.event = the event's id, the way every agmd change is written; the
// event itself is written as reported. With --shadow nothing changes: a
// rule.would record says what the rule would have done.

// ruleFunc decides what an event does to a task. It reads, never writes.
type ruleFunc func(ev *ruleEvent, st ruleState) ruleOutcome

// ruleEvent is a reported event with what the rules read from it.
type ruleEvent struct {
	rec    *logRecord
	data   map[string]any
	job    string    // job.*: the jid of --ref job:<jid>
	repo   string    // mr.*: --ref mr:<repo>!<n>
	mr     string    // the number
	url    string    // mr.*: data.url, else the ref
	status string    // job.ended: data.status, else the key's last part
	at     time.Time // when it happened: data.at, else when it was reported
}

// ruleState is the task as the rules see it.
type ruleState struct {
	task     *Task
	holder   string // workflow holding the claim of an open task; "" free
	stale    bool   // the claim has had no sign of life for the claim TTL
	comments []string
	// ended: the job or merge request of the event already ended ("already
	// merged", ...), read from the journal for job.queued, mr.opened and
	// mr.reviewed. A terminal event wins over a later non-terminal one.
	ended string
	// Of a completed task: the claim it kept when it was completed (the
	// job that completed it) and why it may not be reopened (a dependent
	// built on it), for mr.opened's take-back.
	doneBy      string
	reopenBlock string
}

// ruleOutcome is what a rule does. The zero value does nothing.
type ruleOutcome struct {
	record  string  // the task.* record of the change
	status  string  // new status; "" keeps it
	holder  *string // new claim; nil keeps it, "" drops it
	beat    string  // refresh every claim of this workflow
	comment string
	refused string // the rule refuses: why
	skipped string // the job or request already ended: why (rule.skipped, exit 0)
	nothing string // why the rule does nothing (for output and rule.would)
	reopen  bool   // leaves completed (mr.opened's take-back only)
}

func (o ruleOutcome) changes() bool {
	return o.status != "" || o.holder != nil || o.comment != ""
}

var logRules = map[string]ruleFunc{
	"job.queued":         ruleJobQueued,
	"job.beat":           ruleJobBeat,
	"job.ended":          ruleJobEnded,
	"mr.opened":          ruleMROpened,
	"mr.reviewed":        ruleMRReviewed,
	"mr.merged":          ruleMRMerged,
	"mr.closed":          ruleMRClosed,
	"decision.answered":  ruleDecisionAnswered,
	"deploy.ok":          ruleDeploy,
	"deploy.rolled_back": ruleDeploy,
}

// ruleFor is the rule of an event type; nil for agmd's own records, so a
// record a rule writes can never trigger a rule.
func ruleFor(typ string) ruleFunc {
	for _, own := range []string{"task.", "goal.", "rule.", "intent."} {
		if strings.HasPrefix(typ, own) {
			return nil
		}
	}
	return logRules[typ]
}

var (
	jobRefRE = regexp.MustCompile(`^job:([A-Za-z0-9][A-Za-z0-9._-]*)$`)
	mrRefRE  = regexp.MustCompile(`^mr:([^!\s]+)!([0-9]+)$`)
)

// parseRuleEvent reads what the rule of rec needs, refusing (exit 2) an
// event its rule cannot act on. Called before anything is written.
func parseRuleEvent(rec *logRecord, data map[string]any) (*ruleEvent, error) {
	ev := &ruleEvent{rec: rec, data: data}
	switch {
	case strings.HasPrefix(rec.Type, "job."):
		m := jobRefRE.FindStringSubmatch(rec.Ref)
		if m == nil {
			return nil, newTaskError("invalid_input", "%s on a task needs --ref job:<jid>", rec.Type)
		}
		ev.job = m[1]
		ev.status = dataString(data, "status")
		if ev.status == "" && rec.Type == "job.ended" {
			if parts := strings.Split(rec.Key, ":"); len(parts) >= 3 && parts[0] == "job.ended" {
				ev.status = parts[len(parts)-1]
			}
		}
	case strings.HasPrefix(rec.Type, "mr."):
		m := mrRefRE.FindStringSubmatch(rec.Ref)
		if m == nil {
			return nil, newTaskError("invalid_input", "%s on a task needs --ref 'mr:<repo>!<n>'", rec.Type)
		}
		ev.repo, ev.mr = m[1], m[2]
		ev.url = dataString(data, "url")
		if ev.url == "" {
			ev.url = rec.Ref
		}
	}
	return ev, nil
}

func dataString(data map[string]any, key string) string {
	if s, ok := data[key].(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

// dataBool reads a JSON boolean; def when absent or not a boolean.
func dataBool(data map[string]any, key string, def bool) bool {
	if b, ok := data[key].(bool); ok {
		return b
	}
	return def
}

func jobWorkflow(jid string) string { return "job-" + jid }

// mrHold is the workflow of a merge request's hold, as agent-run names it:
// in-review-<repo>-mr<n> or merge-wait-<repo>-mr<n>.
func mrHold(state, repo, n string) string {
	return state + "-" + holdSlug(repo) + "-mr" + n
}

var nonSlugRE = regexp.MustCompile(`[^a-z0-9]+`)

// holdSlug is agent-run's slug(repo, 30): lower case, runs of other
// characters to one '-', at most 30 characters, "repo" when empty.
func holdSlug(s string) string {
	s = strings.Trim(nonSlugRE.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(s) > 30 {
		s = strings.Trim(s[:30], "-")
	}
	if s == "" {
		return "repo"
	}
	return s
}

func (ev *ruleEvent) isHoldOfThisMR(workflow string) bool {
	return workflow != "" && (workflow == mrHold("in-review", ev.repo, ev.mr) || workflow == mrHold("merge-wait", ev.repo, ev.mr))
}

func ptr(s string) *string { return &s }

const refusedCompleted = "task is completed"

func refusedHuman(t *Task) string {
	return fmt.Sprintf("task '%s' is for the human: agents can't be assigned to it", t.Name)
}

// skippedEnded: the event came after the end of its job or request.
func skippedEnded(ev *ruleEvent, st ruleState) (ruleOutcome, bool) {
	if st.ended == "" {
		return ruleOutcome{}, false
	}
	return ruleOutcome{skipped: ev.rec.Ref + " " + st.ended}, true
}

func hasCommentText(st ruleState, body string) bool {
	for _, c := range st.comments {
		if c == body {
			return true
		}
	}
	return false
}

func ruleJobQueued(ev *ruleEvent, st ruleState) ruleOutcome {
	wf := jobWorkflow(ev.job)
	if out, ok := skippedEnded(ev, st); ok {
		return out
	}
	switch {
	case st.task.Status == "completed":
		return ruleOutcome{refused: refusedCompleted}
	case st.task.Human:
		return ruleOutcome{refused: refusedHuman(st.task)}
	case st.holder == wf && st.task.Status == "in_progress":
		return ruleOutcome{nothing: "already claimed by " + wf}
	case st.holder != "" && st.holder != wf && !st.stale && !dataBool(ev.data, "force", false):
		return ruleOutcome{refused: fmt.Sprintf("task is held by %s (data.force takes it over)", st.holder)}
	}
	return ruleOutcome{record: "task.claimed", status: "in_progress", holder: ptr(wf)}
}

func ruleJobBeat(ev *ruleEvent, st ruleState) ruleOutcome {
	return ruleOutcome{beat: jobWorkflow(ev.job)}
}

func ruleJobEnded(ev *ruleEvent, st ruleState) ruleOutcome {
	wf := jobWorkflow(ev.job)
	if st.holder != wf {
		return ruleOutcome{nothing: "not held by " + wf}
	}
	out := ruleOutcome{record: "task.released", holder: ptr("")}
	if st.task.Status == "in_progress" {
		out.status = "pending"
	}
	out.comment = "Released: job " + ev.job + " ended"
	if ev.status != "" {
		out.comment += " " + ev.status
	}
	return out
}

func ruleMROpened(ev *ruleEvent, st ruleState) ruleOutcome {
	if out, ok := skippedEnded(ev, st); ok {
		return out
	}
	reopen := false
	switch {
	case st.task.Status == "completed":
		if why := takeBackBlocker(ev, st); why != "" {
			return ruleOutcome{refused: refusedCompleted + ": " + why}
		}
		reopen = true
	case st.task.Human:
		return ruleOutcome{refused: refusedHuman(st.task)}
	case ev.isHoldOfThisMR(st.holder):
		return alreadyHeld(st)
	}
	state, words := "in-review", "In review"
	if !dataBool(ev.data, "review", true) {
		state, words = "merge-wait", "Waits for the merge"
	}
	out := ruleOutcome{record: "task.claimed", status: "in_progress", holder: ptr(mrHold(state, ev.repo, ev.mr)),
		comment: words + ": " + ev.url}
	if reopen {
		// The usual flow: the worker completes its task, then opens the
		// request; the change is live only after the merge.
		out.record, out.reopen = "task.reopened", true
		out.comment += " (taken back from completed: job " + dataString(ev.data, "job") + " completed it before its request)"
	}
	return out
}

// takeBackWindow: how long after its completion a task can still be taken
// back by the request of the job that completed it.
const takeBackWindow = 24 * time.Hour

// takeBackBlocker says why mr.opened may not take back the completed task
// ("" = it may): only a task completed by the request's own job (data.job,
// whose claim the completion kept), at most takeBackWindow before the
// event, not for the human, and with no dependent built on it. A claim of
// this request is a take-back that failed after the claim was saved: its
// retry goes on.
func takeBackBlocker(ev *ruleEvent, st ruleState) string {
	jid := dataString(ev.data, "job")
	switch {
	case jid == "":
		return "the event names no job (data.job)"
	case st.task.Human:
		return refusedHuman(st.task)
	case st.doneBy != jobWorkflow(jid) && !ev.isHoldOfThisMR(st.doneBy):
		by := st.doneBy
		if by == "" {
			by = "no claim"
		}
		return "not completed by job " + jid + " (" + by + ")"
	case st.reopenBlock != "":
		return st.reopenBlock
	}
	done, err := time.Parse(time.RFC3339, st.task.CompletedAt)
	if err != nil {
		return "no completion time"
	}
	if ev.at.Sub(done) > takeBackWindow {
		return "completed more than " + takeBackWindow.String() + " before the request"
	}
	return ""
}

// alreadyHeld: the hold is in place; a hold whose status was not saved (a
// failure between the two writes) gets in_progress.
func alreadyHeld(st ruleState) ruleOutcome {
	if st.task.Status != "in_progress" {
		return ruleOutcome{record: "task.claimed", status: "in_progress"}
	}
	return ruleOutcome{nothing: "already held by " + st.holder}
}

func ruleMRReviewed(ev *ruleEvent, st ruleState) ruleOutcome {
	wait := mrHold("merge-wait", ev.repo, ev.mr)
	if out, ok := skippedEnded(ev, st); ok {
		return out
	}
	switch {
	case st.task.Status == "completed":
		return ruleOutcome{refused: refusedCompleted}
	case st.task.Human:
		return ruleOutcome{refused: refusedHuman(st.task)}
	case st.holder == wait:
		return alreadyHeld(st)
	case st.holder != "" && !ev.isHoldOfThisMR(st.holder) && !st.stale:
		// A job (or another request) works on it: it gives it back when it ends.
		return ruleOutcome{nothing: "held by " + st.holder + ": left alone"}
	}
	comment := "Waits for the merge: " + ev.url
	if verdict := dataString(ev.data, "verdict"); verdict != "" {
		comment += " (review: " + verdict + ")"
	} else if ev.rec.Why != "" {
		comment += " (" + ev.rec.Why + ")"
	}
	return ruleOutcome{record: "task.claimed", status: "in_progress", holder: ptr(wait), comment: comment}
}

func ruleMRMerged(ev *ruleEvent, st ruleState) ruleOutcome {
	comment := "Merged: " + ev.url
	if st.task.Status == "completed" {
		return repeatOnCompleted(st, comment)
	}
	return completeOutcome(st, comment)
}

// repeatOnCompleted: a terminal event again (another key, a retry) on a task
// it already completed, told by its comment, is journal-only; anything
// else on a completed task is refused.
func repeatOnCompleted(st ruleState, comment string) ruleOutcome {
	if hasCommentText(st, comment) {
		return ruleOutcome{nothing: "already applied: in the journal only"}
	}
	return ruleOutcome{refused: refusedCompleted}
}

func ruleMRClosed(ev *ruleEvent, st ruleState) ruleOutcome {
	if !ev.isHoldOfThisMR(st.holder) {
		return ruleOutcome{nothing: "not held by this merge request"}
	}
	out := ruleOutcome{record: "task.released", holder: ptr(""), comment: "Closed, not merged: " + ev.url}
	if st.task.Status == "in_progress" {
		out.status = "pending"
	}
	return out
}

func ruleDecisionAnswered(ev *ruleEvent, st ruleState) ruleOutcome {
	if !dataBool(ev.data, "settles", false) {
		return ruleOutcome{nothing: "the decision does not settle the task (data.settles)"}
	}
	answer := dataString(ev.data, "answer")
	if answer == "" {
		answer = ev.rec.Why
	}
	comment := "Decision answered"
	if answer != "" {
		comment += ": " + answer
	}
	if st.task.Status == "completed" {
		return repeatOnCompleted(st, comment)
	}
	return completeOutcome(st, comment)
}

func completeOutcome(st ruleState, comment string) ruleOutcome {
	out := ruleOutcome{record: "task.status", status: "completed", comment: comment}
	if st.holder != "" {
		out.holder = ptr("")
	}
	return out
}

// ruleDeploy comments on an open task. A completed task (the usual case:
// its merge completed it) is left alone, the deploy is in the journal only;
// whether a rollback should reopen it is not decided yet.
func ruleDeploy(ev *ruleEvent, st ruleState) ruleOutcome {
	if st.task.Status == "completed" {
		return ruleOutcome{nothing: "task is completed: in the journal only"}
	}
	words := "Deployed"
	if ev.rec.Type == "deploy.rolled_back" {
		words = "Rolled back"
	}
	comment := words
	if ev.rec.Ref != "" {
		comment += ": " + ev.rec.Ref
	}
	if ev.rec.Why != "" {
		comment += " - " + ev.rec.Why
	}
	return ruleOutcome{record: "task.commented", comment: comment}
}

// ruleResult is what `log add` reports of a rule.
type ruleResult struct {
	Rule    string         `json:"rule"`
	Task    string         `json:"task"`
	Shadow  bool           `json:"shadow,omitempty"`
	Refused string         `json:"refused,omitempty"`
	Skipped string         `json:"skipped,omitempty"`
	Nothing string         `json:"nothing,omitempty"`
	Before  map[string]any `json:"before,omitempty"`
	After   map[string]any `json:"after,omitempty"`
	Comment string         `json:"comment,omitempty"`
	Beat    string         `json:"beat,omitempty"`
	Changed bool           `json:"changed"`
}

// loadRuleState reads the task's claim. The caller holds the project lock.
func loadRuleState(reg *registry.Registry, project string, task *Task, now time.Time) (ruleState, map[string]taskAssignment, error) {
	st := ruleState{task: task}
	assignments, err := loadTaskAssignments(reg, project)
	if err != nil {
		return st, nil, fmt.Errorf("failed to load assignments: %w", err)
	}
	if a, ok := assignments[task.ID]; ok && task.Status == "completed" {
		st.doneBy = a.WorkflowID
	} else if ok {
		st.holder = a.WorkflowID
		ttl, err := envClaimTTL()
		if err != nil {
			return st, nil, err
		}
		st.stale = claimIsStale(a, ttl, now)
	}
	comments, err := loadTaskComments(reg, project, task.ID)
	if err != nil {
		return st, nil, err
	}
	for _, c := range comments {
		st.comments = append(st.comments, c.Body)
	}
	if task.Status == "completed" {
		tasks, err := loadProjectTasks(reg, project)
		if err != nil {
			return st, nil, fmt.Errorf("failed to load tasks: %w", err)
		}
		st.reopenBlock = reopenBlocker(task, tasks, assignments)
	}
	return st, assignments, nil
}

// endsChecked: the events whose job or request may already have ended.
var endsChecked = map[string]bool{"job.queued": true, "mr.opened": true, "mr.reviewed": true}

// planRule runs the rule on the task as it is and says what it would do,
// with the fields it would change before and after.
func planRule(ev *ruleEvent, st ruleState, rule ruleFunc) (ruleOutcome, *ruleResult) {
	out := rule(ev, st)
	res := &ruleResult{Rule: ev.rec.Type, Task: st.task.Name, Refused: out.refused, Skipped: out.skipped, Nothing: out.nothing, Beat: out.beat}
	if out.refused != "" || out.skipped != "" {
		return out, res
	}
	res.Comment = out.comment
	before, after := map[string]any{}, map[string]any{}
	if out.status != "" && out.status != st.task.Status {
		before["status"], after["status"] = st.task.Status, out.status
	}
	if out.holder != nil && *out.holder != st.holder {
		before["workflow_id"], after["workflow_id"] = st.holder, *out.holder
	}
	if len(before) > 0 {
		res.Before, res.After = before, after
	}
	return out, res
}

// applyRule makes the change of a planned rule and writes its task.*
// record (data.event = eventID). The caller holds the project lock.
func applyRule(reg *registry.Registry, project, evType string, st ruleState, assignments map[string]taskAssignment, out ruleOutcome, eventID, actor string) (changed bool, err error) {
	task := st.task
	now := time.Now()
	if out.beat != "" {
		beat := false
		for id, a := range assignments {
			if a.WorkflowID == out.beat {
				refreshClaim(assignments, id, now)
				beat = true
			}
		}
		if beat {
			if err := saveTaskAssignments(reg, project, assignments); err != nil {
				return false, fmt.Errorf("failed to save assignments: %w", err)
			}
		}
	}
	if !out.changes() {
		return false, nil
	}
	change := beginTaskChange(reg, project, task, actor)
	partial := func(err error) (bool, error) {
		change.commitOnDisk(out.record, task.FilePath, err)
		return true, err
	}
	// The comment first: a failure after it leaves the event unwritten, and
	// the retry, which finds the comment as the last one, adds the rest
	// without a second comment.
	data := map[string]any{"event": eventID}
	commented := false
	if out.comment != "" {
		comments, err := loadTaskComments(reg, project, task.ID)
		if err != nil {
			return false, err
		}
		if n := len(comments); n == 0 || comments[n-1].Body != strings.TrimSpace(out.comment) {
			c, err := addTaskComment(reg, project, task.ID, actor, out.comment)
			if err != nil {
				return false, err
			}
			commented = true
			data["author"], data["n"] = c.Author, len(comments)+1
		}
	}
	if out.holder != nil {
		current, held := assignments[task.ID]
		modified := false
		switch {
		case *out.holder == "" && held:
			delete(assignments, task.ID)
			modified = true
		case *out.holder != "" && (!held || current.WorkflowID != *out.holder):
			assignments[task.ID] = taskAssignment{
				TaskID:     task.ID,
				TaskName:   task.Name,
				WorkflowID: *out.holder,
				UpdatedAt:  now.UTC().Format(time.RFC3339),
			}
			modified = true
		}
		if modified {
			if err := saveTaskAssignments(reg, project, assignments); err != nil {
				return partial(fmt.Errorf("failed to save assignments: %w", err))
			}
		}
	}
	if out.reopen && task.Status == "completed" {
		// reopenTask's change without its comment: the rule's says why.
		task.Status, task.CompletedAt, task.CompletionCountsAt = out.status, "", ""
		if err := saveTask(task); err != nil {
			return partial(fmt.Errorf("failed to save task: %w", err))
		}
	} else if out.status != "" && out.status != task.Status {
		if err := setTaskStatus(task, out.status); err != nil {
			return partial(err)
		}
		if err := saveTask(task); err != nil {
			return partial(fmt.Errorf("failed to save task: %w", err))
		}
	}
	if !commented {
		if _, after := diffTaskSnapshots(change.before, taskSnapshot(reg, project, task)); len(after) == 0 {
			return false, nil // only a comment that was there already
		}
	}
	change.commit(out.record, task, "rule of "+evType, data)
	return true, nil
}

// formatRuleResult is the text `log add` prints after the event id.
func formatRuleResult(res *ruleResult) string {
	prefix := res.Task + ": "
	if res.Shadow {
		prefix = "would: " + prefix
	}
	switch {
	case res.Refused != "":
		if res.Shadow {
			return prefix + "refuse (" + res.Refused + ")"
		}
		return "refused: " + res.Task + ": " + res.Refused
	case res.Skipped != "":
		if res.Shadow {
			return prefix + "skip (" + res.Skipped + ")"
		}
		return "skipped: " + res.Task + ": " + res.Skipped
	case res.Nothing != "":
		return prefix + "nothing to do (" + res.Nothing + ")"
	}
	var parts []string
	if v, ok := res.After["status"]; ok {
		parts = append(parts, fmt.Sprintf("%s -> %s", logValue(res.Before["status"]), logValue(v)))
	}
	if v, ok := res.After["workflow_id"]; ok {
		parts = append(parts, fmt.Sprintf("claim %s -> %s", logValue(res.Before["workflow_id"]), logValue(v)))
	}
	if res.Comment != "" {
		parts = append(parts, fmt.Sprintf("comment %q", res.Comment))
	}
	if res.Beat != "" {
		parts = append(parts, "heartbeat "+res.Beat)
	}
	if len(parts) == 0 {
		return prefix + "nothing to do"
	}
	return prefix + strings.Join(parts, "; ")
}

// addEventWithRule writes a new event (its key is not in the journal) and
// applies the rule of its type to task (nil: no task, no rule). The caller
// holds the project lock. A refusal is written as rule.refused and comes
// back as an error with exit 5; with shadow, rule.would is written and
// nothing changes.
//
// The change is made before the event is written: a crash in between
// leaves the key free, and the repeat finds the change already made (the
// rules are written on the task's state).
func addEventWithRule(reg *registry.Registry, rec *logRecord, task *Task, data map[string]any, shadow bool) (string, bool, *ruleResult, error) {
	rule := ruleFor(rec.Type)
	if rule == nil || task == nil {
		id, repeat, err := writeLogRecord(reg, rec)
		return id, repeat, nil, err
	}
	ev, err := parseRuleEvent(rec, data)
	if err != nil {
		return "", false, nil, err
	}
	now := taskNow().UTC()
	st, assignments, err := loadRuleState(reg, rec.Project, task, now)
	if err != nil {
		return "", false, nil, err
	}
	if endsChecked[rec.Type] {
		ends, err := findLogEnds(filepath.Join(getLogRoot(reg), logDirName(rec)), rec.Ref, shadow)
		if err != nil {
			return "", false, nil, err
		}
		st.ended = endedBefore(ends, dataString(data, "at"))
	}
	ev.at = now
	if at, err := time.Parse(time.RFC3339, dataString(data, "at")); err == nil {
		ev.at = at
	}
	out, res := planRule(ev, st, rule)
	rec.ID = newLogID(now)

	if shadow || out.refused != "" || out.skipped != "" {
		id, repeat, err := writeLogRecord(reg, rec)
		if err != nil || repeat {
			return id, repeat, nil, err
		}
		typ := "rule.refused"
		switch {
		case shadow:
			typ, res.Shadow = "rule.would", true
		case out.skipped != "":
			typ = "rule.skipped"
		}
		writeRuleRecord(reg, typ, rec, res)
		if !shadow && out.refused != "" {
			return id, false, res, newTaskError("rule_refused", "rule refused: %s on %s: %s", rec.Type, task.Name, out.refused)
		}
		return id, false, res, nil
	}

	changed, err := applyRule(reg, rec.Project, rec.Type, st, assignments, out, rec.ID, rec.Actor)
	if err != nil {
		return "", false, res, err
	}
	res.Changed = changed
	id, repeat, err := writeLogRecord(reg, rec)
	return id, repeat, res, err
}

// writeRuleRecord writes rule.refused, rule.skipped or rule.would for the
// event rec.
// rule.* records trigger no rule.
func writeRuleRecord(reg *registry.Registry, typ string, rec *logRecord, res *ruleResult) {
	data := map[string]any{"event": rec.ID, "rule": rec.Type}
	why := ""
	switch {
	case res.Refused != "":
		data["refused"] = res.Refused
		why = res.Refused
	case res.Skipped != "":
		data["skipped"] = res.Skipped
		why = res.Skipped
	case res.Nothing != "":
		data["nothing"] = res.Nothing
	}
	if res.Before != nil {
		data["before"], data["after"] = res.Before, res.After
	}
	if res.Comment != "" {
		data["comment"] = res.Comment
	}
	if res.Beat != "" {
		data["beat"] = res.Beat
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return
	}
	out := &logRecord{Type: typ, Project: rec.Project, Task: rec.Task, Actor: rec.Actor, Ref: rec.Ref, Why: why, Data: raw}
	if _, _, err := writeLogRecord(reg, out); err != nil {
		fmt.Fprintf(os.Stderr, "warning: the %s record was not written: %v\n", typ, err)
	}
}
