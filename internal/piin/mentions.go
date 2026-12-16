package piin

import (
	"regexp"
	"strings"
	"unicode"
)

var (
	quotePrefixRe = regexp.MustCompile("^ {0,3}>[ \t]?")
	fenceStartRe  = regexp.MustCompile("^(?:`{3,}|~{3,})")
	tickRunRe     = regexp.MustCompile("`+")
)

// Match the code boundaries used by ui/markdown.js before deciding whom to wake.
func stripCodeForMentions(body string) string {
	if !strings.Contains(body, "@") || !strings.ContainsAny(body, "`~") {
		return body
	}
	var text strings.Builder
	var fence string
	var fenceDepth int
	for line := range strings.SplitSeq(body, "\n") {
		depth := 0
		for {
			prefix := quotePrefixRe.FindString(line)
			if prefix == "" {
				break
			}
			line = line[len(prefix):]
			depth++
		}

		// An unclosed fence inside a quote ends with that quote.
		if fence != "" && depth >= fenceDepth {
			end := strings.TrimSpace(line)
			if depth == fenceDepth && strings.HasPrefix(end, fence) && strings.Trim(end, fence[:1]) == "" {
				fence = ""
			}
			continue
		}
		fence = ""
		line = strings.TrimLeft(line, " \t")
		if start := fenceStartRe.FindString(line); start != "" &&
			(start[0] == '~' || !strings.Contains(line[len(start):], "`")) {
			fence, fenceDepth = start, depth
			continue
		}
		appendOutsideCode(&text, line)
		text.WriteByte('\n')
	}
	return text.String()
}

// Inline delimiters pair only with an equally long run on the same line.
// An unmatched run is literal and must not swallow a later mention.
func appendOutsideCode(text *strings.Builder, line string) {
	runs := tickRunRe.FindAllStringIndex(line, -1)
	from := 0
	for i, open := range runs {
		if open[0] < from {
			continue
		}
		for _, close := range runs[i+1:] {
			if close[1]-close[0] == open[1]-open[0] {
				text.WriteString(line[from:open[0]])
				text.WriteByte(' ')
				from = close[1]
				break
			}
		}
	}
	text.WriteString(line[from:])
}

// Capture whole tokens so a long handle cannot notify a member sharing its prefix.
// Consume URLs before looking at markers in their paths, queries or fragments.
var mentionTokenRe = regexp.MustCompile(`(?i:https?://)|@[a-zA-Z0-9._-]+|#[1-9][0-9]*`)
var mentionMarkers = strings.NewReplacer("＠", "@", "＃", "#")

type roomRoster func(room string) []RoomMember

func isHandleByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '.' || b == '_' || b == '-'
}

// A Markdown destination can include Chinese text and balanced parentheses.
// Stop at its own closing parenthesis so a following mention still works.
func mentionURLEnd(text string, start int) int {
	link := strings.HasSuffix(text[:start], "](")
	depth := 0
	for off, ch := range text[start:] {
		if unicode.IsSpace(ch) {
			return start + off
		}
		if link {
			switch ch {
			case '(':
				depth++
			case ')':
				if depth == 0 {
					return start + off + 1
				}
				depth--
			}
		} else if strings.ContainsRune("<>\"'", ch) || ch >= 0x3000 && ch <= 0x303f ||
			ch >= 0xff00 && ch <= 0xffef || ch >= 0x4e00 && ch <= 0x9fff {
			return start + off
		}
	}
	return len(text)
}

func canStartMention(text string, at, previousEnd int) bool {
	if at == 0 || at == previousEnd {
		return true
	}
	prev := text[at-1]
	switch prev {
	case '\\':
		n := 1
		for n < at && text[at-n-1] == '\\' {
			n++
		}
		return n%2 == 0
	case '/':
		// Allow @one/@two without accepting a handle inside a path.
		return at-1 == previousEnd
	case '@', '#':
		return false
	case '.', '_', '-':
		// Dots in an email's local part are different from prose punctuation.
		before := strings.TrimRight(text[:at], "._-")
		return len(before) == 0 || !isHandleByte(before[len(before)-1])
	}
	return !isHandleByte(prev)
}

func extractMentions(body string) []string {
	return extractRoomMentions(body, "", nil)
}

func extractRoomMentions(body, room string, roster roomRoster) []string {
	if !strings.ContainsAny(body, "@＠") {
		return []string{}
	}
	text := stripCodeForMentions(mentionMarkers.Replace(body))
	seen := make(map[string]bool)
	out := make([]string, 0)
	var names map[string]bool
	previousEnd, urlEnd := -1, 0
	for _, match := range mentionTokenRe.FindAllStringIndex(text, -1) {
		start, end := match[0], match[1]
		if start < urlEnd {
			continue
		}
		if text[start] != '@' && text[start] != '#' {
			urlEnd = mentionURLEnd(text, start)
			continue
		}
		if !canStartMention(text, start, previousEnd) {
			continue
		}
		if text[start] == '#' {
			// A number can introduce a following mention, but never wakes anyone itself.
			previousEnd = end
			continue
		}
		// Scoped package names such as @org/package are not people.
		if end+1 < len(text) && text[end] == '/' && isHandleByte(text[end+1]) {
			continue
		}
		raw := strings.ToLower(text[start+1 : end])
		handle := strings.TrimRight(raw, ".")
		// A registered name may itself end in a period. Prefer the longest
		// visible match before treating trailing periods as punctuation.
		if roster != nil && len(raw) > len(handle) {
			if names == nil {
				names = make(map[string]bool)
				for _, member := range roster(room) {
					names[member.Name] = true
				}
			}
			for n := min(len(raw), 64); n > len(handle); n-- {
				if names[raw[:n]] {
					handle = raw[:n]
					break
				}
			}
		}
		if !ValidPrincipalName(handle) {
			continue
		}
		previousEnd = end
		if !seen[handle] {
			out = append(out, handle)
			seen[handle] = true
		}
	}
	return out
}
