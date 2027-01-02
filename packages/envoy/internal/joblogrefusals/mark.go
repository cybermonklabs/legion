package joblogrefusals

import (
	"bytes"
	"strings"
)

// markPrefix starts a mark line, the line a script writes for a GitHub refusal it met and carried
// on from:
//
//	github-rate-refusal class=<class> credential=<credential> [request=<id>] [answer=<n>] [words=<rest of the line>]
//
// request= is GitHub's request ID of the refused answer, answer= the script's own number of the
// answer within the job, and words= gh's words for it as the log shows them (the rest of the line).
// The script writes the line to $RUNNER_TEMP/github-rate-refusals, which the job's mark step prints
// (a file mark), and to its stderr where it met the refusal (a copy). A mark that could not be kept
// is said by a loss token:
//
//	github-rate-refusal lost=<what> [answer=<n>]
var markPrefix = []byte("github-rate-refusal")

// mark is a parsed mark line. class is "" for a class this reader does not know (a marker of
// another version, as the legacy class=graphql), which yields to the class GitHub's words give and
// is unclassified where they give none.
type mark struct {
	class, credential, request, answer, words, lost string
	// text is the whole line, by which a copy and its file mark are told one answer's.
	text string
	// quoted is the evidence of words=, read as the scanner reads a line of the answer's own (its
	// own message as lineOwn names it), for rule (A) in decideGroup.
	quoted evidence
}

// identified answers whether the mark names its answer: a request, an answer number or words.
func (m mark) identified() bool { return m.request != "" || m.answer != "" || m.words != "" }

// parseMark answers the mark text is, or false where text is no mark line. A line that starts
// with the mark's name and does not parse is a mark of no known class or credential.
func parseMark(text []byte) (mark, bool) {
	rest, ok := bytes.CutPrefix(text, markPrefix)
	if !ok || len(rest) > 0 && rest[0] != ' ' {
		return mark{}, false
	}
	m := mark{credential: UnknownCredential, text: string(text)}
	fields := strings.TrimSpace(string(rest))
	for fields != "" {
		if words, ok := strings.CutPrefix(fields, "words="); ok {
			m.words = words
			break
		}
		field, more, _ := strings.Cut(fields, " ")
		fields = strings.TrimLeft(more, " ")
		key, value, _ := strings.Cut(field, "=")
		switch key {
		case "class":
			switch value {
			case Primary, Secondary, GitTransport, Unclassified:
				m.class = value
			}
		case "credential":
			if value != "" {
				m.credential = value
			}
		case "request":
			m.request = value
		case "answer":
			m.answer = value
		case "lost":
			m.lost = value
			if m.lost == "" {
				m.lost = "unnamed"
			}
		}
	}
	return m, true
}
