package cmd

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"agmd/pkg/registry"
)

// The journal: agmd's append-only record of what happened to the board.
//
//	~/.agmd/log/<project>/<YYYY-MM>.jsonl   one record per line
//	~/.agmd/log/_/<YYYY-MM>.jsonl           records without a project
//	~/.agmd/log/_turn/<YYYY-MM>.jsonl       turn.* records
//	~/.agmd/log/<dir>/keys.idx              the key index (log_index.go)
//
// writeLogRecord takes the journal's own lock (log/<dir>/.lock). Callers that
// changed a task hold the project lock while they write, so the order is
// always project lock, then journal lock; never the other way round.

const (
	logNoProjectDir = "_"
	logTurnDir      = "_turn"
	logKeysFile     = "keys.idx"
	logIDPrefix     = "ev-"
)

// logRecord is one line of the journal. Field names and meaning follow the
// design (agents docs/designs/tracking-intents-memory.md, section 2.2).
type logRecord struct {
	ID          string          `json:"id"`
	T           string          `json:"t"`
	Type        string          `json:"type"`
	Key         string          `json:"key,omitempty"`
	Project     string          `json:"project,omitempty"`
	Task        string          `json:"task,omitempty"`
	Actor       string          `json:"actor,omitempty"`
	Ref         string          `json:"ref,omitempty"`
	Turn        string          `json:"turn,omitempty"`
	Before      map[string]any  `json:"before,omitempty"`
	After       map[string]any  `json:"after,omitempty"`
	Why         string          `json:"why,omitempty"`
	Data        json.RawMessage `json:"data,omitempty"`
	TaskMissing bool            `json:"task_missing,omitempty"`
	Shadow      bool            `json:"shadow,omitempty"` // reported with --shadow: its key is kept apart
}

func getLogRoot(reg *registry.Registry) string {
	return filepath.Join(reg.BasePath, "log")
}

// logDirName is the journal folder a record belongs in.
func logDirName(rec *logRecord) string {
	switch {
	case strings.HasPrefix(rec.Type, "turn."):
		return logTurnDir
	case rec.Project == "":
		return logNoProjectDir
	default:
		return rec.Project
	}
}

// lockLogDir takes the journal lock of one log folder, creating it.
func lockLogDir(dir string) (func(), error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("failed to create log directory: %w", err)
	}
	f, err := os.OpenFile(filepath.Join(dir, taskLockFilename), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("failed to open log lock: %w", err)
	}
	if err := lockFile(f); err != nil {
		f.Close()
		return nil, fmt.Errorf("failed to lock log: %w", err)
	}
	return func() {
		unlockFile(f) //nolint:errcheck
		f.Close()
	}, nil
}

// writeLogRecord appends rec to its journal and returns its id. A record
// whose key is already in that journal is not written again: the first
// record's id comes back with repeat=true. ID, T and Turn are filled in when
// empty; Why and Data are redacted.
//
// A new record that can fire an intent (intentListens) is matched against
// the waiting intents under the intent lock, taken before the journal
// lock: the intents are fired before the event is appended (a crash in
// between leaves the event's key free, and its repeat finds them fired),
// and their intent.* records follow the event. A task.* record matches
// nothing while no intent was ever filed: the task's state is on disk
// before the record, and `intent add` reads it.
func writeLogRecord(reg *registry.Registry, rec *logRecord) (id string, repeat bool, err error) {
	if !intentListens(rec) {
		return appendLogRecord(reg, rec, nil)
	}
	if strings.HasPrefix(rec.Type, "task.") {
		if _, statErr := os.Stat(getIntentRoot(reg)); statErr != nil {
			return appendLogRecord(reg, rec, nil)
		}
	}
	unlock, lockErr := lockIntents(reg)
	if lockErr != nil {
		fmt.Fprintf(os.Stderr, "warning: intents not matched: %v\n", lockErr)
		return appendLogRecord(reg, rec, nil)
	}
	defer unlock()
	var fired []*logRecord
	id, repeat, err = appendLogRecord(reg, rec, func() { fired = matchIntents(reg, rec) })
	writeIntentRecords(reg, fired) // intent.* records match nothing: no second intent lock
	return id, repeat, err
}

// appendLogRecord is writeLogRecord without the intents. beforeAppend runs
// under the journal lock once the record is known to be new and has its
// id, just before it is appended.
func appendLogRecord(reg *registry.Registry, rec *logRecord, beforeAppend func()) (id string, repeat bool, err error) {
	if strings.ContainsAny(rec.Key, "\t\n\r") {
		return "", false, newTaskError("invalid_input", "--key must not contain a tab or a line break")
	}
	dir := filepath.Join(getLogRoot(reg), logDirName(rec))
	unlock, err := lockLogDir(dir)
	if err != nil {
		return "", false, err
	}
	defer unlock()

	if err := repairLogDir(dir); err != nil {
		return "", false, err
	}
	if rec.Key != "" {
		first, found, err := findLogKey(dir, rec.indexKey(), rec.scope())
		if err != nil {
			return "", false, err
		}
		if found {
			return first, true, nil
		}
	}

	now := taskNow().UTC()
	if rec.ID == "" {
		rec.ID = newLogID(now)
	}
	if rec.T == "" {
		rec.T = taskTimestamp(now)
	}
	if rec.Turn == "" {
		rec.Turn = currentTurnID(now)
	}
	rec.Why = redactText(rec.Why)
	if len(rec.Data) > 0 {
		rec.Data = redactJSON(rec.Data)
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return "", false, err
	}
	if beforeAppend != nil {
		beforeAppend()
	}
	path := filepath.Join(dir, now.Format("2006-01")+".jsonl")
	if err := appendLine(path, line); err != nil {
		return "", false, fmt.Errorf("failed to write journal: %w", err)
	}
	// The journal is written first: a crash before the index lines leaves
	// them out, and the next write of this folder, keyed or not, adds them
	// back from the journal's last record (repairLogDir).
	if lines := rec.indexLines(); len(lines) > 0 {
		if err := appendIndexLines(dir, lines); err != nil {
			return "", false, fmt.Errorf("failed to write key index: %w", err)
		}
	}
	return rec.ID, false, nil
}

// lookupLogKey tells whether rec's key is already in its journal for the
// same task (and the same mode: live or shadow), and the first record's id. `log add` asks it before a rule
// runs, so a repeat changes nothing. The caller holds the project lock, so
// no other rule can write the key in between.
func lookupLogKey(reg *registry.Registry, rec *logRecord) (string, bool, error) {
	if rec.Key == "" {
		return "", false, nil
	}
	if strings.ContainsAny(rec.Key, "\t\n\r") {
		return "", false, newTaskError("invalid_input", "--key must not contain a tab or a line break")
	}
	dir := filepath.Join(getLogRoot(reg), logDirName(rec))
	unlock, err := lockLogDir(dir)
	if err != nil {
		return "", false, err
	}
	defer unlock()
	if err := repairLogDir(dir); err != nil {
		return "", false, err
	}
	return findLogKey(dir, rec.indexKey(), rec.scope())
}

// appendLine appends one line in a single write. Only callers holding the
// journal lock append, so lines never interleave.
func appendLine(path string, line []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	buf := make([]byte, 0, len(line)+1)
	buf = append(append(buf, line...), '\n')
	if _, err := f.Write(buf); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// journalFiles lists a log folder's month files, oldest first.
func journalFiles(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") && !strings.HasPrefix(e.Name(), ".") {
			files = append(files, filepath.Join(dir, e.Name()))
		}
	}
	sort.Strings(files)
	return files
}

func newestJournalFile(dir string) string {
	files := journalFiles(dir)
	if len(files) == 0 {
		return ""
	}
	return files[len(files)-1]
}

// repairJournalTail ends a journal whose last line has no newline: a line
// that is a whole record gets its newline, anything else is cut off.
func repairJournalTail(path string) error {
	return repairTail(path, func(tail []byte) bool {
		var rec logRecord
		return json.Unmarshal(tail, &rec) == nil && rec.ID != ""
	})
}

// repairTail cuts off a last line that does not end in a newline, unless
// keep says it is whole (then only the newline is added). A missing file
// is fine.
func repairTail(path string, keep func(tail []byte) bool) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	size := info.Size()
	if size == 0 {
		return nil
	}
	last := make([]byte, 1)
	if _, err := f.ReadAt(last, size-1); err != nil {
		return err
	}
	if last[0] == '\n' {
		return nil
	}
	start, err := lastLineStart(f, size)
	if err != nil {
		return err
	}
	tail := make([]byte, size-start)
	if _, err := f.ReadAt(tail, start); err != nil {
		return err
	}
	if keep != nil && keep(tail) {
		_, err := f.WriteAt([]byte{'\n'}, size)
		return err
	}
	return f.Truncate(start)
}

// lastLineStart finds the offset just after the last newline before size.
func lastLineStart(f *os.File, size int64) (int64, error) {
	const chunk = 4096
	buf := make([]byte, chunk)
	end := size
	for end > 0 {
		start := end - chunk
		if start < 0 {
			start = 0
		}
		n, err := f.ReadAt(buf[:end-start], start)
		if err != nil && err != io.EOF {
			return 0, err
		}
		if i := bytes.LastIndexByte(buf[:n], '\n'); i >= 0 {
			return start + int64(i) + 1, nil
		}
		end = start
	}
	return 0, nil
}

// lastJournalRecord reads only the last line of a month file (its tail is
// repaired: it ends in a newline). A last line that is not a record: nil.
func lastJournalRecord(path string) (*logRecord, error) {
	line, err := readLastLine(path)
	if err != nil || len(line) == 0 {
		return nil, err
	}
	var rec logRecord
	if json.Unmarshal(line, &rec) != nil || rec.ID == "" {
		return nil, nil
	}
	return &rec, nil
}

// readLastLine returns the last newline-terminated line of a file, without
// reading the rest. A missing or empty file: nil.
func readLastLine(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	end := info.Size()
	if end == 0 {
		return nil, nil
	}
	last := make([]byte, 1)
	if _, err := f.ReadAt(last, end-1); err != nil {
		return nil, err
	}
	if last[0] == '\n' {
		end--
	}
	start, err := lastLineStart(f, end)
	if err != nil {
		return nil, err
	}
	line := make([]byte, end-start)
	if _, err := f.ReadAt(line, start); err != nil && err != io.EOF {
		return nil, err
	}
	return bytes.TrimSpace(line), nil
}

// readJournalFile parses one month file. A line that is not a record is
// counted in bad. A last line without its newline is still being written
// (or was torn by a crash and is cut at the next write): it is skipped and
// not counted.
func readJournalFile(path string) (recs []*logRecord, bad int, err error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, nil
		}
		return nil, 0, err
	}
	defer f.Close()
	r := bufio.NewReader(f)
	for {
		line, readErr := r.ReadBytes('\n')
		if readErr == io.EOF {
			break // an unterminated last line, or nothing
		}
		if readErr != nil {
			return nil, 0, readErr
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var rec logRecord
		if json.Unmarshal(line, &rec) != nil || rec.ID == "" || rec.Type == "" {
			bad++
			continue
		}
		recs = append(recs, &rec)
	}
	return recs, bad, nil
}

// Crockford base32: ids sort by time as plain strings.
const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// newLogID makes "ev-" + 10 characters of milliseconds, 2 of the
// microseconds within it and 2 random ones (like a ULID, shorter).
func newLogID(now time.Time) string {
	ms := uint64(now.UnixMilli())
	var b [14]byte
	for i := 9; i >= 0; i-- {
		b[i] = crockford[ms&31]
		ms >>= 5
	}
	us := uint64(now.Nanosecond()/1000) % 1000
	b[10], b[11] = crockford[us>>5], crockford[us&31]
	var rnd [2]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		// No randomness: the time part still orders the id.
		rnd = [2]byte{}
	}
	b[12], b[13] = crockford[rnd[0]&31], crockford[rnd[1]&31]
	return logIDPrefix + string(b[:])
}

// logIDTime is the time part of an id (to the microsecond), for ordering
// records of several journals; "" for an id agmd did not make.
func logIDTime(id string) string {
	if len(id) != len(logIDPrefix)+14 || !strings.HasPrefix(id, logIDPrefix) {
		return ""
	}
	return id[len(logIDPrefix) : len(logIDPrefix)+12]
}

// logIDMonth is the month file ("2026-11") an id was written to.
func logIDMonth(id string) (string, bool) {
	part := logIDTime(id)
	if part == "" {
		return "", false
	}
	part = part[:10] // milliseconds
	var ms uint64
	for _, c := range part {
		i := strings.IndexRune(crockford, c)
		if i < 0 {
			return "", false
		}
		ms = ms<<5 | uint64(i)
	}
	return time.UnixMilli(int64(ms)).UTC().Format("2006-01"), true
}

// turnFileMaxAge: a turn file older than this belongs to a turn that is
// over (design, section 5.4).
const turnFileMaxAge = 6 * time.Hour

// currentTurnID reads the orchestrator's turn id from $AGMD_TURN_FILE. No
// file, a file older than six hours or one without a turn: no turn id.
func currentTurnID(now time.Time) string {
	path := os.Getenv("AGMD_TURN_FILE")
	if path == "" {
		return ""
	}
	info, err := os.Stat(path)
	if err != nil || now.Sub(info.ModTime()) > turnFileMaxAge {
		return ""
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var state struct {
		Turn string `json:"turn"`
	}
	if json.Unmarshal(raw, &state) != nil {
		return ""
	}
	return strings.TrimSpace(state.Turn)
}
