package cmd

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// The files and pictures of a note live outside the notes folder, in
// $AGMD_NOTES_MEDIA/<project>/<slug>/ (default ~/agents/app/notes-media), and
// the text names them as [name](media/<name>). agmd only reads their paths.

var noteMediaRE = regexp.MustCompile(`\]\(media/([^)\s/]+)\)`)

func notesMediaRoot() string {
	if v := os.Getenv("AGMD_NOTES_MEDIA"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "agents", "app", "notes-media")
}

// noteMediaPaths returns the absolute paths of the media the body names, once
// each, in text order. Only regular files are listed; a link (the file or a
// folder on the way) is skipped, never followed.
func noteMediaPaths(project, slug, body string) []string {
	root := notesMediaRoot()
	if root == "" || checkNoteProject(project) != nil || checkNoteSlug(slug) != nil {
		return nil
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return nil
	}
	dir := root
	for _, part := range []string{project, slug} {
		dir = filepath.Join(dir, part)
		if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
			return nil
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, m := range noteMediaRE.FindAllStringSubmatch(body, -1) {
		name := m[1]
		if name == "." || name == ".." || strings.HasPrefix(name, ".") || seen[name] {
			continue
		}
		seen[name] = true
		p := filepath.Join(dir, name)
		if fi, err := os.Lstat(p); err == nil && fi.Mode().IsRegular() {
			out = append(out, p)
		}
	}
	return out
}
