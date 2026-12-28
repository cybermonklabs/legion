// Package joblogrefusals reads, once, the log of each workflow job the CI lane owes a read
// (cievents.JobLogOwedHandler), and writes one github_job_log_refusal line for each GitHub rate
// refusal the log holds. A refusal of an Actions job's token, or of an App token a job mints,
// reaches no Dispatch reading of GitHub's headers: the job's log is the one place it is written.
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
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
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
	goTestLine       = regexp.MustCompile(`^\s+\S+_test\.go:\d+: `)
	statusLine       = regexp.MustCompile(`^(?:< )?HTTP/[\d.]+ \d{3}\b`)
	headerLine       = regexp.MustCompile(`^(?:< )?(?i:x-ratelimit-[a-z]+|retry-after|x-github-request-id):\s*\S`)
	jsonMember       = regexp.MustCompile(`^\s*"(?:type|status|code|documentation_url)":`)
	ghStatus         = regexp.MustCompile(` \(HTTP \d{3}\)$`)
	ghHTTPError      = regexp.MustCompile(`(?:^|: )HTTP \d{3}: (.*) \(https?://[^)\s]*\)$`)
	graphQLPath      = regexp.MustCompile(` \([^()]*\)$`)
	marksNotKept     = regexp.MustCompile(`could not keep (?:the mark|GITHUB_RATE_REFUSAL)`)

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
}

type joined uint8

const (
	byRequest joined = 1 << iota
	byMark
	byEcho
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
	// print of its answer; last is the line it was last added to. response is the status of the
	// answer whose status line came last in the step: a header after a status other than 403 or
	// 429 is a header of no refusal.
	pending  *print
	last     int
	response evidence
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
	s.step++
	s.response = 0
}

// line takes one line of a step's output, past its time.
func (s *scanner) line(n int, at time.Time, text []byte, inMarkStep bool) {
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
	if marksNotKept.Match(text) || inMarkStep && (bytes.HasPrefix(text, catWords) && bytes.Contains(text, markFile) || bytes.HasPrefix(text, stepFailed)) {
		s.lose(text)
	}
	if m, ok := parseMark(stripped); ok {
		if m.lost != "" {
			s.lose(text)
			return
		}
		s.prints = append(s.prints, &print{line: n, at: at, step: s.step, text: string(stripped), credential: m.credential, request: m.request, mark: &m, file: inMarkStep})
		return
	}
	body := bytes.TrimPrefix(stripped, relayPrefix)
	e := atoms(body)
	if statusLine.Match(body) || headerLine.Match(body) || jsonMember.Match(body) {
		if statusLine.Match(body) {
			s.flush()
			s.response = e & (status403 | status429 | statusOther)
		}
		if s.response == statusOther {
			e = 0
		}
		e &^= statusOther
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
			s.last = n
		}
		return
	}
	if e == 0 {
		return
	}
	p := &print{line: n, at: at, step: s.step, atoms: e, text: string(body), credential: credentialOf(body), request: requestOf(body)}
	p.form, p.echo = formOf(body, annotated)
	if q := s.pending; q != nil {
		s.pending = nil
		p.atoms |= q.atoms
		p.line, p.at = q.line, q.at
		if p.request == "" {
			p.request = q.request
		}
	}
	s.prints = append(s.prints, p)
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
func (s *scanner) decideGroup(group []int, how joined) (Record, bool) {
	var e evidence
	var markClass string
	hasMark, identified, raw := false, false, false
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
			raw = true
			e |= p.atoms
			if specificity(p.credential) > specificity(record.Credential) {
				record.Credential = p.credential
			}
			continue
		}
		hasMark = true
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
	_ = raw
	return record, true
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
