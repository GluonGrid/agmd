package cmd

import (
	"regexp"
	"strings"
	"unicode"
)

// One title: a task's subject is its title on every screen. `task new` takes
// it from the first sentence of the text when none is given, and `task lint`
// names the open tasks whose subject is only their slug.

const maxTitleRunes = 100

var (
	titleMarker = regexp.MustCompile(`^(?:#{1,6}\s+|>\s*|[-*+]\s+(?:\[[ xX]\]\s+)?|\d+[.)]\s+)+`)
	titleLink   = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
	titleHuman  = regexp.MustCompile(`(?i)^human:\s*`)
	// titleShort are words whose point does not end a sentence.
	titleShort = regexp.MustCompile(`(?i)(?:^|[\s("'])(?:e\.g|i\.e|etc|vs|cf|approx|incl|resp|nr|mr|mrs|ms|dr|st|z\.b)$`)
)

// slugTitle is the title made from a task's name alone: "fix-auth" -> "Fix Auth".
func slugTitle(name string) string {
	return strings.Title(strings.ReplaceAll(name, "-", " "))
}

// titleFromText is the first sentence of a task's text as a title: without
// Markdown marks and the final point, at most maxTitleRunes long. "" when the
// text has no words.
func titleFromText(text string) string {
	title := strings.Join(strings.Fields(firstParagraph(text)), " ")
	title = titleLink.ReplaceAllString(title, "$1")
	title = strings.NewReplacer("**", "", "`", "").Replace(title)
	title = strings.TrimSpace(titleHuman.ReplaceAllString(title, ""))
	title = title[:sentenceEnd(title)]
	if strings.HasSuffix(title, ".") && !strings.HasSuffix(title, "..") {
		title = strings.TrimSuffix(title, ".")
	}
	title = strings.TrimRight(title, " :")
	runes := []rune(title)
	if len(runes) <= maxTitleRunes {
		return title
	}
	cut := string(runes[:maxTitleRunes-1])
	if i := strings.LastIndex(cut, " "); i > 0 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,;:-–—(") + "…"
}

// firstParagraph is the first heading, list item or wrapped paragraph that
// has words, without its leading mark. Code blocks are passed over.
func firstParagraph(text string) string {
	var lines []string
	fenced := false
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		fence := strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~")
		if fence {
			fenced = !fenced
		}
		mark := titleMarker.FindString(line)
		words := strings.ContainsFunc(line[len(mark):], func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) })
		if len(lines) > 0 && (fence || mark != "" || !words) {
			break
		}
		if fence || fenced || !words {
			continue
		}
		lines = append(lines, line[len(mark):])
		if strings.HasPrefix(mark, "#") {
			break
		}
	}
	return strings.Join(lines, " ")
}

// sentenceEnd is the index just after the first sentence of s, one line.
func sentenceEnd(s string) int {
	for i, r := range s {
		if r != '.' && r != '!' && r != '?' {
			continue
		}
		end := i + 1
		for end < len(s) && strings.ContainsRune(`.!?"')`, rune(s[end])) {
			end++
		}
		if end == len(s) {
			return end
		}
		if s[end] != ' ' {
			continue // inside a name or number: agmd.go, 1.2
		}
		next := []rune(s[end+1:])[0]
		if r == '.' && (unicode.IsLower(next) || titleShort.MatchString(s[:i])) {
			continue
		}
		return end
	}
	return len(s)
}

// subjectIsSlug reports whether a task has no title of its own: its subject
// is empty, its name, or the title made from the name. Not when the text says
// the same, and not for a one-word name without a text: a quick to-do such as
// "Coiffeur" has nothing more to say.
func subjectIsSlug(task *Task) bool {
	subject := strings.TrimSpace(task.Subject)
	if subject == "" {
		return true
	}
	if subject != task.Name && subject != slugTitle(task.Name) {
		return false
	}
	better := titleFromText(task.Content)
	if better == "" {
		return strings.ContainsAny(task.Name, "-_")
	}
	return !strings.EqualFold(better, subject)
}
