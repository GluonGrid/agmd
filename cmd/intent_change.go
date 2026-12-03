package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"agmd/pkg/registry"

	"github.com/spf13/cobra"
)

// The changes of one intent after it was filed: done, cancel, dismiss,
// reschedule, confirm, and agent-run's checked, run and delivered. Each
// runs under the intent lock and writes one intent.* record per change.

// changeIntent runs one change of an intent under the intent lock. change
// returns the record of the change; nil and a note: nothing to do (exit 0).
func changeIntent(id string, change func(reg *registry.Registry, in *Intent, now time.Time) ([]*logRecord, string, error)) error {
	reg, err := registry.New()
	if err != nil {
		return fmt.Errorf("failed to load registry: %w", err)
	}
	unlock, err := lockIntents(reg)
	if err != nil {
		return err
	}
	defer unlock()
	in, err := findIntent(reg, id)
	if err != nil {
		return err
	}
	now := taskNow().UTC()
	oldPath := intentPath(reg, in)
	recs, note, err := change(reg, in, now)
	if err != nil {
		return err
	}
	if len(recs) > 0 {
		// A new task: trigger takes the intent to its task's project: the
		// file moves first, so a crash leaves one file, not two.
		if newPath := intentPath(reg, in); newPath != oldPath {
			if err := os.MkdirAll(filepath.Dir(newPath), 0o755); err != nil {
				return err
			}
			if err := os.Rename(oldPath, newPath); err != nil {
				return err
			}
		}
		if err := saveIntent(reg, in, now); err != nil {
			return err
		}
		writeIntentRecords(reg, recs)
	}
	return printIntentResult(in, note)
}

func refuseStatus(in *Intent, what string) error {
	return newTaskError("invalid_transition", "intent %s is %s: %s", in.ID, in.Status, what)
}

func runIntentDone(cmd *cobra.Command, args []string) error {
	return changeIntent(args[0], func(reg *registry.Registry, in *Intent, now time.Time) ([]*logRecord, string, error) {
		switch in.Status {
		case intentDone:
			return nil, "already done", nil
		case intentCancelled:
			return nil, "", refuseStatus(in, "reschedule it first")
		case intentSuspected:
			return nil, "", refuseStatus(in, "confirm or dismiss it")
		}
		in.Note = oneLine(intentNote)
		return []*logRecord{setIntentStatus(in, intentDone, "intent.done", in.Note, nil)}, "", nil
	})
}

func runIntentCancel(cmd *cobra.Command, args []string) error {
	return changeIntent(args[0], func(reg *registry.Registry, in *Intent, now time.Time) ([]*logRecord, string, error) {
		switch in.Status {
		case intentCancelled:
			return nil, "already cancelled", nil
		case intentDone:
			return nil, "", refuseStatus(in, "it was kept")
		}
		in.Reason = oneLine(intentWhy)
		return []*logRecord{setIntentStatus(in, intentCancelled, "intent.cancelled", in.Reason, nil)}, "", nil
	})
}

func runIntentDismiss(cmd *cobra.Command, args []string) error {
	return changeIntent(args[0], func(reg *registry.Registry, in *Intent, now time.Time) ([]*logRecord, string, error) {
		if in.Status != intentSuspected {
			return nil, "", refuseStatus(in, "only a suspected intent is dismissed (cancel drops a real one)")
		}
		in.Reason = "dismissed: no promise"
		return []*logRecord{setIntentStatus(in, intentCancelled, "intent.dismissed", in.Reason, nil)}, "", nil
	})
}

func runIntentReschedule(cmd *cobra.Command, args []string) error {
	return changeIntent(args[0], func(reg *registry.Registry, in *Intent, now time.Time) ([]*logRecord, string, error) {
		switch in.Status {
		case intentSuspected:
			return nil, "", refuseStatus(in, "confirm gives it a trigger")
		case intentRunning:
			return nil, "", refuseStatus(in, "its command was started")
		case intentDone, intentCancelled:
			return nil, "", refuseStatus(in, "file a new intent")
		}
		return retrigger(reg, in, "intent.rescheduled", now)
	})
}

func runIntentConfirm(cmd *cobra.Command, args []string) error {
	return changeIntent(args[0], func(reg *registry.Registry, in *Intent, now time.Time) ([]*logRecord, string, error) {
		if in.Status != intentSuspected {
			return nil, "", refuseStatus(in, "only a suspected intent is confirmed")
		}
		if do := oneLine(intentDo); do != "" {
			in.Do = do
		}
		return retrigger(reg, in, "intent.confirmed", now)
	})
}

// retrigger gives a waiting intent its new trigger and looks back.
func retrigger(reg *registry.Registry, in *Intent, typ string, now time.Time) ([]*logRecord, string, error) {
	old := in.When
	tr, err := setIntentTrigger(reg, in, intentWhen, intentFor, intentExpires, now)
	if err != nil {
		return nil, "", err
	}
	in.Reason, in.Note = "", ""
	data := map[string]any{}
	if old != "" {
		data["before"] = old
	}
	recs := []*logRecord{setIntentStatus(in, intentWaiting, typ, "", data)}
	armed, err := armIntent(reg, in, tr, now)
	if err != nil {
		return nil, "", err
	}
	return append(recs, armed...), "", nil
}

func runIntentChecked(cmd *cobra.Command, args []string) error {
	return changeIntent(args[0], func(reg *registry.Registry, in *Intent, now time.Time) ([]*logRecord, string, error) {
		invalid := oneLine(intentInvalidF)
		if invalid == "" {
			if in.Checked != nil {
				return nil, "already checked", nil
			}
			stamp := taskTimestamp(now)
			in.Checked = &stamp
			return []*logRecord{intentRecord(in, "intent.checked", "", nil)}, "", nil
		}
		if in.Status != intentWaiting {
			return nil, "", refuseStatus(in, "only a waiting intent can be invalid")
		}
		stamp := taskTimestamp(now)
		in.Checked, in.Reason = &stamp, invalid
		return []*logRecord{setIntentStatus(in, intentInvalid, "intent.invalid", invalid, nil)}, "", nil
	})
}

// autoAllowed: only the orchestrator or the user may file a command that
// runs by itself (design 4.1).
func autoAllowed(in *Intent) bool {
	return in.CreatedBy == "orchestrator" || in.CreatedBy == "user"
}

func runIntentRun(cmd *cobra.Command, args []string) error {
	return changeIntent(args[0], func(reg *registry.Registry, in *Intent, now time.Time) ([]*logRecord, string, error) {
		switch {
		case in.Status != intentFired:
			return nil, "", refuseStatus(in, "only a fired intent is run, once")
		case in.Fired == nil || in.Fired.Outcome != outcomePositive:
			return nil, "", refuseStatus(in, "it did not happen")
		case in.Auto == "":
			return nil, "", refuseStatus(in, "it has no --auto command")
		case !autoAllowed(in):
			return nil, "", refuseStatus(in, "filed by "+in.CreatedBy+", not by the orchestrator or the user")
		}
		return []*logRecord{setIntentStatus(in, intentRunning, "intent.running", "", map[string]any{"auto": in.Auto})}, "", nil
	})
}

func runIntentDelivered(cmd *cobra.Command, args []string) error {
	return changeIntent(args[0], func(reg *registry.Registry, in *Intent, now time.Time) ([]*logRecord, string, error) {
		switch in.Status {
		case intentFired, intentRunning, intentExpired, intentInvalid:
		case intentDone, intentCancelled:
			return nil, "already " + in.Status, nil
		default:
			return nil, "", refuseStatus(in, "nothing to deliver")
		}
		if in.Delivered != nil {
			return nil, "already delivered", nil
		}
		stamp := taskTimestamp(now)
		in.Delivered = &stamp
		return []*logRecord{intentRecord(in, "intent.delivered", "", map[string]any{"owner": in.Owner})}, "", nil
	})
}
