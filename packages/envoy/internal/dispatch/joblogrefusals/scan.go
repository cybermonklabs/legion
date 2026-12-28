// Package joblogrefusals reads, once, the log of each workflow job the CI lane owes a read
// (cievents.JobLogOwedHandler), and writes one github_job_log_refusal line for each GitHub rate
// refusal the log holds. A refusal of an Actions job's token, or of an App token a job
// mints, reaches no Dispatch reading of GitHub's headers: the job's log is the one place it is
// written.
//
// A line counts only in the shape a client prints GitHub's answer, after the time GitHub writes
// before it, any "##[error]" or "##[warning]", and "GitHub API: ", which a deployment's
// check-affirmation.sh puts before gh's words: gh's "gh: <message> (HTTP 403)" (or 429) under
// `gh api` and "HTTP 403: <message> (https://api.github.com/<path>)" under its other commands,
// GraphQL's "GraphQL: <message>", or under `gh api graphql` "gh: <message>" with no status,
// Octokit's "HttpError: <message>" or "RequestError [HttpError]: <message>", git's "error: ",
// "fatal: " or "warning: ", or GraphQL's JSON error. GitHub's sentence also counts anywhere in a
// line that holds the request ID GitHub's answer gives it, whatever a script put before it, at the
// start of an annotation, where a JavaScript action prints an error's message alone, and on the
// line before actions/checkout's "Waiting N seconds before trying again", where its retry helper
// prints a failed call's message alone. A test or a fixture that names the same words in another
// shape counts nothing, and neither does a shell's trace ("+ "), a line of a diff ("+" or "-") or
// a line go test prints for a test.
//
// The classes are those of the done check of GitHub's budgets, and a log holds no headers, so the
// words decide them: primary (the limit's sentence, "API rate limit exceeded" or GraphQL's "API
// rate limit already exceeded"), secondary ("exceeded a secondary rate limit", "triggered an abuse
// detection mechanism", "SecondaryRateLimit"), git_transport (git's own words for an HTTP 429 from
// github.com; curl's words count only with a github.com URL), and unclassified, a refusal whose
// words name no limit: a 429 with no words of one ("Too Many Requests"), Octokit's or an action's
// "Too Many Requests", and a GraphQL error of the type RATE_LIMITED with no words of a limit
// within a few lines; the census reads that credential's hour as unknown. "API rate limit" alone
// is no refusal.
//
// A script that met a refusal and carried on writes a whole line of its own, "github-rate-refusal
// class=<class> credential=<credential>", with " request=<id>" after it where the answer named its
// request ID, to $RUNNER_TEMP/github-rate-refusals, and the job's last step,
// cievents.RefusalMarkStep, prints that file, so its passing job is read too; a mark line counts
// only in the output of a step whose "##[group]Run " line names that file. A line there that is a
// mark of a class this reader does not know counts unclassified. The script prints the same mark
// where it met the refusal, beside GitHub's words for it, which the reader would count too: in a
// log whose mark step ran, that copy takes the place of GitHub's words for the same request, or,
// where it names none, of one line of its class in its own step, so one refused answer counts
// once, under the mark's class and credential.
//
// One refused answer counts once however often it is printed. Lines that name the same request ID
// count once in the whole log, and a mark that names it takes their place. Within a step, an
// action's second print of an answer, the annotation of the message an error printed before it
// (create-github-app-token's "HttpError: <message>", then "##[error]<message>"), or gh's message
// of the GraphQL answer whose JSON it printed, takes no count of its own.
//
// Where the log shows the job lost marks, Scan answers ErrMarksLost with what it found: the mark
// step's cat found no marks file, the mark step failed, or a script printed that it could not keep
// a mark ("could not keep the mark" or "could not keep GITHUB_RATE_REFUSAL").
//
// Two kinds of section are skipped. The header GitHub prints before a run step's output, a group
// that opens "##[group]Run ", holds the step's script and ends with its "shell: " line and
// "##[endgroup]": a script that looks for these words names them without meeting a refusal. A
// group of a script's own output that opens "##[group]Run " holds no "shell: " line, and its lines
// count. Bazel's output of a failed test, from "==================== Test output for " to the
// line of 80 "=" that ends it, holds what the test printed, fixtures among it.
package joblogrefusals

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The classes of a refusal. Unclassified is a refusal whose words name no limit, which leaves that
// credential's hour unknown.
const (
	Primary      = "primary"
	Secondary    = "secondary"
	GitTransport = "git_transport"
	Unclassified = "unclassified"
)

// ErrMarksLost is the error Scan answers, with the findings of the log, where the log shows that
// marks of the job's scripts were lost: its refusals are known only as far as the log names them.
var ErrMarksLost = errors.New("the job lost refusal marks its scripts wrote")

// UnknownCredential is the credential of a refusal whose line names none.
const UnknownCredential = "unknown"

// Finding is the refusals of one class and credential in a log: how many there are, one a refused
// answer. The credential is what the line names ("installation:<id>", "user:<id>", "installation"
// where GitHub named an installation and no id, as it does for an Actions job's token, or a mark's
// credential), else UnknownCredential.
type Finding struct {
	Class      string
	Credential string
	Lines      int
}

var (
	markLine     = regexp.MustCompile(`^github-rate-refusal class=(primary|secondary|git_transport|unclassified)(?: credential=(\S+))?(?: request=(\S+))?$`)
	markLike     = regexp.MustCompile(`^github-rate-refusal class=\S*(?: credential=(\S+))?`)
	credentialID = regexp.MustCompile(`for (installation|user) ID (\d+)`)
	graphQLType  = regexp.MustCompile(`"type":\s*"RATE_LIMITED"`)
	jsonMessage  = regexp.MustCompile(`"message":\s*"((?:[^"\\]|\\.)*)"`)

	gitRefusalMessage = regexp.MustCompile(`The requested URL returned error: 429\b|RPC failed; HTTP 429\b|rate limited, waiting \d+ seconds before retry|rate limited by '[^']*', please try again`)
	gitRefusedURL     = regexp.MustCompile(`(?:unable to access|rate limited by) '([^']*)'`)
	gitOwnRefusal     = regexp.MustCompile(`RPC failed; HTTP 429\b|rate limited, waiting \d+ seconds before retry`)
	quotedLine        = regexp.MustCompile(`^[+-]`)
	goTestLine        = regexp.MustCompile(`^\s+\S+_test\.go:\d+: `)

	ghPrefix        = []byte("gh: ")
	octokitPrefixes = [][]byte{[]byte("HttpError: "), []byte("RequestError [HttpError]: ")}
	relayPrefix     = []byte("GitHub API: ")
	restStatus      = regexp.MustCompile(` \(HTTP (?:403|429)\)$`)
	tooMany         = []byte(" (HTTP 429)")
	ghHTTPError     = regexp.MustCompile(`(?:^|: )HTTP (403|429): (.*) \(https://api\.github\.com(/[^)\s]*)\)$`)
	requestID       = regexp.MustCompile(`request ID ([0-9A-F]{2,}(?::[0-9A-F]+){3,})`)
	gitPrefixes     = [][]byte{[]byte("error: "), []byte("fatal: "), []byte("warning: ")}
	graphQLPrefix   = []byte("GraphQL: ")
	annotations     = [][]byte{[]byte("##[error]"), []byte("##[warning]")}
	secondaryWords  = [][]byte{[]byte("exceeded a secondary rate limit"), []byte("triggered an abuse detection mechanism"), []byte("SecondaryRateLimit")}
	limitSentence   = regexp.MustCompile(`API rate limit (?:already )?exceeded`)
	sentences       = regexp.MustCompile(`^(?:API rate limit (?:already )?exceeded for |You have exceeded a secondary rate limit|You have triggered an abuse detection mechanism)`)
	tooManyRequests = []byte("Too Many Requests")
	rateLimitedType = []byte("RATE_LIMITED")
	retryWait       = regexp.MustCompile(`^Waiting \d+ seconds before trying again$`)
	marksNotKept    = regexp.MustCompile(`could not keep (?:the mark|GITHUB_RATE_REFUSAL)`)
	catWords        = []byte("cat: ")
	stepFailed      = []byte("##[error]Process completed with exit code ")

	bareInstallation     = []byte("for installation.")
	graphQLResponseError = []byte("GraphqlResponseError")
	graphQLLines         = 8
	markFile             = []byte("github-rate-refusals")

	byteOrderMark = []byte("\uFEFF")
	runGroup      = []byte("##[group]Run ")
	endGroup      = []byte("##[endgroup]")
	shellLine     = []byte("shell: ")
	postCleanup   = []byte("Post job cleanup.")
	testOutput    = []byte("==================== Test output for ")
	testOutputEnd = bytes.Repeat([]byte("="), 80)
	classOrder    = []string{Primary, Secondary, GitTransport, Unclassified}
	headerLines   = 20_000
)

// Classify answers the class of the refusal a log line holds, and the credential it names, or
// false where it holds none. The line may carry the time GitHub writes before each line of a log.
func Classify(line []byte) (class, credential string, ok bool) {
	h, ok := classifyLine(bytes.TrimRight(afterStamp(line), " \t\r"))
	return h.class, h.credential, ok
}

// form is the print of an answer a line is, for pairing two prints of one answer in a step.
type form int

const (
	// formNone pairs with nothing: a line each answer prints once.
	formNone form = iota
	formOctokit
	formGH
	formJSON
	formAnnotation
)

// pairedForms is the order in which a print looks for an earlier print of another form.
var pairedForms = []form{formOctokit, formGH, formJSON, formAnnotation}

type hitKind int

const (
	plainHit hitKind = iota
	// copyHit is a mark outside the mark step: the copy a script prints where it met the refusal.
	copyHit
	markHit
)

type hit struct {
	class, credential string
	// request is the ID of GitHub's answer the line names: its request ID, or a mark's request=.
	request string
	kind    hitKind
	form    form
	// echo is the message a second print of the answer repeats.
	echo string
}

// classifyLine classifies text, a log line past its time: a mark line, as a copy, or a line in a
// shape a client prints GitHub's answer in.
func classifyLine(text []byte) (hit, bool) {
	if mark := markLine.FindSubmatch(text); mark != nil {
		return hit{class: string(mark[1]), credential: orUnknown(mark[2]), request: string(mark[3]), kind: copyHit}, true
	}
	stripped := withoutAnnotation(text)
	annotated := len(stripped) < len(text)
	text = bytes.TrimPrefix(stripped, relayPrefix)
	class, f := answerClass(text, annotated)
	if class == "" {
		return hit{}, false
	}
	h := hit{class: class, credential: credentialOf(text), request: requestOf(text), form: f}
	if annotated {
		h.form = formAnnotation
	}
	if h.form != formNone {
		h.echo = echoOf(text)
	}
	return h, true
}

// answerClass answers the class of the refusal text holds where text is in a shape a client prints
// GitHub's answer in, else "", and the print it is. GitHub's sentence counts wherever it stands in
// a line that holds its request ID, which only GitHub's own answer carries, or at the start of an
// annotation (annotated), where a JavaScript action prints an error's message alone.
func answerClass(text []byte, annotated bool) (string, form) {
	secondary := slices.ContainsFunc(secondaryWords, func(words []byte) bool { return bytes.Contains(text, words) })
	switch {
	case bytes.HasPrefix(text, graphQLPrefix):
		switch {
		case secondary:
			return Secondary, formNone
		case limitSentence.Match(text):
			return Primary, formNone
		case bytes.Contains(text, rateLimitedType):
			return Unclassified, formNone
		}
	case bytes.HasPrefix(text, ghPrefix):
		return restClass(text, secondary, bytes.HasSuffix(text, tooMany)), formGH
	case slices.ContainsFunc(octokitPrefixes, func(prefix []byte) bool { return bytes.HasPrefix(text, prefix) }):
		if bytes.Equal(withoutOctokit(text), tooManyRequests) {
			return Unclassified, formOctokit
		}
		return restClass(text, secondary, false), formOctokit
	default:
		if answer := ghHTTPError.FindSubmatch(text); answer != nil {
			return restClass(answer[2], secondary, string(answer[1]) == "429"), formGH
		}
		if slices.ContainsFunc(gitPrefixes, func(prefix []byte) bool { return bytes.HasPrefix(text, prefix) }) && gitTransportRefusal(text) {
			return GitTransport, formNone
		}
		if requestID.Match(text) || annotated && sentences.Match(text) {
			return restClass(text, secondary, false), formNone
		}
		if annotated && bytes.Equal(text, tooManyRequests) {
			return Unclassified, formNone
		}
	}
	return "", formNone
}

// restClass answers the class of the refusal in message, GitHub's message in an answer, by its
// words, and of a 429 (tooMany) whose words name no limit: unclassified.
func restClass(message []byte, secondary, tooMany bool) string {
	switch {
	case secondary:
		return Secondary
	case limitSentence.Match(message):
		return Primary
	case tooMany:
		return Unclassified
	}
	return ""
}

func withoutAnnotation(text []byte) []byte {
	for _, annotation := range annotations {
		text = bytes.TrimPrefix(text, annotation)
	}
	return text
}

func withoutOctokit(text []byte) []byte {
	for _, prefix := range octokitPrefixes {
		text = bytes.TrimPrefix(text, prefix)
	}
	return text
}

// echoOf answers the message of an answer's print, as its other print repeats it: without the
// client's name before it or gh's status after it.
func echoOf(text []byte) string {
	text = bytes.TrimPrefix(withoutOctokit(text), ghPrefix)
	return string(restStatus.ReplaceAll(text, nil))
}

func requestOf(text []byte) string {
	if id := requestID.FindSubmatch(text); id != nil {
		return string(id[1])
	}
	return ""
}

func orUnknown(credential []byte) string {
	if len(credential) == 0 {
		return UnknownCredential
	}
	return string(credential)
}

// gitTransportRefusal answers whether message is git's own refusal of an HTTP 429 from GitHub: the
// URL it names is on github.com, or it names none and is git's "RPC failed; HTTP 429" or its retry
// wording. curl's "The requested URL returned error: 429" with no URL may come from any host, and
// counts only with a github.com URL.
func gitTransportRefusal(message []byte) bool {
	if !gitRefusalMessage.Match(message) {
		return false
	}
	named := gitRefusedURL.FindSubmatch(message)
	if named == nil {
		return gitOwnRefusal.Match(message)
	}
	parsed, err := url.Parse(string(named[1]))
	return err == nil && strings.EqualFold(parsed.Hostname(), "github.com")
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

func afterStamp(line []byte) []byte {
	line = bytes.TrimPrefix(line, byteOrderMark)
	if len(line) < 21 || line[4] != '-' || line[10] != 'T' {
		return line
	}
	if end := bytes.IndexByte(line, ' '); end > 0 && line[end-1] == 'Z' {
		return line[end+1:]
	}
	return line
}

const scanBuffer = 64 << 10

type findingKey struct{ class, credential string }

type tally struct {
	found map[findingKey]*Finding
	order []findingKey
}

func (t *tally) add(h hit, n int) {
	key := findingKey{h.class, h.credential}
	f := t.found[key]
	if f == nil {
		f = &Finding{Class: h.class, Credential: h.credential}
		t.found[key] = f
		t.order = append(t.order, key)
	}
	f.Lines += n
}

// entry is a line of GitHub's words for an answer, and whether it counts now.
type entry struct {
	h       hit
	counted bool
}

// answer is what the log holds of the answer of one request ID: GitHub's words for it, a copy of
// its mark, and its mark in the mark step.
type answer struct {
	words          *entry
	copied, marked bool
}

// step is what pairing needs of one step's output: the lines each class counted (a copy that names
// no request takes the line before it that no copy took yet, else the next one), the copies
// waiting for a line, and the prints of an answer no second print paired yet.
type step struct {
	counted  map[string][]*entry
	copies   map[string]int
	unpaired map[string]map[form]int
}

func (s *step) reset() {
	s.counted, s.copies, s.unpaired = map[string][]*entry{}, map[string]int{}, map[string]map[form]int{}
}

type scanner struct {
	found       tally
	at          step
	taken       []*entry
	answers     map[string]*answer
	markStepRan bool
	lost        string
	// window is the lines left in which a line with the words of a limit counts as GraphQL's
	// refusal, and typed whether a RATE_LIMITED type opened it and no line of it counted yet.
	window int
	typed  bool
}

func (s *scanner) answer(id string) *answer {
	a := s.answers[id]
	if a == nil {
		a = &answer{}
		s.answers[id] = a
	}
	return a
}

func (s *scanner) uncount(e *entry) {
	e.counted = false
	s.found.add(e.h, -1)
}

// add counts h, or pairs it with what it is another print or a mark of.
func (s *scanner) add(h hit) {
	switch h.kind {
	case markHit:
		if h.request != "" {
			a := s.answer(h.request)
			if a.marked {
				return
			}
			a.marked = true
			if a.words != nil && a.words.counted {
				s.uncount(a.words)
			}
		}
		s.found.add(h, 1)
	case copyHit:
		if h.request == "" {
			s.copy(h)
			return
		}
		a := s.answer(h.request)
		if a.copied {
			return
		}
		a.copied = true
		if a.words != nil && a.words.counted {
			s.uncount(a.words)
			s.taken = append(s.taken, a.words)
		}
	default:
		var a *answer
		if h.request != "" {
			if a = s.answer(h.request); a.words != nil || a.marked {
				return
			}
		}
		if s.echoed(h) {
			return
		}
		e := &entry{h: h}
		if a != nil {
			a.words = e
			if a.copied {
				s.taken = append(s.taken, e)
				return
			}
		}
		if s.at.copies[h.class] > 0 {
			s.at.copies[h.class]--
			s.taken = append(s.taken, e)
			return
		}
		e.counted = true
		s.found.add(h, 1)
		s.at.counted[h.class] = append(s.at.counted[h.class], e)
	}
}

// copy pairs a copy of a mark that names no request with the last line of its class its step
// counted, else with the next one.
func (s *scanner) copy(h hit) {
	lines := s.at.counted[h.class]
	for len(lines) > 0 {
		e := lines[len(lines)-1]
		lines = lines[:len(lines)-1]
		if e.counted {
			s.at.counted[h.class] = lines
			s.uncount(e)
			s.taken = append(s.taken, e)
			return
		}
	}
	s.at.counted[h.class] = lines
	s.at.copies[h.class]++
}

// echoed answers whether h is the second print of an answer an earlier line of its step printed in
// another form; where it is not, h waits for its own second print.
func (s *scanner) echoed(h hit) bool {
	if h.form == formNone {
		return false
	}
	forms := s.at.unpaired[h.echo]
	for _, f := range pairedForms {
		if f != h.form && forms[f] > 0 {
			forms[f]--
			return true
		}
	}
	if forms == nil {
		forms = map[form]int{}
		s.at.unpaired[h.echo] = forms
	}
	forms[h.form]++
	return false
}

// expire closes GraphQL's window, and answers the unclassified refusal of a RATE_LIMITED type
// none of whose lines counted.
func (s *scanner) expire() (hit, bool) {
	typed := s.typed
	s.window, s.typed = 0, false
	return hit{class: Unclassified, credential: UnknownCredential}, typed
}

// tick takes a line of GraphQL's window that counted nothing.
func (s *scanner) tick() (hit, bool) {
	if s.window == 0 {
		return hit{}, false
	}
	if s.window--; s.window == 0 {
		return s.expire()
	}
	return hit{}, false
}

// classify classifies text, a log line past its time, where a mark line counts only in the output
// of the step that prints $RUNNER_TEMP/github-rate-refusals (inMarkStep): a script prints its own
// marks into that file, and a test that prints a mark elsewhere met no refusal. A shell's trace of
// a command ("+ "), a line of a diff ("+" or "-") and a line go test prints for a test
// ("    x_test.go:12: ") quote what a script, a file or a test holds, and count nothing. A
// "GraphQL: " error, a line that names GraphQL's RATE_LIMITED type, or Octokit's
// GraphqlResponseError, with no words of a limit, opens a window of graphQLLines lines in which a
// line with them counts as GraphQL's refusal: gh prints GraphQL's errors as indented JSON, the type
// and the message on lines of their own, and Octokit prints the message on the line after the
// error's name. A REST answer's line, whose own status names it, keeps its class there.
func (s *scanner) classify(text []byte, inMarkStep bool) (hit, bool) {
	if h, ok := classifyLine(text); ok && h.kind == copyHit {
		if inMarkStep {
			h.kind = markHit
		}
		return h, true
	}
	if like := markLike.FindSubmatch(text); like != nil && inMarkStep {
		return hit{class: Unclassified, credential: orUnknown(like[1]), kind: markHit}, true
	}
	stripped := withoutAnnotation(text)
	if quotedLine.Match(stripped) || goTestLine.Match(stripped) {
		return s.tick()
	}
	typed := graphQLType.Match(stripped)
	opens := typed || bytes.HasPrefix(stripped, graphQLResponseError) || bytes.HasPrefix(stripped, graphQLPrefix)
	h, ok := classifyLine(text)
	if !ok && (opens || s.window > 0) && !restStatus.Match(stripped) && !ghHTTPError.Match(stripped) {
		secondary := slices.ContainsFunc(secondaryWords, func(words []byte) bool { return bytes.Contains(stripped, words) })
		switch {
		case secondary:
			h, ok = hit{class: Secondary, credential: credentialOf(stripped)}, true
		case limitSentence.Match(stripped):
			h, ok = hit{class: Primary, credential: credentialOf(stripped)}, true
		}
		if message := jsonMessage.FindSubmatch(stripped); ok && message != nil {
			h.form, h.echo = formJSON, string(message[1])
		}
	}
	switch {
	case ok:
		s.window, s.typed = 0, false
		return h, true
	case opens:
		s.window, s.typed = graphQLLines, s.typed || typed
		return hit{}, false
	}
	return s.tick()
}

// Record is one refused answer a log holds (red skeleton: the findings of scanFindings, one record
// a line, with no identity, request or time).
type Record struct {
	Class      string
	Credential string
	Request    string
	Identity   string
	RefusedAt  time.Time
	Line       int
}

// Scan answers the records of log (red skeleton over scanFindings).
func Scan(log io.Reader) ([]Record, error) {
	findings, err := scanFindings(log)
	var records []Record
	for _, f := range findings {
		for range f.Lines {
			records = append(records, Record{Class: f.Class, Credential: f.Credential})
		}
	}
	return records, err
}

// scanFindings reads log to its end and answers its findings, one a class and credential, in the
// order of Primary, Secondary, GitTransport and Unclassified, and within a class in the order each
// credential first counted. A line longer than 64 KiB is judged by its first 64 KiB. It answers the
// findings of what it read with any error of the read, or, where it read the log whole and the log
// shows the job lost marks, with ErrMarksLost.
func scanFindings(log io.Reader) ([]Finding, error) {
	s := &scanner{found: tally{found: map[findingKey]*Finding{}}, answers: map[string]*answer{}}
	s.at.reset()
	var header []hit
	var headerLost string
	var previous []byte
	inHeader, headerShell, headerRead, inTestOutput, inMarkStep := false, false, 0, false, false
	read := bufio.NewReaderSize(log, scanBuffer)
	var err error
	for {
		var part []byte
		var more bool
		part, more, err = read.ReadLine()
		if err != nil {
			break
		}
		text := bytes.TrimRight(afterStamp(part), " \t\r")
		var lines []hit
		counted := false
		switch {
		case inTestOutput:
			inTestOutput = !bytes.Equal(text, testOutputEnd)
		case bytes.HasPrefix(text, testOutput):
			inTestOutput = true
		default:
			if bytes.HasPrefix(text, runGroup) {
				if h, ok := s.expire(); ok {
					s.add(h)
				}
				inHeader, headerShell, headerRead, header, headerLost = true, false, 0, header[:0], ""
				inMarkStep = bytes.Contains(text, markFile)
				s.markStepRan = s.markStepRan || inMarkStep
				s.at.reset()
				previous = previous[:0]
			} else if inHeader && bytes.HasPrefix(text, shellLine) {
				headerShell = true
			} else if bytes.Equal(text, postCleanup) {
				// The runner's cleanup of the job's actions follows the last step.
				inMarkStep = false
			}
			if h, ok := s.classify(text, inMarkStep && !inHeader); ok {
				lines, counted = append(lines, h), true
			}
			stripped := withoutAnnotation(text)
			quoted := quotedLine.Match(stripped) || goTestLine.Match(stripped)
			switch {
			case quoted:
			case marksNotKept.Match(text) && inHeader:
				headerLost = string(text)
			case marksNotKept.Match(text),
				inMarkStep && !inHeader && (bytes.HasPrefix(text, catWords) && bytes.Contains(text, markFile) || bytes.HasPrefix(text, stepFailed)):
				if s.lost == "" {
					s.lost = string(text)
				}
			}
			// actions/checkout's retry helper prints a failed call's message alone before it waits.
			if !inHeader && retryWait.Match(text) && len(previous) > 0 {
				if h, ok := classifyLine(append([]byte("##[error]"), previous...)); ok {
					h.form, h.echo = formNone, ""
					lines = append(lines, h)
				}
			}
			previous = previous[:0]
			if !inHeader && !counted && !quoted {
				previous = append(previous, text...)
			}
		}
		ended := inHeader && bytes.HasPrefix(text, endGroup)
		for more && err == nil {
			_, more, err = read.ReadLine()
		}
		for _, line := range lines {
			if inHeader {
				header = append(header, line)
			} else {
				s.add(line)
			}
		}
		if inHeader {
			headerRead++
		}
		if ended || inHeader && headerRead >= headerLines {
			if !ended || !headerShell {
				for _, h := range header {
					s.add(h)
				}
				if headerLost != "" && s.lost == "" {
					s.lost = headerLost
				}
			}
			inHeader, header, headerLost = false, header[:0], ""
		}
		if err != nil {
			break
		}
	}
	if inHeader && !headerShell {
		for _, h := range header {
			s.add(h)
		}
		if headerLost != "" && s.lost == "" {
			s.lost = headerLost
		}
	}
	if h, ok := s.expire(); ok {
		s.add(h)
	}
	if !s.markStepRan {
		for _, e := range s.taken {
			if !e.counted {
				e.counted = true
				s.found.add(e.h, 1)
			}
		}
	}
	var findings []Finding
	for _, class := range classOrder {
		for _, key := range s.found.order {
			if f := s.found.found[key]; key.class == class && f.Lines > 0 {
				findings = append(findings, *f)
			}
		}
	}
	if errors.Is(err, io.EOF) {
		err = nil
		if s.lost != "" {
			err = fmt.Errorf("%w: %s", ErrMarksLost, s.lost)
		}
	}
	return findings, err
}
