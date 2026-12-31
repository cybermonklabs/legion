// Package joblogrefusals classifies GitHub rate refusals printed in an Actions workflow job log.
// Refusals of credentials used inside a job may appear only in that job's output.
//
// Scan reads a log in three steps.
//
// It collects each print: a line that shows evidence of a refusal (table.go: a 403 or 429 status,
// a rate header, the limit's words, a secondary limit's words, "Too Many Requests", GraphQL's
// RATE_LIMITED, git's words for GitHub's 429, and the words and statuses that rule one out), and
// each mark line a script wrote (mark.go). A print carries its log time, its line, its step, the
// credential and the request ID it names. A status line, a rate header line or a JSON "type" or
// "status" member (curl -i, gh's indented JSON) joins the next print of its step within 40 lines,
// the one answer's lines printed apart; with none, it is a print of its own. Three kinds of section
// hold no print: the header GitHub prints before a run step's output (a group that opens "##[group]Run
// ", holds the step's script and ends with its "shell: " line and "##[endgroup]"; a script's own group
// holds no "shell: " line, and its lines count), Bazel's output of a failed test (from
// "==================== Test output for " to the line of 80 "=" that ends it), and a line that
// quotes another (a shell's trace "+ ", a diff's "+" or "-", a go test line "    x_test.go:12: ").
// Nor does a line that names no real installation (an ID of 1,000,000 or more: installations) where
// a diff's "+" or "-" follows a test runner's process prefix "[0] " (processQuote) or where it is a
// line of Python unittest's report, which names a test (unittestLine); nor a line in no JSON body
// that names an installation ID below 1,000,000, a test's value, and no real one; nor a JSON body
// that names such an ID on any of its lines and a real one on none (judge).
//
// It groups the prints of one answer, only by what names it: the same request ID anywhere in the
// log; a script's copy of its mark and the mark the mark step prints of the same line (the i-th copy
// with the i-th mark); a copy's words= and the nearest print of its step that holds them (a file mark
// with no copy, the first such print of the log); and within a step, a print of one form that
// repeats the message of a print of another form (Octokit's error and the annotation that fails the
// step with it, gh's JSON and gh's own line).
//
// It decides each group's class once: a mark's class of a known limit (its script read the answer's
// headers), else decide() over the evidence of all its prints, else unclassified where it holds a
// mark. A group whose prints decide no refusal is no record. It never takes a record away: where
// marks were lost (a copy with no file mark, the mark step's cat finding no marks file, the mark
// step failing, a script's loss token or its words "could not keep the mark") Scan answers
// ErrMarksLost beside the records.
//
// The mark step is the step whose "##[group]Run " line names $RUNNER_TEMP/github-rate-refusals: a
// mark line in its output is a file mark, and anywhere else a copy.
package joblogrefusals

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The classes of a refusal. Unclassified is a refusal whose prints name no limit, which leaves that
// credential's hour unknown.
const (
	Primary      = "primary"
	Secondary    = "secondary"
	GitTransport = "git_transport"
	Unclassified = "unclassified"
)

// ErrMarksLost is the error Scan answers, with the records of the log, where the log shows that
// marks of the job's scripts were lost: its refusals are known only as far as the log names them.
var ErrMarksLost = errors.New("the job lost refusal marks its scripts wrote")

// UnknownCredential is the credential of a refusal whose prints name none.
const UnknownCredential = "unknown"

// The identities by which a record's prints were told one answer's. IdentityRequest is a record
// whose prints name GitHub's request ID: prints of two different IDs are never one record.
// IdentityNone is a record of a mark that names no request, no answer and no words: it cannot be
// joined with GitHub's words for the same answer, which count apart, so a census counts these
// records apart as a possible over-count.
const (
	IdentityRequest = "request"
	IdentityMark    = "mark"
	IdentityEcho    = "echo"
	IdentityLine    = "line"
	IdentityNone    = "none"
)

// Record is one refused answer a log holds. Credential is what its prints name ("installation:<id>",
// "user:<id>", "installation" where GitHub named an installation and no id, as it does for an
// Actions job's token, or a mark's credential), else UnknownCredential. Request is GitHub's request
// ID where a print names it. RefusedAt is the log time of its first print, zero where the log holds
// no time; Line is that print's line, from 1.
type Record struct {
	Class      string
	Credential string
	Request    string
	Identity   string
	RefusedAt  time.Time
	Line       int
}

var (
	credentialID     = regexp.MustCompile(`for (installation|user) ID (\d+)`)
	bareInstallation = []byte("for installation.")
	requestID        = regexp.MustCompile(`request ID ([0-9A-F]{2,}(?::[0-9A-F]+){3,})|(?i:x-github-request-id):\s*([0-9A-Fa-f]{2,}(?::[0-9A-Fa-f]+){3,})`)
	jsonMessage      = regexp.MustCompile(`"message":\s*"((?:[^"\\]|\\.)*)"`)
	quotedLine       = regexp.MustCompile(`^[+-]`)
	processQuote     = regexp.MustCompile(`^\[\d+\] [+-]`)
	goTestLine       = regexp.MustCompile(`^\s+\S+_test\.go:\d+: `)
	statusLine       = regexp.MustCompile(`^(?:< )?HTTP/[\d.]+ \d{3}\b`)
	headerLine       = regexp.MustCompile(`^(?:< )?(?i:x-ratelimit-[a-z]+|retry-after|x-github-request-id):\s*\S`)
	jsonMember       = regexp.MustCompile(`^\s*"(?:type|status|code|documentation_url)":`)
	ghStatus         = regexp.MustCompile(` \(HTTP \d{3}\)$`)
	ghHTTPError      = regexp.MustCompile(`(?:^|: )HTTP \d{3}: (.*) \(https?://[^)\s]*\)$`)
	graphQLPath      = regexp.MustCompile(` \([^()]*\)$`)
	marksNotKept     = regexp.MustCompile(`could not keep (?:the mark|GITHUB_RATE_REFUSAL)`)
	fullURL          = regexp.MustCompile(`https?://[^\s'"()<>]+`)
	jsonScalarLine   = regexp.MustCompile(`^(?:-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?|true|false|null),?$`)
	ghBareStatus     = regexp.MustCompile(`^gh: HTTP \d{3}$`)
	jsonBodyStart    = regexp.MustCompile(`^\{\s*(?:"|\}|$)`)
	jsonObject       = regexp.MustCompile(`\{\s*"`)

	ghPrefix        = []byte("gh: ")
	graphQLPrefix   = []byte("GraphQL: ")
	octokitPrefixes = [][]byte{[]byte("HttpError: "), []byte("RequestError [HttpError]: ")}
	relayPrefix     = []byte("GitHub API: ")
	annotations     = [][]byte{[]byte("##[error]"), []byte("##[warning]")}
	catWords        = []byte("cat: ")
	stepFailed      = []byte("##[error]Process completed with exit code ")
	markFile        = []byte("github-rate-refusals")
	byteOrderMark   = []byte("\uFEFF")
	runGroup        = []byte("##[group]Run ")
	endGroup        = []byte("##[endgroup]")
	shellLine       = []byte("shell: ")
	postCleanup     = []byte("Post job cleanup.")
	testOutput      = []byte("==================== Test output for ")
	testOutputEnd   = bytes.Repeat([]byte("="), 80)
)

// unittestTest is how Python unittest names a test in its report: the test's name, its dotted path,
// and a subtest's label.
const unittestTest = `[A-Za-z_]\w* \([A-Za-z_]\w*(?:\.[A-Za-z_]\w*)+\)(?: \[[^\]]*\])?`

// unittestLine is a line of Python unittest's report, after a test runner's process prefix and an
// indent: the verbose result line "NAME (DOTTED.PATH) [LABEL] ... RESULT", RESULT one of ok, FAIL,
// ERROR, skipped REASON, expected failure and unexpected success, and the head of a failure's
// report "FAIL: NAME (DOTTED.PATH) [LABEL]" or "ERROR: ...". A skip's REASON is Python's repr of
// it (unittest prints "skipped {reason!r}"): in single or double quotes, a backslash before a
// quote or a backslash in it, and nothing after its closing quote. It names a test, and its words
// are none of GitHub's. Only the whole shape is such a line, and only one that names no real
// installation holds no print for it (line).
var unittestLine = regexp.MustCompile(`^(?:\[\d+\] )? *(?:` + unittestTest +
	` \.\.\. (?:ok|FAIL|ERROR|skipped (?:'(?:[^'\\]|\\.)*'|"(?:[^"\\]|\\.)*")|expected failure|unexpected success)|(?:FAIL|ERROR): ` + unittestTest + `)$`)

const (
	scanBuffer  = 64 << 10
	headerLines = 20_000
	// joinLines is how many lines after the last of them a status line, a rate header or a JSON
	// member waits for the print of its answer.
	joinLines = 40
)

// form is the shape a print gives an answer's message, for telling a second print of one answer.
type form int

const (
	formNone form = iota
	formOctokit
	formGH
	formJSON
	formAnnotation
)

type print struct {
	line       int
	at         time.Time
	step       int
	atoms      evidence
	text       string
	credential string
	request    string
	form       form
	echo       string
	mark       *mark
	// file is a mark the mark step printed, not a copy.
	file bool
	// doc names the JSON body the print is a line of, one line or several; 0 is none.
	doc int
}

type joined uint8

const (
	byRequest joined = 1 << iota
	byMark
	byEcho
	byBody
)

type headerLine_ struct {
	line int
	at   time.Time
	text []byte
}

type scanner struct {
	prints []*print
	lost   string
	step   int
	// pending is the print a status line, a rate header or a JSON member opened, waiting for the
	// print of its answer; last is the line it was last added to. A status line's status stays with
	// its block, so its headers and its body are read on it (refused).
	pending *print
	last    int
	// doc is the JSON body the step's last line was in, while it is open; docs counts the bodies.
	doc  *document
	docs int
	// fold is gh's print of an answer (gh api's print of a GraphQL answer's errors, "gh: " and the
	// first error's message, then one message a line; or gh's line with its status and the rest of
	// its message), while its next line may follow; foldLine is its last line, and foldIn whether
	// it is among the prints yet.
	fold     *print
	foldLine int
	foldIn   bool
	// ended is the JSON body the step's last line ended with its closing bracket, judged (judge) at
	// the next line: that line's print is the body's.
	ended *document
}

// document is a JSON body the log prints on one line or over several: id names its prints, depth
// is how deep in it the end of its last line is, and test and real whether its lines name a test's
// installation and a real one (installations).
type document struct {
	id, depth  int
	test, real bool
}

func (s *scanner) lose(text []byte) {
	if s.lost == "" {
		s.lost = string(text)
	}
}

func (s *scanner) flush() {
	if p := s.pending; p != nil {
		s.pending = nil
		if _, ok := decide(p.atoms); ok {
			s.prints = append(s.prints, p)
		}
	}
}

func (s *scanner) newStep() {
	s.flush()
	s.endBodies()
	s.step++
	s.fold = nil
}

// line takes one line of a step's output, past its time.
func (s *scanner) line(n int, at time.Time, text []byte, inMarkStep bool) {
	s.judge(s.ended)
	s.ended = nil
	if s.pending != nil && n-s.last > joinLines {
		s.flush()
	}
	stripped := text
	for _, annotation := range annotations {
		stripped = bytes.TrimPrefix(stripped, annotation)
	}
	annotated := len(stripped) < len(text)
	if quotedLine.Match(stripped) || goTestLine.Match(stripped) {
		return
	}
	testID, realID := installations(stripped)
	if !realID && (processQuote.Match(stripped) || unittestLine.Match(stripped)) {
		return
	}
	body := bytes.TrimPrefix(stripped, relayPrefix)
	doc, top := 0, []string(nil)
	if testID && !realID {
		// A test's installation: a line in no JSON body holds no print, and a body is judged whole
		// where it ends (judge).
		if doc, top = s.document(body, testID, realID); doc == 0 {
			return
		}
	}
	if marksNotKept.Match(text) || inMarkStep && (bytes.HasPrefix(text, catWords) && bytes.Contains(text, markFile) || bytes.HasPrefix(text, stepFailed)) {
		s.lose(text)
	}
	if m, ok := parseMark(stripped); ok {
		if m.lost != "" {
			s.lose(text)
			return
		}
		m.quoted = atoms([]byte(m.words), lineOwn([]byte(m.words)))
		s.prints = append(s.prints, &print{line: n, at: at, step: s.step, text: string(stripped), credential: m.credential, request: m.request, mark: &m, file: inMarkStep})
		return
	}
	if doc == 0 {
		doc, top = s.document(body, testID, realID)
	}
	if s.continues(n, body, annotated || doc != 0) {
		return
	}
	// The answer's own message, where GitHub's documented messages that are no rate limit's count:
	// a JSON body's top-level "message"; else the line's (lineOwn).
	var own []byte
	if doc != 0 {
		own = []byte(strings.Join(top, "\n"))
	} else {
		own = lineOwn(body)
	}
	e := atoms(body, own)
	if statusLine.Match(body) || headerLine.Match(body) || jsonMember.Match(body) {
		if statusLine.Match(body) {
			s.flush()
		}
		if e != 0 {
			if s.pending == nil {
				s.pending = &print{line: n, at: at, step: s.step, text: string(body), credential: UnknownCredential}
			}
			s.pending.atoms |= e
		}
		if s.pending != nil {
			// The block's request ID, whichever of its lines names it (an x-github-request-id
			// header names no evidence of its own).
			if id := requestOf(body); id != "" && s.pending.request == "" {
				s.pending.request = id
			}
			if s.pending.doc == 0 {
				s.pending.doc = doc
			}
			s.last = n
		}
		return
	}
	p := &print{line: n, at: at, step: s.step, atoms: e, text: string(body), credential: credentialOf(body), request: requestOf(body), doc: doc}
	p.form, p.echo = formOf(body, annotated)
	if p.form == formJSON && len(top) > 0 {
		p.echo = top[0]
	}
	// The plain lines right after gh's line are more of its answer's print: gh api's errors after a
	// line with no status, or the rest of a message after one with it. A gh line whose own message
	// is one of the six documented messages folds nothing, so rule (A) takes away no refusal a
	// script prints after it.
	if !annotated && bytes.HasPrefix(body, ghPrefix) && e&permissionWords == 0 {
		s.fold, s.foldLine, s.foldIn = p, n, e != 0
	}
	if e == 0 {
		return
	}
	s.absorb(p)
	s.prints = append(s.prints, p)
}

// absorb gives a print the evidence its step printed before it that waits for it: a status line,
// headers and JSON members (the pending print), whose first line becomes the print's.
func (s *scanner) absorb(p *print) {
	q := s.pending
	if q == nil {
		return
	}
	s.pending = nil
	p.atoms |= q.atoms
	p.line, p.at = q.line, q.at
	if p.request == "" {
		p.request = q.request
	}
	if p.doc == 0 {
		p.doc = q.doc
	}
}

// ghEntries answers whether a line is gh api's print of an answer's errors, which has no message of
// its own: "gh: " and the first error's message with no "(HTTP nnn)" (cli/cli, pkg/cmd/api,
// parseErrorResponse); gh prints an answer's own message with its status, and an answer with
// neither as "gh: HTTP nnn".
func ghEntries(body []byte) bool {
	return bytes.HasPrefix(body, ghPrefix) && !ghStatus.Match(body) && !ghBareStatus.Match(body)
}

// lineOwn answers the own message of a line that is no JSON body's: none in gh's prints of a
// GraphQL answer's errors (gh api's "gh: " line with no HTTP status, gh's "GraphQL: " line), else
// the line with only the top-level message of a JSON object it quotes. A mark's words= are read by
// it too: they are gh's line of the answer.
func lineOwn(body []byte) []byte {
	if bytes.HasPrefix(body, graphQLPrefix) || ghEntries(body) {
		return nil
	}
	return ownOfLine(body)
}

// continues folds a line into gh's print of an answer where it is that print's next line in its
// step and a plain line: one more error's message of gh api's print of a GraphQL answer's errors,
// none of which is the answer's own, or more of the message gh printed with its status. other is a
// line that cannot be one (an annotation, a line of a JSON body). A folded line's URLs name no host
// of the request: gh's message is GitHub's, and a URL after it is the script's (nonGitHubHost). It
// answers whether it folded the line.
func (s *scanner) continues(n int, body []byte, other bool) bool {
	f := s.fold
	if f == nil {
		return false
	}
	if other || n != s.foldLine+1 || f.step != s.step || !plainLine(body) {
		s.fold = nil
		return false
	}
	s.foldLine = n
	f.text += "\n" + string(body)
	f.atoms |= atoms(body, nil) &^ nonGitHubHost
	if c := credentialOf(body); specificity(c) > specificity(f.credential) {
		f.credential = c
	}
	if f.request == "" {
		f.request = requestOf(body)
	}
	if !s.foldIn && f.atoms != 0 {
		s.absorb(f)
		s.prints = append(s.prints, f)
		s.foldIn = true
	}
	return true
}

// plainLine answers whether a line has no form of its own: not empty, no print form, status line,
// header, JSON member or JSON body.
func plainLine(body []byte) bool {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] == '{' {
		return false
	}
	if form, _ := formOf(body, false); form != formNone {
		return false
	}
	return !statusLine.Match(body) && !headerLine.Match(body) && !jsonMember.Match(body)
}

// inJSON answers whether a line, past its indent, can be a line of a pretty-printed JSON body: a
// member, a bracket, or a value of an array.
func inJSON(trimmed []byte) bool {
	return len(trimmed) > 0 && (strings.IndexByte(`"{}[]`, trimmed[0]) >= 0 || jsonScalarLine.Match(trimmed))
}

// document reads a line as part of a JSON body: one that starts with an object, or the next line
// of a body still open in the step. It answers the body's id, or 0 for a line of none, and the
// values of the body's top-level "message" members the line holds; the body keeps whether the line
// names a test's installation and a real one (testID, realID). A line that cannot be JSON closes an
// open body, which is judged (judge) before the line is read; a body that closes on its own line is
// judged at the next line.
func (s *scanner) document(body []byte, testID, realID bool) (int, []string) {
	trimmed := bytes.TrimLeft(body, " \t")
	if s.doc != nil && !inJSON(trimmed) {
		s.judge(s.doc)
		s.doc = nil
	}
	if s.doc == nil {
		if !jsonBodyStart.Match(trimmed) {
			return 0, nil
		}
		s.docs++
		s.doc = &document{id: s.docs}
	}
	d := s.doc
	d.test, d.real = d.test || testID, d.real || realID
	top, end := walkJSON(trimmed, &d.depth)
	if end >= 0 {
		s.doc, s.ended = nil, d
	}
	return d.id, top
}

// ownOfLine answers the own message of a line that is no JSON body of its own: its text outside
// each JSON object it quotes, with each object's top-level "message"; never an object's other
// members, such as a GraphQL answer's data or errors, nor an errors array the line quotes. An object
// that does not close on the line runs to its end.
func ownOfLine(text []byte) []byte {
	var own []byte
	for {
		at := jsonObject.FindIndex(text)
		if at == nil {
			return withoutErrorEntries(append(own, text...))
		}
		own = append(own, text[:at[0]]...)
		depth := 0
		top, end := walkJSON(text[at[0]:], &depth)
		for _, message := range top {
			own = append(append(own, '\n'), message...)
		}
		own = append(own, '\n')
		if end < 0 {
			return withoutErrorEntries(own)
		}
		text = text[at[0]+end:]
	}
}

// walkJSON reads b as JSON that starts depth brackets deep, to b's end or to the bracket that
// closes the outermost. It answers the values of the "message" members one deep, and the index past
// that bracket, or -1 where b ends first.
func walkJSON(b []byte, depth *int) ([]string, int) {
	var top []string
	key, value := "", false // the last key one deep, and whether its ':' came
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '"':
			end := closingQuote(b, i)
			if *depth == 1 {
				text := jsonText(b[i:end])
				if value {
					if key == "message" {
						top = append(top, text)
					}
					key, value = "", false
				} else {
					key = text
				}
			}
			i = end - 1
		case ':':
			value = *depth == 1 && key != ""
		case ',':
			if *depth == 1 {
				key, value = "", false
			}
		case '{', '[':
			*depth++
			value = false
		case '}', ']':
			*depth--
			if *depth <= 0 {
				return top, i + 1
			}
		}
	}
	return top, -1
}

// closingQuote answers the index just past the JSON string that starts at b[i], or len(b) where it
// does not close on the line.
func closingQuote(b []byte, i int) int {
	for j := i + 1; j < len(b); j++ {
		switch b[j] {
		case '\\':
			j++
		case '"':
			return j + 1
		}
	}
	return len(b)
}

// jsonText answers a JSON string's text, or its bytes between the quotes where it does not decode.
func jsonText(quoted []byte) string {
	var text string
	if json.Unmarshal(quoted, &text) == nil {
		return text
	}
	return strings.Trim(string(quoted), `"`)
}

// formOf answers the form of a print and the message a second print of its answer repeats.
func formOf(text []byte, annotated bool) (form, string) {
	message := text
	for _, prefix := range octokitPrefixes {
		message = bytes.TrimPrefix(message, prefix)
	}
	octokit := len(message) < len(text)
	switch {
	case annotated:
		_, echo := formOf(text, false)
		if echo == "" {
			echo = string(text)
		}
		return formAnnotation, echo
	case octokit:
		return formOctokit, string(message)
	case bytes.HasPrefix(text, ghPrefix):
		return formGH, string(ghStatus.ReplaceAll(bytes.TrimPrefix(text, ghPrefix), nil))
	case bytes.HasPrefix(text, graphQLPrefix):
		return formGH, string(graphQLPath.ReplaceAll(bytes.TrimPrefix(text, graphQLPrefix), nil))
	}
	if m := ghHTTPError.FindSubmatch(text); m != nil {
		return formGH, string(m[1])
	}
	if m := jsonMessage.FindSubmatch(text); m != nil {
		return formJSON, string(m[1])
	}
	return formNone, ""
}

func requestOf(text []byte) string {
	if id := requestID.FindSubmatch(text); id != nil {
		return strings.ToUpper(string(id[1]) + string(id[2]))
	}
	return ""
}

func credentialOf(line []byte) string {
	if id := credentialID.FindSubmatch(line); id != nil {
		return string(id[1]) + ":" + string(id[2])
	}
	if bytes.Contains(line, bareInstallation) {
		return "installation"
	}
	return UnknownCredential
}

// realInstallation is the smallest installation ID the reader takes for a real one. The GitHub App
// installations whose refusals job logs print have nine-digit IDs (161692015, 170684165, 177587497,
// 177587978); a test's fixture names 1, 7 or 12345.
const realInstallation = 1_000_000

// installationID is an installation ID in each form a line names one, in any case: GitHub's
// "installation ID 7", installation_id=7, JSON's "installation_id": 7, installation:7. Its second
// group is " of M" after the number: "installation 2 of 3" counts installations and names none. The
// Python copy of the rule reads the same pattern, ASCII and case-insensitive.
var installationID = regexp.MustCompile(`(?i)\binstallation(?:[ _-]id)?["']?\s*[:=]?\s*["']?([1-9]\d*)\b( of \d+\b)?`)

// installations answers whether a line names, in any form (installationID), an installation whose
// ID is below realInstallation, a test's value (theorem-labs/machcsl-linux-task's job
// 163520312835, line 2243, a test's diff of its fake git error, names installation ID 7), and
// whether it names one at or above it, a real one. A line that names a test's installation and no
// real one holds no refusal; a line that names a real one too is read as any other line. A user ID
// is no installation, and a small one counts.
func installations(line []byte) (testID, realID bool) {
	for _, id := range installationID.FindAllSubmatch(line, -1) {
		if len(id[2]) > 0 {
			continue
		}
		if n, err := strconv.Atoi(string(id[1])); err == nil && n < realInstallation {
			testID = true
		} else {
			realID = true
		}
	}
	return testID, realID
}

// judge takes away a JSON body that has ended where it names a test's installation on any of its
// lines and a real one on none: a body is one answer, here a test's fixture. It takes its prints
// and the block of its lines that waits for a print (gh's indented "type": "RATE_LIMITED" member,
// a REST body's "status" member). A body that names a real installation on any line is read as any
// other, wherever the test's ID stands in it. It runs before a line after the body is read, so no
// print after the body takes the waiting block and is taken away with it.
func (s *scanner) judge(d *document) {
	if d == nil || !d.test || d.real {
		return
	}
	s.prints = slices.DeleteFunc(s.prints, func(p *print) bool { return p.doc == d.id })
	if s.pending != nil && s.pending.doc == d.id {
		s.pending = nil
	}
}

// endBodies judges the body the last line ended and the body still open, where a step or the log
// ends.
func (s *scanner) endBodies() {
	s.judge(s.ended)
	s.judge(s.doc)
	s.ended, s.doc = nil, nil
}

// specificity orders credentials: a mark's or a named id, then an installation with no id, then
// none.
func specificity(credential string) int {
	switch credential {
	case UnknownCredential, "":
		return 0
	case "installation":
		return 1
	}
	return 2
}

func afterStamp(line []byte) ([]byte, time.Time) {
	line = bytes.TrimPrefix(line, byteOrderMark)
	if len(line) < 21 || line[4] != '-' || line[10] != 'T' {
		return line, time.Time{}
	}
	end := bytes.IndexByte(line, ' ')
	if end <= 0 || line[end-1] != 'Z' {
		return line, time.Time{}
	}
	at, err := time.Parse(time.RFC3339Nano, string(line[:end]))
	if err != nil {
		return line, time.Time{}
	}
	return line[end+1:], at.UTC()
}

// Scan reads log to its end and answers its records in the order of their first prints. A line
// longer than 64 KiB is judged by its first 64 KiB. It answers the records of what it read with any
// error of the read, or, where it read the log whole and the log shows the job lost marks, with
// ErrMarksLost.
func Scan(log io.Reader) ([]Record, error) {
	s := &scanner{}
	var header []headerLine_
	inHeader, headerShell, inTestOutput, inMarkStep := false, false, false, false
	closeHeader := func(ended bool) {
		if !ended || !headerShell {
			for _, h := range header {
				s.line(h.line, h.at, h.text, inMarkStep)
			}
		}
		inHeader, header = false, header[:0]
	}
	read := bufio.NewReaderSize(log, scanBuffer)
	var err error
	for n := 1; ; n++ {
		var part []byte
		var more bool
		part, more, err = read.ReadLine()
		if err != nil {
			break
		}
		raw, at := afterStamp(part)
		text := bytes.TrimRight(raw, " \t\r")
		switch {
		case inTestOutput:
			inTestOutput = !bytes.Equal(text, testOutputEnd)
		case bytes.HasPrefix(text, testOutput):
			if inHeader {
				closeHeader(false)
			}
			inTestOutput = true
		case bytes.HasPrefix(text, runGroup):
			if inHeader {
				closeHeader(false)
			}
			s.newStep()
			inMarkStep = bytes.Contains(text, markFile)
			inHeader, headerShell = true, false
			header = append(header, headerLine_{n, at, slices.Clone(text)})
		case inHeader:
			header = append(header, headerLine_{n, at, slices.Clone(text)})
			headerShell = headerShell || bytes.HasPrefix(text, shellLine)
			if ended := bytes.HasPrefix(text, endGroup); ended || len(header) >= headerLines {
				closeHeader(ended)
			}
		default:
			if bytes.Equal(text, postCleanup) {
				// The runner's cleanup of the job's actions follows the last step.
				s.newStep()
				inMarkStep = false
			}
			s.line(n, at, text, inMarkStep)
		}
		for more && err == nil {
			_, more, err = read.ReadLine()
		}
		if err != nil {
			break
		}
	}
	if inHeader {
		closeHeader(false)
	}
	s.flush()
	s.endBodies()
	records := s.records()
	if errors.Is(err, io.EOF) {
		err = nil
		if s.lost != "" {
			err = fmt.Errorf("%w: %s", ErrMarksLost, s.lost)
		}
	}
	return records, err
}

// records groups the prints of each answer and decides each group once. A group holds at most one
// request ID: no join puts together two prints, or two groups, that name different IDs.
func (s *scanner) records() []Record {
	parent := make([]int, len(s.prints))
	how := make([]joined, len(s.prints))
	forms := make([]uint8, len(s.prints))
	ids := make([]string, len(s.prints))
	for i, p := range s.prints {
		parent[i] = i
		forms[i] = 1 << p.form
		ids[i] = p.request
	}
	var find func(int) int
	find = func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	// apart is whether the groups of a and b name two different request IDs.
	apart := func(a, b int) bool {
		a, b = find(a), find(b)
		return ids[a] != "" && ids[b] != "" && ids[a] != ids[b]
	}
	union := func(a, b int, by joined) bool {
		a, b = find(a), find(b)
		if a == b {
			how[a] |= by
			return true
		}
		if apart(a, b) {
			return false
		}
		if b < a {
			a, b = b, a
		}
		parent[b] = a
		how[a] |= how[b] | by
		forms[a] |= forms[b]
		if ids[a] == "" {
			ids[a] = ids[b]
		}
		return true
	}

	// The same request ID anywhere in the log.
	byID := map[string]int{}
	for i, p := range s.prints {
		if p.request == "" {
			continue
		}
		if first, ok := byID[p.request]; ok {
			union(first, i, byRequest)
		} else {
			byID[p.request] = i
		}
	}
	// The prints of one JSON body, on one line or over several: one answer's.
	firstOfBody := map[int]int{}
	for i, p := range s.prints {
		if p.doc == 0 {
			continue
		}
		if first, ok := firstOfBody[p.doc]; ok {
			union(first, i, byBody)
		} else {
			firstOfBody[p.doc] = i
		}
	}
	// A copy and the file mark of the same line, the i-th with the i-th.
	copies := map[string][]int{}
	for i, p := range s.prints {
		if p.mark != nil && !p.file {
			copies[p.mark.text] = append(copies[p.mark.text], i)
		}
	}
	for i, p := range s.prints {
		if p.mark != nil && p.file {
			if waiting := copies[p.mark.text]; len(waiting) > 0 {
				union(waiting[0], i, byMark)
				copies[p.mark.text] = waiting[1:]
			}
		}
	}
	// A mark's words and the print that holds them: a copy's nearest in its step, a file mark with
	// no copy the first in the log; never a print whose request ID differs from the mark's.
	taken := make([]bool, len(s.prints))
	holds := func(i, j int, words string) bool {
		q := s.prints[j]
		return q.mark == nil && !taken[j] && strings.Contains(q.text, words) && !apart(i, j)
	}
	for i, p := range s.prints {
		if p.mark == nil || p.file || p.mark.words == "" {
			continue
		}
		best := -1
		for j, q := range s.prints {
			if q.step != p.step || !holds(i, j, p.mark.words) {
				continue
			}
			if best < 0 || abs(q.line-p.line) < abs(s.prints[best].line-p.line) ||
				abs(q.line-p.line) == abs(s.prints[best].line-p.line) && q.line > p.line {
				best = j
			}
		}
		if best >= 0 {
			taken[best] = true
			union(i, best, byMark)
		}
	}
	for i, p := range s.prints {
		if p.mark == nil || !p.file || p.mark.words == "" || s.groupHasCopy(find, i) {
			continue
		}
		for j := range s.prints {
			if holds(i, j, p.mark.words) {
				taken[j] = true
				union(i, j, byMark)
				break
			}
		}
	}
	// Within a step, a print that repeats the message of a print of another form.
	type echoKey struct {
		step int
		echo string
	}
	seen := map[echoKey][]int{}
	for i, p := range s.prints {
		if p.form == formNone || p.echo == "" {
			continue
		}
		key := echoKey{p.step, p.echo}
		for _, j := range seen[key] {
			if r := find(j); r != find(i) && s.prints[j].form != p.form && forms[r]&(1<<p.form) == 0 && union(i, j, byEcho) {
				break
			}
		}
		seen[key] = append(seen[key], i)
	}
	// A refusal a script prints twice in its step: two prints of no form and no request ID, on lines
	// one after the other, that differ, name the same GitHub URL and refusal status, and whose own
	// evidence decides one class (sameClass). Two lines alike, or apart, may be two refusals (a loop
	// that asks again): they stay two. Two lines of two classes are two answers of one URL, never a
	// reprint: a read GitHub refused for a permission and the fallback read of another credential it
	// refused for a limit print one status, and joining them decided both by the permission rule and
	// gave no record at all (POLL's red team on 7c40dc78, section 4 item 1).
	atLine := map[int]int{}
	for i, p := range s.prints {
		if p.mark == nil && p.form == formNone && p.request == "" {
			atLine[p.line] = i
		}
	}
	for i, q := range s.prints {
		j, ok := atLine[q.line-1]
		if !ok || q.mark != nil || q.form != formNone || q.request != "" {
			continue
		}
		if p := s.prints[j]; p.step == q.step && p.text != q.text && reprints(p, q) && sameClass(p, q) {
			union(j, i, byEcho)
		}
	}

	members := map[int][]int{}
	var roots []int
	for i := range s.prints {
		r := find(i)
		if _, ok := members[r]; !ok {
			roots = append(roots, r)
		}
		members[r] = append(members[r], i)
	}
	var records []Record
	for _, r := range roots {
		if record, ok := s.decideGroup(members[r], how[r]); ok {
			records = append(records, record)
		}
	}
	slices.SortStableFunc(records, func(a, b Record) int { return a.Line - b.Line })
	for _, r := range roots {
		hasFile := slices.ContainsFunc(members[r], func(i int) bool { return s.prints[i].file })
		for _, i := range members[r] {
			if p := s.prints[i]; p.mark != nil && !p.file && !hasFile {
				s.lose([]byte(p.text))
			}
		}
	}
	return records
}

// reprints answers whether two prints name the same GitHub URL and the same refusal status.
func reprints(p, q *print) bool {
	status := p.atoms & (status403 | status429)
	at := gitHubURL(p.text)
	return status != 0 && status == q.atoms&(status403|status429) && at != "" && at == gitHubURL(q.text)
}

// sameClass answers whether two prints' own evidence decides one class: decide(), the rule a
// group's record is decided by (decideGroup), over each print alone, "" where it decides no
// refusal. A join by adjacency is of one answer printed twice, which no rule tells apart from two
// answers by their words; two prints that decide two classes are two answers, and each is decided
// on its own. It is no rule of the joins that name an answer (one request ID, a mark and its own
// print, one message in two forms): those hold the prints of one answer, whose evidence is read
// whole, and a status line, a header and a body of one answer each decide a class of their own.
func sameClass(p, q *print) bool {
	first, _ := decide(p.atoms)
	second, _ := decide(q.atoms)
	return first == second
}

// gitHubURL answers the first URL on GitHub's hosts a text names, less the punctuation after it, or
// "".
func gitHubURL(text string) string {
	for _, u := range fullURL.FindAllString(text, -1) {
		u = strings.TrimRight(u, ".,:;")
		if host := urlHost.FindStringSubmatch(u); host != nil && gitHubHost(host[1]) {
			return u
		}
	}
	return ""
}

func (s *scanner) groupHasCopy(find func(int) int, i int) bool {
	root := find(i)
	for j, p := range s.prints {
		if p.mark != nil && !p.file && find(j) == root {
			return true
		}
	}
	return false
}

// decideGroup answers the record of one answer's prints, or false where they decide no refusal.
// Rule (A) comes before any mark's class: where GitHub's prints of the answer, or the words= a mark
// quotes of it, show one of GitHub's six documented messages that are no rate limit's as the
// answer's own message and no 429, the answer is no refusal, whatever class a mark names.
func (s *scanner) decideGroup(group []int, how joined) (Record, bool) {
	var e, quoted evidence
	var markClass string
	hasMark, identified := false, false
	record := Record{Credential: UnknownCredential, Line: s.prints[group[0]].line}
	markCredential := ""
	for _, i := range group {
		p := s.prints[i]
		if record.RefusedAt.IsZero() {
			record.RefusedAt = p.at
		}
		if record.Request == "" {
			record.Request = p.request
		}
		if p.mark == nil {
			e |= p.atoms
			if specificity(p.credential) > specificity(record.Credential) {
				record.Credential = p.credential
			}
			continue
		}
		hasMark = true
		quoted |= p.mark.quoted
		identified = identified || p.mark.identified()
		if markCredential == "" && p.mark.credential != UnknownCredential {
			markCredential = p.mark.credential
		}
		if known := p.mark.class != "" && p.mark.class != Unclassified; known && (markClass == "" || p.file) {
			markClass = p.mark.class
		}
	}
	if markCredential != "" {
		record.Credential = markCredential
	}
	if excluded(e | quoted) {
		return Record{}, false
	}
	class, ok := markClass, markClass != ""
	if !ok {
		class, ok = decide(e)
	}
	if !ok && hasMark {
		class, ok = Unclassified, true
	}
	if !ok {
		return Record{}, false
	}
	record.Class = class
	switch {
	case record.Request != "":
		// Told by GitHub's request ID, whether one print names it or several share it.
		record.Identity = IdentityRequest
	case hasMark && identified:
		record.Identity = IdentityMark
	case hasMark:
		record.Identity = IdentityNone
	case how&byEcho != 0:
		record.Identity = IdentityEcho
	default:
		record.Identity = IdentityLine
	}
	return record, true
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
