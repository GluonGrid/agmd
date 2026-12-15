package cmd

import (
	"os"
	"regexp"
	"sort"
	"strings"

	"agmd/pkg/registry"
)

// The tasks a note's text names (the owner, 2026-12-10: "all task names in a
// note become links"): `agmd note new` and `append` put them in the note's
// tasks field, as the Agents app's notes service does (notes.py mentioned) and
// as the app draws them. A kebab name anywhere in the prose, any name as a
// whole `code`; never in a code block, a link's address or a path ("jobs/a-b",
// "a-b.md"). A single word ("notes") only as code: prose has such words.

const noteTasksMax = 100 // tasks linked per note (a plan names many)

var (
	noteURLRE      = regexp.MustCompile(`https?://[^\s<>)\]]+`)
	noteLinkAddrRE = regexp.MustCompile(`\]\([^)\s]*\)`)
	noteCodeRE     = regexp.MustCompile("`([^`\n]+)`")
)

func noteNameChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '/' || c == '-'
}

// noteWithoutFences blanks the fenced code blocks (``` or ~~~) of a text.
func noteWithoutFences(text string) string {
	var b strings.Builder
	fence := ""
	for _, line := range strings.SplitAfter(text, "\n") {
		t := strings.TrimSpace(line)
		switch {
		case fence == "" && (strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~")):
			fence = t[:3]
		case fence != "":
			if strings.HasPrefix(t, fence) {
				fence = ""
			}
		default:
			b.WriteString(line)
			continue
		}
		b.WriteString("\n")
	}
	return b.String()
}

// mentionedTasks returns the names of `names` that the text names, in the
// order it first names them.
func mentionedTasks(text string, names map[string]bool) []string {
	if len(names) == 0 || text == "" {
		return nil
	}
	text = noteWithoutFences(text)
	text = noteLinkAddrRE.ReplaceAllString(noteURLRE.ReplaceAllString(text, " "), "]")
	type hit struct {
		at   int
		name string
	}
	var hits []hit
	for _, m := range noteCodeRE.FindAllStringSubmatchIndex(text, -1) {
		if n := strings.TrimSpace(text[m[2]:m[3]]); names[n] {
			hits = append(hits, hit{m[0], n})
		}
	}
	prose := noteCodeRE.ReplaceAllStringFunc(text, func(s string) string { return strings.Repeat(" ", len(s)) })
	// a name is a whole run of name characters, a full stop after it aside
	for i := 0; i < len(prose); {
		if !noteNameChar(prose[i]) {
			i++
			continue
		}
		j := i
		for j < len(prose) && noteNameChar(prose[j]) {
			j++
		}
		if tok := strings.TrimRight(prose[i:j], "."); strings.Contains(tok, "-") && names[tok] {
			hits = append(hits, hit{i, tok})
		}
		i = j
	}
	sort.SliceStable(hits, func(a, b int) bool { return hits[a].at < hits[b].at })
	var out []string
	seen := map[string]bool{}
	for _, h := range hits {
		if !seen[h.name] {
			seen[h.name] = true
			out = append(out, h.name)
		}
	}
	return out
}

// projectTaskNames is the set of the project's task names on the board (its
// <name>.md files); empty when the project has no board.
func projectTaskNames(reg *registry.Registry, project string) map[string]bool {
	names := map[string]bool{}
	entries, err := os.ReadDir(getTaskDir(reg, project))
	if err != nil {
		return names
	}
	for _, e := range entries {
		if n := e.Name(); e.Type().IsRegular() && strings.HasSuffix(n, ".md") {
			names[strings.TrimSuffix(n, ".md")] = true
		}
	}
	return names
}
