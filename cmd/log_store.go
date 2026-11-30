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
//	~/.agmd/log/<dir>/keys.idx              "<key>\t<id>" per line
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
func writeLogRecord(reg *registry.Registry, rec *logRecord) (id string, repeat bool, err error) {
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
		first, found, err := findLogKey(dir, rec.Key)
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
	path := filepath.Join(dir, now.Format("2006-01")+".jsonl")
	if err := appendLine(path, line); err != nil {
		return "", false, fmt.Errorf("failed to write journal: %w", err)
	}
	if rec.Key != "" {
		// The journal is written first: a crash before this line leaves the
		// key out of the index, and the next write of this folder, keyed or
		// not, adds it back from the journal's last record (repairLogDir).
		if err := appendKeyLine(dir, rec.Key, rec.ID); err != nil {
			return "", false, fmt.Errorf("failed to write key index: %w", err)
		}
	}
	return rec.ID, false, nil
}

// lookupLogKey tells whether key is already in the journal rec would be
// written to, and the first record's id. `log add` asks it before a rule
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
	return findLogKey(dir, rec.Key)
}

// repairLogDir runs before every read of keys and every append, under the
// journal lock, and reads only the ends of the files:
//   - a last journal line without its newline (a crash in the middle of an
//     append) gets its newline when it is a whole record, else it is cut off;
//   - a torn last line of keys.idx is cut off;
//   - a keyed last record whose key is not the index's last line (a crash
//     between the two writes) gets its index line.
//
// Checking on every write, not only on keyed ones, keeps the gap from
// sliding back behind a record without a key.
func repairLogDir(dir string) error {
	newest := newestJournalFile(dir)
	if newest == "" {
		return nil
	}
	if err := repairJournalTail(newest); err != nil {
		return fmt.Errorf("failed to repair journal: %w", err)
	}
	keysPath := filepath.Join(dir, logKeysFile)
	if err := repairTail(keysPath, nil); err != nil {
		return fmt.Errorf("failed to repair key index: %w", err)
	}
	last, err := lastJournalRecord(newest)
	if err != nil {
		return err
	}
	if last == nil || last.Key == "" || strings.ContainsAny(last.Key, "\t\n\r") {
		return nil
	}
	if _, err := os.Stat(keysPath); os.IsNotExist(err) {
		_, err := rebuildLogKeys(dir) // holds the last record's key too
		return err
	}
	lastLine, err := readLastLine(keysPath)
	if err != nil {
		return err
	}
	if key, _, _ := strings.Cut(string(lastLine), "\t"); key == last.Key {
		return nil
	}
	if err := appendLine(keysPath, []byte(last.Key+"\t"+last.ID)); err != nil {
		return fmt.Errorf("failed to write key index: %w", err)
	}
	return nil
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

// appendKeyLine adds a key to the index; repairLogDir has cut a torn last
// line before.
func appendKeyLine(dir, key, id string) error {
	return appendLine(filepath.Join(dir, logKeysFile), []byte(key+"\t"+id))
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

// findLogKey looks key up in a folder's index, rebuilt from the journal
// when it is missing. The caller holds the journal lock and ran
// repairLogDir. The index is a few lines per key; the months are not read.
func findLogKey(dir, key string) (string, bool, error) {
	path := filepath.Join(dir, logKeysFile)
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		keys, err := rebuildLogKeys(dir)
		if err != nil {
			return "", false, err
		}
		id, ok := keys[key]
		return id, ok, nil
	}
	if err != nil {
		return "", false, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	prefix := key + "\t"
	for sc.Scan() {
		if line := sc.Text(); strings.HasPrefix(line, prefix) {
			return line[len(prefix):], true, nil
		}
	}
	return "", false, sc.Err()
}

func rebuildLogKeys(dir string) (map[string]string, error) {
	keys := map[string]string{}
	var lines []string
	for _, file := range journalFiles(dir) {
		recs, _, err := readJournalFile(file)
		if err != nil {
			return nil, err
		}
		for _, rec := range recs {
			if rec.Key == "" || strings.ContainsAny(rec.Key, "\t\n\r") {
				continue
			}
			if _, seen := keys[rec.Key]; !seen {
				keys[rec.Key] = rec.ID
				lines = append(lines, rec.Key+"\t"+rec.ID+"\n")
			}
		}
	}
	if err := writeFileAtomic(filepath.Join(dir, logKeysFile), []byte(strings.Join(lines, "")), 0o644); err != nil {
		return nil, fmt.Errorf("failed to rebuild key index: %w", err)
	}
	return keys, nil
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
