package cmd

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"agmd/pkg/registry"

	"gopkg.in/yaml.v3"
)

// Intents: recorded promises "when X, do Y" with a trigger a program can
// check (design, agents docs/designs/tracking-intents-memory.md, 2.5 and 4).
//
//	~/.agmd/intent/<project>/<id>.md   front matter and a body (Do/Why/...)
//	~/.agmd/intent/_/<id>.md           intents without a project
//	~/.agmd/intent/.lock               the intent lock
//
// Every change of an intent file holds the intent lock (lockIntents), one
// for all projects: an event of a merge request or a job may fire an intent
// of any project. Lock order: project lock(s), then the intent lock, then a
// journal lock. Nothing takes a project lock while it holds the intent
// lock, and the intent lock is never taken twice in one process (flock is
// per open file: a nested call blocks forever).

const (
	intentSuspected = "suspected"
	intentWaiting   = "waiting"
	intentFired     = "fired"
	intentRunning   = "running"
	intentDone      = "done"
	intentExpired   = "expired"
	intentCancelled = "cancelled"
	intentInvalid   = "invalid"

	outcomePositive = "positive"
	outcomeNegative = "negative"
	outcomeExpired  = "expired"

	intentIDPrefix = "int-"
)

var intentStatuses = []string{intentSuspected, intentWaiting, intentFired, intentRunning,
	intentDone, intentExpired, intentCancelled, intentInvalid}

// intentOpen: not done and not cancelled. `intent list` shows these.
func intentOpen(status string) bool {
	return status != intentDone && status != intentCancelled
}

// Intent is one promise. Checked, Delivered and Fired are null until set.
type Intent struct {
	ID         string `yaml:"id" json:"id"`
	Status     string `yaml:"status" json:"status"`
	When       string `yaml:"when" json:"when"`
	OnNegative string `yaml:"on_negative" json:"on_negative"`
	Owner      string `yaml:"owner" json:"owner"`
	Project    string `yaml:"project,omitempty" json:"project,omitempty"`
	Task       string `yaml:"task,omitempty" json:"task,omitempty"`
	Auto       string `yaml:"auto" json:"auto"`
	CreatedBy  string `yaml:"created_by" json:"created_by"`
	// TriggerBy and TriggerAt: who set the current trigger (add, confirm,
	// reschedule) and when. A check: runs only when TriggerBy is the
	// orchestrator or the user (triggerAuthor).
	TriggerBy string        `yaml:"trigger_by,omitempty" json:"trigger_by,omitempty"`
	TriggerAt string        `yaml:"trigger_at,omitempty" json:"trigger_at,omitempty"`
	Checked   *string       `yaml:"checked" json:"checked"`
	CreatedAt string        `yaml:"created_at" json:"created_at"`
	UpdatedAt string        `yaml:"updated_at,omitempty" json:"updated_at,omitempty"`
	ExpiresAt string        `yaml:"expires_at" json:"expires_at"`
	Turn      string        `yaml:"turn,omitempty" json:"turn,omitempty"`
	Fired     *intentFiring `yaml:"fired" json:"fired"`
	Delivered *string       `yaml:"delivered" json:"delivered"`
	// Reason: why it was cancelled, dismissed or made invalid. Note: the
	// note of `done`.
	Reason string `yaml:"reason,omitempty" json:"reason,omitempty"`
	Note   string `yaml:"note,omitempty" json:"note,omitempty"`

	Do      string   `yaml:"-" json:"do"`
	Why     string   `yaml:"-" json:"why,omitempty"`
	Context string   `yaml:"-" json:"context,omitempty"`
	Links   []string `yaml:"-" json:"links,omitempty"`
}

// intentFiring is what fired (or expired) the intent: the event's record id
// (or "clock", "check", "state"), the outcome and a line about it.
type intentFiring struct {
	T       string `yaml:"t" json:"t"`
	Event   string `yaml:"event" json:"event"`
	Outcome string `yaml:"outcome" json:"outcome"`
	Detail  string `yaml:"detail,omitempty" json:"detail,omitempty"`
}

func getIntentRoot(reg *registry.Registry) string {
	return filepath.Join(reg.BasePath, "intent")
}

// intentDirName is the folder of a project's intents; "_" without one.
func intentDirName(project string) string {
	if project == "" {
		return logNoProjectDir
	}
	return project
}

func intentPath(reg *registry.Registry, in *Intent) string {
	return filepath.Join(getIntentRoot(reg), intentDirName(in.Project), in.ID+".md")
}

// lockIntents takes the intent lock, creating the folder.
func lockIntents(reg *registry.Registry) (func(), error) {
	root := getIntentRoot(reg)
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, fmt.Errorf("failed to create intent directory: %w", err)
	}
	f, err := os.OpenFile(filepath.Join(root, taskLockFilename), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("failed to open intent lock: %w", err)
	}
	if err := lockFile(f); err != nil {
		f.Close()
		return nil, fmt.Errorf("failed to lock intents: %w", err)
	}
	return func() {
		unlockFile(f) //nolint:errcheck
		f.Close()
	}, nil
}

// newIntentID: int-<YYYYMMDD>-<HHMM>-<4 hex>.
func newIntentID(now time.Time) string {
	var b [2]byte
	if _, err := rand.Read(b[:]); err != nil {
		b = [2]byte{byte(now.Nanosecond()), byte(now.Nanosecond() >> 8)}
	}
	return intentIDPrefix + now.UTC().Format("20060102-1504") + "-" + hex.EncodeToString(b[:])
}

func validIntentID(id string) bool {
	if !strings.HasPrefix(id, intentIDPrefix) || len(id) > 64 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

// encodeIntent renders front matter and the body lines.
func encodeIntent(in *Intent) ([]byte, error) {
	fm, err := yaml.Marshal(in)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	buf.WriteString("---\n")
	buf.Write(fm)
	buf.WriteString("---\n")
	fmt.Fprintf(&buf, "Do: %s\n", in.Do)
	if in.Why != "" {
		fmt.Fprintf(&buf, "Why: %s\n", in.Why)
	}
	if in.Context != "" {
		fmt.Fprintf(&buf, "Context: %s\n", in.Context)
	}
	if len(in.Links) > 0 {
		fmt.Fprintf(&buf, "Links: %s\n", strings.Join(in.Links, " "))
	}
	return buf.Bytes(), nil
}

func loadIntent(path string) (*Intent, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	fm, body, err := extractTaskFrontmatter(raw)
	if err != nil {
		return nil, err
	}
	in := &Intent{}
	if err := yaml.Unmarshal(fm, in); err != nil {
		return nil, fmt.Errorf("invalid intent %s: %w", filepath.Base(path), err)
	}
	if in.ID == "" {
		in.ID = strings.TrimSuffix(filepath.Base(path), ".md")
	}
	for _, line := range strings.Split(string(body), "\n") {
		label, value, ok := strings.Cut(line, ": ")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		switch label {
		case "Do":
			in.Do = value
		case "Why":
			in.Why = value
		case "Context":
			in.Context = value
		case "Links":
			in.Links = strings.Fields(value)
		}
	}
	return in, nil
}

// saveIntent writes the file (the caller holds the intent lock).
func saveIntent(reg *registry.Registry, in *Intent, now time.Time) error {
	in.UpdatedAt = taskTimestamp(now)
	data, err := encodeIntent(in)
	if err != nil {
		return err
	}
	path := intentPath(reg, in)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("failed to create intent directory: %w", err)
	}
	return writeFileAtomic(path, data, 0o644)
}

// assignIntentID gives a new intent a free id. The caller holds the
// intent lock, so the id stays free until createIntent writes it.
func assignIntentID(reg *registry.Registry, in *Intent, now time.Time) error {
	for i := 0; i < 20; i++ {
		in.ID = newIntentID(now)
		if !intentIDTaken(reg, in.ID) {
			return nil
		}
	}
	return fmt.Errorf("failed to find a free intent id")
}

// intentIDTaken: is id used in any project's folder? Ids are global
// (findIntent looks in every folder), so one project's free id is not
// enough.
func intentIDTaken(reg *registry.Registry, id string) bool {
	root := getIntentRoot(reg)
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if _, err := os.Lstat(filepath.Join(root, e.Name(), id+".md")); err == nil {
			return true
		}
	}
	return false
}

// createIntent writes a new intent (its id from assignIntentID).
func createIntent(reg *registry.Registry, in *Intent, now time.Time) error {
	if err := os.MkdirAll(filepath.Dir(intentPath(reg, in)), 0o755); err != nil {
		return fmt.Errorf("failed to create intent directory: %w", err)
	}
	in.UpdatedAt = taskTimestamp(now)
	data, err := encodeIntent(in)
	if err != nil {
		return err
	}
	if err := writeFileExclusive(intentPath(reg, in), data, 0o644); err != nil {
		return fmt.Errorf("failed to write intent: %w", err)
	}
	return nil
}

// loadIntents reads the intents of the given folders (none: all). A file
// that cannot be read is reported on stderr and skipped.
func loadIntents(reg *registry.Registry, dirs ...string) []*Intent {
	root := getIntentRoot(reg)
	if len(dirs) == 0 {
		entries, _ := os.ReadDir(root)
		for _, e := range entries {
			if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
				dirs = append(dirs, e.Name())
			}
		}
	}
	var out []*Intent
	for _, dir := range dirs {
		entries, _ := os.ReadDir(filepath.Join(root, dir))
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".md") {
				continue
			}
			in, err := loadIntent(filepath.Join(root, dir, name))
			if err != nil {
				fmt.Fprintf(os.Stderr, "warning: skipped intent %s/%s: %v\n", dir, name, err)
				continue
			}
			out = append(out, in)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt < out[j].CreatedAt
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// findIntent loads one intent by id from any project.
func findIntent(reg *registry.Registry, id string) (*Intent, error) {
	id = strings.TrimSpace(id)
	if !validIntentID(id) {
		return nil, newTaskError("invalid_input", "invalid intent id '%s'", id)
	}
	root := getIntentRoot(reg)
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		path := filepath.Join(root, e.Name(), id+".md")
		if _, err := os.Stat(path); err == nil {
			return loadIntent(path)
		}
	}
	return nil, newTaskError("not_found", "intent '%s' not found", id)
}

// setIntentStatus changes the status and returns the intent.* record of the
// change (written by the caller once no journal lock is held).
func setIntentStatus(in *Intent, status, typ, why string, data map[string]any) *logRecord {
	before := in.Status
	in.Status = status
	rec := intentRecord(in, typ, why, data)
	if before != status {
		rec.Before = map[string]any{"status": before}
		rec.After = map[string]any{"status": status}
	}
	return rec
}

// intentRecord is the journal record of a change of in.
func intentRecord(in *Intent, typ, why string, data map[string]any) *logRecord {
	d := map[string]any{"id": in.ID}
	if in.When != "" {
		d["when"] = in.When
	}
	for k, v := range data {
		d[k] = v
	}
	raw, _ := json.Marshal(d)
	return &logRecord{
		Type:    typ,
		Project: in.Project,
		Task:    in.Task,
		Actor:   logActor(""),
		Ref:     "intent:" + in.ID,
		Why:     why,
		Data:    raw,
	}
}

// writeIntentRecords writes intent.* records; a failure is reported, the
// change of the intent stays.
func writeIntentRecords(reg *registry.Registry, recs []*logRecord) {
	for _, rec := range recs {
		if rec == nil {
			continue
		}
		if _, _, err := writeLogRecord(reg, rec); err != nil {
			fmt.Fprintf(os.Stderr, "warning: the intent changed, but the journal was not written: %v\n", err)
		}
	}
}

// fireIntent sets the intent fired (or, on a negative outcome with
// on_negative: cancel, cancelled) and returns the record.
func fireIntent(in *Intent, outcome, event, detail string, now time.Time) *logRecord {
	in.Fired = &intentFiring{T: taskTimestamp(now), Event: event, Outcome: outcome, Detail: detail}
	in.Delivered = nil
	data := map[string]any{"outcome": outcome, "event": event}
	if outcome == outcomeNegative && in.OnNegative == "cancel" {
		in.Reason = "did not happen: " + detail
		return setIntentStatus(in, intentCancelled, "intent.cancelled", in.Reason, data)
	}
	why := detail
	if outcome == outcomeNegative {
		why = "did not happen: " + detail
	}
	return setIntentStatus(in, intentFired, "intent.fired", why, data)
}
