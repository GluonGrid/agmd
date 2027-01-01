package cmd

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"

	"agmd/pkg/registry"
)

// Every agmd command that changes a task writes one task.* record per
// changed task, with the changed fields before and after, while it still
// holds the project lock:
//
//	change := beginTaskChange(reg, project, task, actor)  // before the change
//	... change and save the task ...
//	change.commit("task.status", task, "", nil)          // task nil: deleted
//
// A failed journal write does not undo the change: it is reported on stderr.

// Actors of agmd's own records when $AGMD_ACTOR does not name one.
const (
	actorCLI   = "cli"
	actorApp   = "app"
	actorCheck = "check"
)

// logActor is who caused a change: $AGMD_ACTOR, else who the command was
// given (an --author or --workflow-id), else "cli".
func logActor(given string) string {
	if env := strings.TrimSpace(os.Getenv("AGMD_ACTOR")); env != "" {
		return env
	}
	if given = strings.TrimSpace(given); given != "" {
		return given
	}
	return actorCLI
}

type taskChange struct {
	reg     *registry.Registry
	project string
	name    string
	actor   string
	before  map[string]any // nil: the task did not exist
}

// beginTaskChange snapshots a task before it changes. task nil: about to be
// created (name given in name).
func beginTaskChange(reg *registry.Registry, project string, task *Task, actor string) *taskChange {
	c := &taskChange{reg: reg, project: project, actor: actor}
	if task != nil {
		c.name = task.Name
		c.before = taskSnapshot(reg, project, task)
	}
	return c
}

// beginTaskChanges snapshots several tasks (a command that changes more than
// one), keyed by task name.
func beginTaskChanges(reg *registry.Registry, project string, tasks []*Task, actor string) map[string]*taskChange {
	out := make(map[string]*taskChange, len(tasks))
	for _, t := range tasks {
		out[t.Name] = beginTaskChange(reg, project, t, actor)
	}
	return out
}

// commit writes the record of the change, if anything changed or data says
// what happened (a comment). task is the task after the change, nil when it
// was deleted.
func (c *taskChange) commit(typ string, task *Task, why string, data map[string]any) {
	var after map[string]any
	if task != nil {
		c.name = task.Name
		after = taskSnapshot(c.reg, c.project, task)
	}
	before, afterChanged := diffTaskSnapshots(c.before, after)
	if len(before) == 0 && len(afterChanged) == 0 && len(data) == 0 {
		return
	}
	rec := &logRecord{
		Type:    typ,
		Project: c.project,
		Task:    c.name,
		Actor:   c.actor,
		Before:  before,
		After:   afterChanged,
		Why:     why,
	}
	if len(data) > 0 {
		raw, err := json.Marshal(data)
		if err == nil {
			rec.Data = raw
		}
	}
	if _, _, err := writeLogRecord(c.reg, rec); err != nil {
		fmt.Fprintf(os.Stderr, "warning: the change is done, but the journal was not written: %v\n", err)
	}
}

// commitOnDisk records what a change that failed part way left behind: the
// task as its file is now (deleted when the file is gone), with the error
// as why. Nothing changed: no record. The caller still holds the lock.
func (c *taskChange) commitOnDisk(typ, path string, failure error) {
	task, err := loadTask(path)
	if err != nil {
		if !os.IsNotExist(err) {
			return // unreadable: what changed cannot be told
		}
		task = nil
	}
	c.commit(typ, task, "failed part way: "+failure.Error(), nil)
}

// isNotFound: a coded not_found error (the thing was already gone).
func isNotFound(err error) bool {
	coded, ok := err.(codedError)
	return ok && coded.ErrorCode() == "not_found"
}

// taskSnapshot is what the journal compares: the task's fields and its
// claim. The body is kept as a short hash; timestamps follow from the record.
func taskSnapshot(reg *registry.Registry, project string, task *Task) map[string]any {
	taskType := task.Type
	if taskType == "" {
		taskType = "task"
	}
	content := ""
	if task.Content != "" {
		sum := sha256.Sum256([]byte(task.Content))
		content = "sha256:" + hex.EncodeToString(sum[:4])
	}
	run := map[string]string{}
	for k, v := range task.Run {
		run[k] = v
	}
	s := map[string]any{
		"subject":              task.Subject,
		"status":               task.Status,
		"priority":             task.Priority,
		"type":                 taskType,
		"feature":              task.Feature,
		"depends_on":           append([]string{}, task.DependsOn...),
		"human":                task.Human,
		"check":                task.Check,
		"run":                  run,
		"card":                 task.Card,
		"parent":               task.Parent,
		"due":                  task.Due,
		"day":                  task.Day,
		"labels":               append([]string{}, task.Labels...),
		"order":                task.Order,
		"day_order":            task.DayOrder,
		"replaced_by":          task.ReplacedBy,
		"replaces":             append([]string{}, task.Replaces...),
		"completion_counts_at": task.CompletionCountsAt,
		"content":              content,
		"workflow_id":          "",
		"worktree_path":        "",
	}
	if assignments, err := loadTaskAssignments(reg, project); err == nil {
		if a, ok := assignments[task.ID]; ok {
			s["workflow_id"] = a.WorkflowID
			s["worktree_path"] = a.WorktreePath
		}
	}
	return s
}

// diffTaskSnapshots returns the changed fields on each side. Created or
// deleted (one side nil): the other side's set fields; priority always.
func diffTaskSnapshots(before, after map[string]any) (map[string]any, map[string]any) {
	switch {
	case before == nil && after == nil:
		return nil, nil
	case before == nil:
		return nil, setFields(after)
	case after == nil:
		return setFields(before), nil
	}
	b, a := map[string]any{}, map[string]any{}
	for k, av := range after {
		if bv := before[k]; !reflect.DeepEqual(bv, av) {
			b[k], a[k] = bv, av
		}
	}
	return b, a
}

func setFields(s map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range s {
		rv := reflect.ValueOf(v)
		empty := rv.IsZero()
		if rv.Kind() == reflect.Slice || rv.Kind() == reflect.Map {
			empty = rv.Len() == 0
		}
		if k == "priority" || !empty {
			out[k] = v
		}
	}
	return out
}

// statusOrUpdate names the record of an edit that may only have changed
// the status (the web board's patch).
func statusOrUpdate(c *taskChange, task *Task) string {
	_, after := diffTaskSnapshots(c.before, taskSnapshot(c.reg, c.project, task))
	for k := range after {
		if k != "status" && k != "completion_counts_at" && k != "workflow_id" && k != "worktree_path" {
			return "task.updated"
		}
	}
	return "task.status"
}

// logTaskComment writes task.commented for a comment just added: its
// number and author, not its text (that stays in the task's comments).
func logTaskComment(reg *registry.Registry, project string, task *Task, actor string, comment taskComment) {
	data := map[string]any{"author": comment.Author}
	if task.Status == "completed" {
		data["task_completed"] = true // counted before the guard becomes the default
	}
	if comments, err := loadTaskComments(reg, project, task.ID); err == nil {
		data["n"] = len(comments)
	}
	change := &taskChange{reg: reg, project: project, name: task.Name, actor: actor}
	change.commit("task.commented", nil, "", data)
}

// logTaskMove writes task.moved to the journals of both projects; the
// caller holds both project locks.
func logTaskMove(reg *registry.Registry, fromProject, toProject, name, actor string) {
	for _, project := range []string{fromProject, toProject} {
		rec := &logRecord{
			Type:    "task.moved",
			Project: project,
			Task:    name,
			Actor:   actor,
			Before:  map[string]any{"project": fromProject},
			After:   map[string]any{"project": toProject},
		}
		if _, _, err := writeLogRecord(reg, rec); err != nil {
			fmt.Fprintf(os.Stderr, "warning: the change is done, but the journal was not written: %v\n", err)
		}
	}
}
