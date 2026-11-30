package cmd

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"agmd/pkg/registry"
	"github.com/fatih/color"
)

// A note names its tasks in its front matter ("tasks: a, b"); the task file
// knows nothing of it. The notes of a task are found by reading only the
// front matter of the note files: the notes of the task's own project match
// a plain task name, a note of any project matches "<project>/<task>".

const (
	taskNotesHint     = "Read these notes before you start the task."
	noteFrontMax      = 16 * 1024
	noteFrontMaxLines = 64
)

type taskNoteRef struct {
	Project string `json:"project"`
	Slug    string `json:"slug"`
	Title   string `json:"title"`
	Path    string `json:"path"`
}

// readNoteFrontMatter reads the lines between the two "---" fences of a note
// file and stops there; the body is never read.
func readNoteFrontMatter(path string) (map[string]string, bool) {
	f, err := os.OpenFile(path, os.O_RDONLY|oNoFollow, 0)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, false
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 4096), noteFrontMax)
	if !sc.Scan() || sc.Text() != "---" {
		return nil, false
	}
	meta := map[string]string{}
	for i := 0; i < noteFrontMaxLines && sc.Scan(); i++ {
		line := sc.Text()
		if line == "---" {
			return meta, true
		}
		k, v, ok := strings.Cut(line, ":")
		if ok && noteMetaKeyRE.MatchString(strings.TrimSpace(k)) {
			meta[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return nil, false
}

// notesForTask lists the live notes that name the task. The .trash folder and
// anything that is not <slug>.md are never looked at.
func notesForTask(reg *registry.Registry, project, taskName string) []taskNoteRef {
	projects, err := os.ReadDir(noteRoot(reg))
	if err != nil {
		return nil
	}
	var out []taskNoteRef
	for _, pe := range projects {
		np := pe.Name()
		if !pe.IsDir() || checkNoteProject(np) != nil {
			continue
		}
		dir, err := noteProjectDir(reg, np)
		if err != nil {
			continue
		}
		wants := map[string]bool{project + "/" + taskName: true}
		if np == project {
			wants[taskName] = true
		}
		files, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, fe := range files {
			slug, ok := strings.CutSuffix(fe.Name(), ".md")
			if !ok || !noteSlugRE.MatchString(slug) || !fe.Type().IsRegular() {
				continue
			}
			path := filepath.Join(dir, fe.Name())
			meta, ok := readNoteFrontMatter(path)
			if !ok {
				continue
			}
			hit := false
			for _, t := range cleanNoteTasks(meta["tasks"]) {
				hit = hit || wants[t]
			}
			if !hit {
				continue
			}
			title := cleanNoteTitle(meta["title"])
			if title == "" {
				title = slug
			}
			out = append(out, taskNoteRef{Project: np, Slug: slug, Title: title, Path: path})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Project != out[j].Project {
			return out[i].Project < out[j].Project
		}
		return out[i].Slug < out[j].Slug
	})
	return out
}

// attachNotes fills item.Notes from the note files.
func attachNotes(reg *registry.Registry, item *taskJSONItem) {
	if notes := notesForTask(reg, item.Project, item.Name); len(notes) > 0 {
		item.Notes = notes
		item.NotesHint = taskNotesHint
	}
}

func printTaskNotes(notes []taskNoteRef) {
	if len(notes) == 0 {
		return
	}
	dim := color.New(color.Faint).SprintFunc()
	fmt.Printf("\n%s\n", dim("notes:"))
	for _, n := range notes {
		fmt.Printf("  %s\n    %s\n", n.Title, n.Path)
	}
	fmt.Println(taskNotesHint)
}
