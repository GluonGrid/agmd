package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
			return nil, "", refuseStatus(in, "file a new intent")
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
//
// Who may: the orchestrator and the user any intent; anyone else (a job,
// the cli, a hook) only an intent it filed itself, never into a check:
// trigger, and the intent loses its --auto command. The new trigger's
// author and time are recorded (trigger_by, trigger_at).
func retrigger(reg *registry.Registry, in *Intent, typ string, now time.Time) ([]*logRecord, string, error) {
	actor := logActor("")
	trusted := trustedActor(actor)
	if !trusted && in.CreatedBy != actor {
		return nil, "", newTaskError("forbidden", "intent %s was filed by %s: only the orchestrator, the user or %s may change its trigger (you are %s)", in.ID, in.CreatedBy, in.CreatedBy, actor)
	}
	if !trusted && strings.HasPrefix(strings.TrimSpace(intentWhen), "check:") {
		return nil, "", newTaskError("forbidden", "only the orchestrator or the user may set a check: trigger (you are %s)", actor)
	}
	old := in.When
	tr, err := setIntentTrigger(reg, in, intentWhen, intentFor, intentExpires, now)
	if err != nil {
		return nil, "", err
	}
	in.Reason, in.Note = "", ""
	in.TriggerBy, in.TriggerAt = actor, taskTimestamp(now)
	data := map[string]any{"by": actor}
	if old != "" {
		data["before"] = old
	}
	if !trusted && in.Auto != "" {
		data["auto_dropped"] = in.Auto
		in.Auto = ""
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

// trustedActor: the actors that may file what runs by itself (design 4.1).
func trustedActor(actor string) bool {
	return actor == "orchestrator" || actor == "user"
}

// triggerAuthor is who set the current trigger (older files: the filer).
func triggerAuthor(in *Intent) string {
	if in.TriggerBy != "" {
		return in.TriggerBy
	}
	return in.CreatedBy
}

// checkAllowed: a check: trigger runs only when the orchestrator or the
// user set it.
func checkAllowed(in *Intent) bool {
	return trustedActor(triggerAuthor(in))
}

// autoAllowed: an --auto command runs only when the orchestrator or the
// user filed it and set its current trigger.
func autoAllowed(in *Intent) bool {
	return trustedActor(in.CreatedBy) && trustedActor(triggerAuthor(in))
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
			return nil, "", refuseStatus(in, "filed by "+in.CreatedBy+", trigger set by "+triggerAuthor(in)+": not both by the orchestrator or the user")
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
