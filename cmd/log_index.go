package cmd

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The key index of a journal folder, log/<dir>/keys.idx. It answers two
// questions without reading the months:
//
//   - is this key already in the journal for this task? Idempotency is per
//     (key, project, task): one key reported for two tasks applies to each
//     once. A line: "<key>\t<id>\t<project>/<task>".
//   - has this job or merge request already ended? A job.ended, mr.closed
//     or mr.merged with a job:/mr: ref adds "@<type>:<ref>\t<id>\t<scope>\t<at>"
//     (at: the forge's time of a close, data.at, when given).
//
// A shadow event's lines carry the prefix "shadow:", so a shadow report
// never uses up the key of the live one. Reported keys may not start with
// "@" or "shadow:". The file starts with logIndexHeader; an index without
// it (agmd before this format: "<key>\t<id>", per project) is rebuilt from
// the journal once. A line with no scope still matches any task.

const (
	logIndexHeader   = "#agmd-keys 2"
	logShadowPrefix  = "shadow:"
	logEndPrefix     = "@"
	logIndexMaxLine  = 1 << 20
	logEndedJob      = "job.ended"
	logEndedMRClosed = "mr.closed"
	logEndedMRMerged = "mr.merged"
)

// reservedKey: a reported key that would collide with agmd's own lines.
func reservedKey(key string) bool {
	return strings.HasPrefix(key, logEndPrefix) || strings.HasPrefix(key, logShadowPrefix)
}

func (rec *logRecord) modePrefix() string {
	if rec.Shadow {
		return logShadowPrefix
	}
	return ""
}

// indexKey is the key as the index holds it ("" without a key).
func (rec *logRecord) indexKey() string {
	if rec.Key == "" {
		return ""
	}
	return rec.modePrefix() + rec.Key
}

// scope is the task a key is idempotent for.
func (rec *logRecord) scope() string {
	return rec.Project + "/" + rec.Task
}

// endRef is the job or merge request a terminal event ends ("" for others).
func (rec *logRecord) endRef() string {
	switch rec.Type {
	case logEndedJob:
		if jobRefRE.MatchString(rec.Ref) {
			return rec.Ref
		}
	case logEndedMRClosed, logEndedMRMerged:
		if mrRefRE.MatchString(rec.Ref) {
			return rec.Ref
		}
	}
	return ""
}

// indexLines are the index lines a record adds, in one write.
func (rec *logRecord) indexLines() []string {
	var lines []string
	if rec.Key != "" && !strings.ContainsAny(rec.Key, "\t\n\r") {
		lines = append(lines, rec.indexKey()+"\t"+rec.ID+"\t"+rec.scope())
	}
	if ref := rec.endRef(); ref != "" {
		at := ""
		if rec.Type == logEndedMRClosed && len(rec.Data) > 0 {
			var data map[string]any
			if json.Unmarshal(rec.Data, &data) == nil {
				at = dataString(data, "at")
			}
		}
		lines = append(lines, rec.modePrefix()+logEndPrefix+rec.Type+":"+ref+"\t"+rec.ID+"\t"+rec.scope()+"\t"+at)
	}
	return lines
}

// appendIndexLines appends in one write; a new index gets its header.
func appendIndexLines(dir string, lines []string) error {
	path := filepath.Join(dir, logKeysFile)
	if info, err := os.Stat(path); os.IsNotExist(err) || (err == nil && info.Size() == 0) {
		lines = append([]string{logIndexHeader}, lines...)
	}
	return appendLine(path, []byte(strings.Join(lines, "\n")))
}

// repairLogDir runs before every read of the index and every append, under
// the journal lock, and reads only the ends of the files:
//   - a last journal line without its newline (a crash in the middle of an
//     append) gets its newline when it is a whole record, else it is cut off;
//   - an index of the old format is rebuilt; a torn last index line is cut off;
//   - a last record whose index lines are not at the index's end (a crash
//     between the two writes) gets them.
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
	current, err := indexIsCurrent(keysPath)
	if err != nil {
		return err
	}
	if !current {
		return rebuildLogIndex(dir) // holds the last record's lines too
	}
	last, err := lastJournalRecord(newest)
	if err != nil || last == nil {
		return err
	}
	lines := last.indexLines()
	if len(lines) == 0 {
		return nil
	}
	lastLine, err := readLastLine(keysPath)
	if err != nil {
		return err
	}
	if string(lastLine) == strings.TrimSpace(lines[len(lines)-1]) {
		return nil
	}
	if err := appendIndexLines(dir, lines); err != nil {
		return fmt.Errorf("failed to write key index: %w", err)
	}
	return nil
}

// indexIsCurrent: the index exists and starts with the header.
func indexIsCurrent(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	defer f.Close()
	head := make([]byte, len(logIndexHeader)+1)
	n, _ := f.Read(head)
	return string(head[:n]) == logIndexHeader+"\n", nil
}

// rebuildLogIndex writes the index again from every month of the journal.
func rebuildLogIndex(dir string) error {
	lines := []string{logIndexHeader}
	seen := map[string]bool{}
	for _, file := range journalFiles(dir) {
		recs, _, err := readJournalFile(file)
		if err != nil {
			return err
		}
		for _, rec := range recs {
			for _, line := range rec.indexLines() {
				key, _, _ := strings.Cut(line, "\t")
				if !strings.HasPrefix(strings.TrimPrefix(key, logShadowPrefix), logEndPrefix) {
					// A key line: the first record of a (key, task) wins.
					k := key + "\t" + rec.scope()
					if seen[k] {
						continue
					}
					seen[k] = true
				}
				lines = append(lines, line)
			}
		}
	}
	if err := writeFileAtomic(filepath.Join(dir, logKeysFile), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		return fmt.Errorf("failed to rebuild key index: %w", err)
	}
	return nil
}

// scanLogIndex calls fn for every line of the index (key, id, scope, at;
// hasScope false for a line of the old format). The caller holds the
// journal lock and ran repairLogDir.
func scanLogIndex(dir string, fn func(key, id, scope, at string, hasScope bool) bool) error {
	f, err := os.Open(filepath.Join(dir, logKeysFile))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), logIndexMaxLine)
	for sc.Scan() {
		parts := strings.Split(sc.Text(), "\t")
		if len(parts) < 2 || parts[0] == "" {
			continue // the header, or not a line
		}
		scope, at := "", ""
		if len(parts) > 2 {
			scope = parts[2]
		}
		if len(parts) > 3 {
			at = parts[3]
		}
		if !fn(parts[0], parts[1], scope, at, len(parts) > 2) {
			return nil
		}
	}
	return sc.Err()
}

// findLogKey: the first record with this index key for this scope.
func findLogKey(dir, key, scope string) (string, bool, error) {
	if !indexReady(dir) {
		if err := rebuildLogIndex(dir); err != nil {
			return "", false, err
		}
	}
	id, found := "", false
	err := scanLogIndex(dir, func(k, i, s, _ string, hasScope bool) bool {
		if k == key && (!hasScope || s == scope) {
			id, found = i, true
			return false
		}
		return true
	})
	return id, found, err
}

// indexReady: the folder has a current index (a folder without a journal
// needs none).
func indexReady(dir string) bool {
	if newestJournalFile(dir) == "" {
		return true
	}
	ok, err := indexIsCurrent(filepath.Join(dir, logKeysFile))
	return err == nil && ok
}

// logEnd is a terminal event of a job or merge request found in the index.
type logEnd struct {
	typ string
	id  string
	at  string // mr.closed: the forge's time of the close, if reported
}

// findLogEnds lists the terminal events of ref in the journal of project
// (live ones; with shadow also the shadow ones). It takes the journal lock;
// the caller holds the project lock.
func findLogEnds(dir, ref string, shadow bool) ([]logEnd, error) {
	unlock, err := lockLogDir(dir)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := repairLogDir(dir); err != nil {
		return nil, err
	}
	if !indexReady(dir) {
		if err := rebuildLogIndex(dir); err != nil {
			return nil, err
		}
	}
	var ends []logEnd
	err = scanLogIndex(dir, func(k, id, _, at string, _ bool) bool {
		if shadow {
			k = strings.TrimPrefix(k, logShadowPrefix)
		}
		if !strings.HasPrefix(k, logEndPrefix) {
			return true
		}
		typ, r, ok := strings.Cut(strings.TrimPrefix(k, logEndPrefix), ":")
		if ok && r == ref {
			ends = append(ends, logEnd{typ: typ, id: id, at: at})
		}
		return true
	})
	return ends, err
}

// endedBefore says why an event at time at (data.at, may be empty) comes
// after the end of its job or merge request: "" when it does not. A merge
// and a job's end are final. A close is final unless the event is newer
// than it by the forge's times (the request was opened again).
func endedBefore(ends []logEnd, at string) string {
	reason := ""
	for _, e := range ends {
		switch e.typ {
		case logEndedMRMerged:
			return "already merged"
		case logEndedJob:
			return "already ended"
		case logEndedMRClosed:
			if !newerThan(at, e.at) {
				reason = "already closed"
			}
		}
	}
	return reason
}

// newerThan: a and b are both times and a is after b.
func newerThan(a, b string) bool {
	ta, errA := time.Parse(time.RFC3339, a)
	tb, errB := time.Parse(time.RFC3339, b)
	return errA == nil && errB == nil && ta.After(tb)
}
