package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"sort"

	"agmd/pkg/registry"
)

// The order of the goals. Orders are 1, 2, 3 ... from the first goal down to
// the last one somebody placed; goals below that have none (see goalSet.sort).

// place puts goal at where ("up", "down", "first", "last", or "before" and
// "after" with other), renumbers in memory and returns the goals whose order
// changed, goal first. Goals without an order get one only as far down as the
// move needs it. Done goals nobody placed, and features that cannot be a file
// name, stay out of it.
func (s *goalSet) place(goal *Goal, where string, other *Goal) ([]*Goal, error) {
	for _, g := range []*Goal{goal, other} {
		if g == nil {
			continue
		}
		if g.isMisc() {
			return nil, newTaskError("invalid_input", "goal '%s' is always last: it has no place in the order", g.Name)
		}
		if err := validateGoalName(g.Name); err != nil {
			return nil, err
		}
	}
	if goal == other {
		return nil, newTaskError("invalid_input", "goal '%s' cannot be moved %s itself", goal.Name, where)
	}
	s.sort()
	var seq []*Goal
	for _, g := range s.goals {
		placed := g.Order != nil || !g.done() || g == goal || g == other
		if placed && !g.isMisc() && validateGoalName(g.Name) == nil {
			seq = append(seq, g)
		}
	}
	at := slices.Index(seq, goal)
	rest := slices.Delete(slices.Clone(seq), at, at+1)
	target := at
	switch where {
	case "first":
		target = 0
	case "last":
		target = len(rest)
	case "before":
		target = slices.Index(rest, other)
	case "after":
		target = slices.Index(rest, other) + 1
	case "up":
		for i := at - 1; i >= 0; i-- {
			if !rest[i].done() {
				target = i
				break
			}
		}
	case "down":
		for i := at; i < len(rest); i++ {
			if !rest[i].done() {
				target = i + 1
				break
			}
		}
	}
	seq = slices.Insert(rest, target, goal)
	last := target
	for i, g := range seq {
		if g.Order != nil {
			last = max(last, i)
		}
	}
	changed := []*Goal{}
	for i, g := range seq[:last+1] {
		if g.Order != nil && *g.Order == i+1 {
			continue
		}
		n := i + 1
		g.Order = &n
		if g == goal {
			changed = append([]*Goal{g}, changed...)
		} else {
			changed = append(changed, g)
		}
	}
	s.sort()
	return changed, nil
}

// saveGoals writes the changed goals and one journal record for goal, the one
// the command was about. A write that fails part way is recorded too. The
// caller must hold the project lock.
func saveGoals(reg *registry.Registry, set *goalSet, goal *Goal, changed []*Goal, typ string, before map[string]any) error {
	actor := logActor("")
	var data map[string]any
	if len(changed) > 1 {
		order := []string{}
		for _, g := range set.goals {
			if g.Order != nil {
				order = append(order, g.Name)
			}
		}
		data = map[string]any{"goals": order}
	}
	for i, g := range changed {
		if err := saveGoal(reg, set.project, g); err != nil {
			if i > 0 {
				logGoalChange(reg, set.project, typ, goal, before, actor, "failed part way: "+err.Error(), data)
			}
			return fmt.Errorf("failed to save goal '%s': %w", g.Name, err)
		}
	}
	if len(changed) > 0 {
		logGoalChange(reg, set.project, typ, goal, before, actor, "", data)
	}
	return nil
}

func writeGoalRecord(reg *registry.Registry, rec *logRecord, data map[string]any) {
	if raw, err := json.Marshal(data); err == nil {
		rec.Data = raw
	}
	if _, _, err := writeLogRecord(reg, rec); err != nil {
		fmt.Fprintf(os.Stderr, "warning: the change is done, but the journal was not written: %v\n", err)
	}
}

// sortTasksInGoal: open before completed, then the order field (unset last),
// then priority and status as in `task list`.
func sortTasksInGoal(tasks []*Task, taskMap map[string]*Task) []*Task {
	sorted := sortTasksByPriorityAndStatus(tasks, taskMap)
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if doneA, doneB := a.Status == "completed", b.Status == "completed"; doneA != doneB {
			return doneB
		}
		if a.Order == nil || b.Order == nil {
			return a.Order != nil && b.Order == nil
		}
		return *a.Order < *b.Order
	})
	return sorted
}
