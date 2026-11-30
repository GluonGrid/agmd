package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The journal never holds the user's name or e-mail address. $AGMD_REDACT
// names the same word list as the agents' redact.py
// ({"names": [...], "emails": [...]}); a name (whole word, any case, any
// whitespace between its words) becomes "the user", an address (any case)
// user@example.com. Without the variable or the file nothing changes, and
// a broken file never stops a write.

const (
	redactName  = "the user"
	redactEmail = "user@example.com"
)

type redactor struct {
	emails *regexp.Regexp
	names  *regexp.Regexp
}

func loadRedactor() *redactor {
	path := os.Getenv("AGMD_REDACT")
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var cfg map[string]any
	if json.Unmarshal(raw, &cfg) != nil {
		return nil
	}
	emails := append(redactList(cfg["emails"]), redactList(cfg["email"])...)
	names := append(redactList(cfg["names"]), redactList(cfg["name"])...)
	r := &redactor{}
	if len(emails) > 0 {
		r.emails = regexp.MustCompile(`(?i)` + alternation(emails, regexp.QuoteMeta))
	}
	if len(names) > 0 {
		r.names = regexp.MustCompile(`(?i)` + alternation(names, func(n string) string {
			words := strings.Fields(n)
			for i, w := range words {
				words[i] = regexp.QuoteMeta(w)
			}
			return strings.Join(words, `\s+`)
		}))
	}
	if r.emails == nil && r.names == nil {
		return nil
	}
	return r
}

func redactList(v any) []string {
	var out []string
	switch x := v.(type) {
	case string:
		if s := strings.TrimSpace(x); s != "" {
			out = append(out, s)
		}
	case []any:
		for _, item := range x {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
	}
	return out
}

// alternation joins the patterns, longest first, so "First Last" wins over
// "Last".
func alternation(items []string, quote func(string) string) string {
	sorted := append([]string(nil), items...)
	for i := 1; i < len(sorted); i++ {
		for j := i; j > 0 && len(sorted[j]) > len(sorted[j-1]); j-- {
			sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
		}
	}
	parts := make([]string, len(sorted))
	for i, s := range sorted {
		parts[i] = quote(s)
	}
	return "(?:" + strings.Join(parts, "|") + ")"
}

func isWordRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

func (r *redactor) apply(s string) string {
	if r == nil || s == "" {
		return s
	}
	if r.emails != nil {
		s = r.emails.ReplaceAllString(s, redactEmail)
	}
	if r.names == nil {
		return s
	}
	var b strings.Builder
	last := 0
	for _, m := range r.names.FindAllStringIndex(s, -1) {
		before, _ := utf8.DecodeLastRuneInString(s[:m[0]])
		after, _ := utf8.DecodeRuneInString(s[m[1]:])
		if (m[0] > 0 && isWordRune(before)) || (m[1] < len(s) && isWordRune(after)) {
			continue // part of a longer word
		}
		b.WriteString(s[last:m[0]])
		b.WriteString(redactName)
		last = m[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

func redactText(s string) string {
	return loadRedactor().apply(s)
}

// redactJSON redacts every string (keys and values) of a JSON value.
func redactJSON(raw json.RawMessage) json.RawMessage {
	r := loadRedactor()
	if r == nil {
		return raw
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return raw
	}
	out, err := json.Marshal(redactValue(r, v))
	if err != nil {
		return raw
	}
	return out
}

func redactValue(r *redactor, v any) any {
	switch x := v.(type) {
	case string:
		return r.apply(x)
	case []any:
		for i := range x {
			x[i] = redactValue(r, x[i])
		}
		return x
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[r.apply(k)] = redactValue(r, val)
		}
		return out
	}
	return v
}
