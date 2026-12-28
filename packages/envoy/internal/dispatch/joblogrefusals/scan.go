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
// line that holds the request ID GitHub's answer gives it, whatever a script put before it, and at
// the start of an annotation, where a JavaScript action prints an error's message alone. A test
// or a fixture that names the same words in another shape counts nothing, and neither does a
// shell's trace ("+ "), a line of a diff ("+" or "-") or a line go test prints for a test. The
// classes are those of the done check of GitHub's budgets: primary ("API rate limit exceeded for
// ..."), secondary ("exceeded a secondary rate limit", "triggered an abuse detection mechanism",
// "SecondaryRateLimit", or a 429 that names no limit), graphql (a GraphQL error, gh's error of a
// GraphQL answer or of the GraphQL endpoint naming the rate limit, "API rate limit already
// exceeded for ...", or the words of the limit within a few lines after a "GraphQL: " error,
// "type": "RATE_LIMITED" or Octokit's GraphqlResponseError), and git_transport (git's own words
// for an HTTP 429 from github.com; curl's words count only with a github.com URL). A script that
// met a refusal and carried on writes a whole line of its own, "github-rate-refusal
// class=<class> credential=<credential>", to $RUNNER_TEMP/github-rate-refusals, and the job's
// last step, cievents.RefusalMarkStep, prints that file, so its passing job is read too; a mark
// line counts only in the output of a step whose "##[group]Run " line names that file. A mark
// may also name the class unclassified: a 403 or 429 the script could not classify, its body cut
// or absent with no remaining 0 and no Retry-After, which the census reads as that credential's
// hour unknown; only a mark names it. The script prints the same mark where it met the refusal,
// beside GitHub's words for it, which the reader would count too: in a log whose mark step ran,
// that copy takes the place of one line of its class in its own step, so one refused answer
// counts once, under the mark's credential.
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
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// The classes of a refusal. Unclassified is a mark's only: a 403 or 429 its script could not
// classify, which leaves that credential's hour unknown.
const (
	Primary      = "primary"
	Secondary    = "secondary"
	GraphQL      = "graphql"
	GitTransport = "git_transport"
	Unclassified = "unclassified"
)

// ErrMarksLost is the error Scan answers where the log shows that marks of the job's scripts were lost.
var ErrMarksLost = errors.New("the job lost refusal marks its scripts wrote")

// UnknownCredential is the credential of a refusal whose line names none.
const UnknownCredential = "unknown"

// Finding is the refusals of one class and credential in a log: how many there are, one a line
// that holds one. The credential is what the line names ("installation:<id>", "user:<id>",
// "installation" where GitHub named an installation and no id, as it does for an Actions job's
// token, or a mark's credential), else UnknownCredential.
type Finding struct {
	Class      string
	Credential string
	Lines      int
}

var (
	markLine     = regexp.MustCompile(`^github-rate-refusal class=(primary|secondary|graphql|git_transport|unclassified)(?: credential=(\S+))?$`)
	credentialID = regexp.MustCompile(`for (installation|user) ID (\d+)`)
	graphQLType  = regexp.MustCompile(`"type":\s*"RATE_LIMITED"`)

	gitRefusalMessage = regexp.MustCompile(`The requested URL returned error: 429\b|RPC failed; HTTP 429\b|rate limited, waiting \d+ seconds before retry|rate limited by '[^']*', please try again`)
	gitRefusedURL     = regexp.MustCompile(`(?:unable to access|rate limited by) '([^']*)'`)
	gitOwnRefusal     = regexp.MustCompile(`RPC failed; HTTP 429\b|rate limited, waiting \d+ seconds before retry`)
	quotedLine        = regexp.MustCompile(`^[+-]`)
	goTestLine        = regexp.MustCompile(`^\s+\S+_test\.go:\d+: `)

	ghPrefix         = []byte("gh: ")
	octokitPrefixes  = [][]byte{[]byte("HttpError: "), []byte("RequestError [HttpError]: ")}
	relayPrefix      = []byte("GitHub API: ")
	restStatus       = regexp.MustCompile(` \(HTTP (?:403|429)\)$`)
	tooMany          = []byte(" (HTTP 429)")
	ghHTTPError      = regexp.MustCompile(`(?:^|: )HTTP (403|429): (.*) \(https://api\.github\.com(/[^)\s]*)\)$`)
	requestID        = regexp.MustCompile(`request ID [0-9A-F]{2,}(?::[0-9A-F]+){3,}`)
	gitPrefixes      = [][]byte{[]byte("error: "), []byte("fatal: "), []byte("warning: ")}
	graphQLPrefix    = []byte("GraphQL: ")
	graphQLEndpoint  = []byte("/graphql")
	annotations      = [][]byte{[]byte("##[error]"), []byte("##[warning]")}
	secondaryWords   = [][]byte{[]byte("exceeded a secondary rate limit"), []byte("triggered an abuse detection mechanism"), []byte("SecondaryRateLimit")}
	graphQLPhrase    = []byte("API rate limit already exceeded for ")
	primaryPhrase    = []byte("API rate limit exceeded for ")
	sentences        = [][]byte{primaryPhrase, graphQLPhrase, []byte("You have exceeded a secondary rate limit"), []byte("You have triggered an abuse detection mechanism")}
	limitWords       = []byte("API rate limit")
	rateLimitedType  = []byte("RATE_LIMITED")
	bareInstallation = []byte("for installation.")

	graphQLResponseError = []byte("GraphqlResponseError")
	graphQLLines         = 8
	markFile             = []byte("github-rate-refusals")

	byteOrderMark = []byte("\uFEFF")
	runGroup      = []byte("##[group]Run ")
	endGroup      = []byte("##[endgroup]")
	shellLine     = []byte("shell: ")
	testOutput    = []byte("==================== Test output for ")
	testOutputEnd = bytes.Repeat([]byte("="), 80)
	classOrder    = []string{Primary, Secondary, GraphQL, GitTransport, Unclassified}
	headerLines   = 20_000
)

// Classify answers the class of the refusal a log line holds, and the credential it names, or
// false where it holds none. The line may carry the time GitHub writes before each line of a log.
func Classify(line []byte) (class, credential string, ok bool) {
	text := bytes.TrimRight(afterStamp(line), " \t\r")
	if mark := markLine.FindSubmatch(text); mark != nil {
		credential = UnknownCredential
		if len(mark[2]) > 0 {
			credential = string(mark[2])
		}
		return string(mark[1]), credential, true
	}
	stripped := withoutAnnotation(text)
	annotated := len(stripped) < len(text)
	text = bytes.TrimPrefix(stripped, relayPrefix)
	if class = answerClass(text, annotated); class == "" {
		return "", "", false
	}
	return class, credentialOf(text), true
}

// answerClass answers the class of the refusal text holds where text is in a shape a client prints
// GitHub's answer in, else "". gh prints a REST answer's error with its status after it and the
// errors of a GraphQL answer with none, so a gh line that names the limit with no status is
// GraphQL's. GitHub's sentence counts wherever it stands in a line that holds its request ID, which
// only GitHub's own answer carries, or at the start of an annotation (annotated), where a
// JavaScript action prints an error's message alone.
func answerClass(text []byte, annotated bool) string {
	secondary := slices.ContainsFunc(secondaryWords, func(words []byte) bool { return bytes.Contains(text, words) })
	switch {
	case bytes.HasPrefix(text, graphQLPrefix), bytes.HasPrefix(text, ghPrefix) && !restStatus.Match(text):
		switch {
		case secondary:
			return Secondary
		case bytes.Contains(text, limitWords), bytes.HasPrefix(text, graphQLPrefix) && bytes.Contains(text, rateLimitedType):
			return GraphQL
		}
	case bytes.HasPrefix(text, ghPrefix):
		return restClass(text, secondary, false, bytes.HasSuffix(text, tooMany))
	case slices.ContainsFunc(octokitPrefixes, func(prefix []byte) bool { return bytes.HasPrefix(text, prefix) }):
		return restClass(text, secondary, false, false)
	default:
		if answer := ghHTTPError.FindSubmatch(text); answer != nil {
			return restClass(answer[2], secondary, bytes.Equal(answer[3], graphQLEndpoint), string(answer[1]) == "429")
		}
		if slices.ContainsFunc(gitPrefixes, func(prefix []byte) bool { return bytes.HasPrefix(text, prefix) }) && gitTransportRefusal(text) {
			return GitTransport
		}
		if requestID.Match(text) || annotated && slices.ContainsFunc(sentences, func(sentence []byte) bool { return bytes.HasPrefix(text, sentence) }) {
			return restClass(text, secondary, false, false)
		}
	}
	return ""
}

// restClass answers the class of the refusal in message, GitHub's message in a REST answer, of the
// GraphQL endpoint where graphQL, and of a 429 where tooMany: GitHub answers a secondary limit
// with a 429 that may name none.
func restClass(message []byte, secondary, graphQL, tooMany bool) string {
	switch {
	case secondary:
		return Secondary
	case graphQL && bytes.Contains(message, limitWords), bytes.Contains(message, graphQLPhrase):
		return GraphQL
	case bytes.Contains(message, primaryPhrase):
		return Primary
	case tooMany:
		return Secondary
	}
	return ""
}

func withoutAnnotation(text []byte) []byte {
	for _, annotation := range annotations {
		text = bytes.TrimPrefix(text, annotation)
	}
	return text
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

type hit struct {
	class, credential string
	// copied: a mark line outside the mark step, the copy a script prints where it met the refusal.
	copied bool
}

type tally struct {
	found map[hit]*Finding
	order []hit
}

func (t *tally) add(h hit, n int) {
	h.copied = false
	f := t.found[h]
	if f == nil {
		f = &Finding{Class: h.class, Credential: h.credential}
		t.found[h] = f
		t.order = append(t.order, h)
	}
	f.Lines += n
}

// step pairs, within one step's output, each copy of a mark with one line of its class: the line
// before it that no copy took yet, else the next one. The lines a copy took are kept in taken, to
// count again where no mark step ran.
type step struct {
	counted map[string][]hit
	copies  map[string]int
	taken   []hit
}

func (s *step) reset() {
	s.counted, s.copies = map[string][]hit{}, map[string]int{}
}

func (s *step) line(t *tally, h hit) {
	switch {
	case !h.copied && s.copies[h.class] > 0:
		s.copies[h.class]--
		s.taken = append(s.taken, h)
	case !h.copied:
		t.add(h, 1)
		s.counted[h.class] = append(s.counted[h.class], h)
	case len(s.counted[h.class]) > 0:
		last := len(s.counted[h.class]) - 1
		took := s.counted[h.class][last]
		s.counted[h.class] = s.counted[h.class][:last]
		t.add(took, -1)
		s.taken = append(s.taken, took)
	default:
		s.copies[h.class]++
	}
}

// classifyIn classifies text, a log line past its time, where a mark line counts only in the output
// of the step that prints $RUNNER_TEMP/github-rate-refusals (inMarkStep): a script prints its own
// marks into that file, and a test that prints a mark elsewhere met no refusal. A shell's trace of
// a command ("+ "), a line of a diff ("+" or "-") and a line go test prints for a test
// ("    x_test.go:12: ") quote what a script, a file or a test holds, and count nothing. A
// "GraphQL: " error, a line that names GraphQL's RATE_LIMITED type, or Octokit's
// GraphqlResponseError, with no words of the limit, opens a window of graphQLLines lines in which
// the line that holds them counts as a GraphQL refusal: gh prints GraphQL's errors as indented
// JSON, the type and the message on lines of their own, and Octokit prints the message on the line
// after the error's name. A REST answer's line, whose own status names it, keeps its class there.
// It answers the window left.
func classifyIn(text []byte, inMarkStep bool, window int) (hit, int) {
	if markLine.Match(text) {
		class, credential, _ := Classify(text)
		return hit{class, credential, !inMarkStep}, window
	}
	stripped := withoutAnnotation(text)
	if quotedLine.Match(stripped) || goTestLine.Match(stripped) {
		return hit{}, max(window-1, 0)
	}
	opens := graphQLType.Match(stripped) || bytes.HasPrefix(stripped, graphQLResponseError) || bytes.HasPrefix(stripped, graphQLPrefix)
	class, credential, ok := Classify(text)
	rest := restStatus.Match(stripped) || ghHTTPError.Match(stripped)
	if (opens || window > 0) && !rest && bytes.Contains(stripped, limitWords) && class != Secondary {
		return hit{class: GraphQL, credential: credentialOf(stripped)}, 0
	}
	if ok {
		return hit{class: class, credential: credential}, 0
	}
	if opens {
		return hit{}, graphQLLines
	}
	return hit{}, max(window-1, 0)
}

// Scan reads log to its end and answers its findings, one a class and credential, in the order of
// Primary, Secondary, GraphQL, GitTransport and Unclassified, and within a class in the order each
// credential first counted. A line longer than 64 KiB is judged by its first 64 KiB. It answers
// the findings of what it read with any error of the read.
func Scan(log io.Reader) ([]Finding, error) {
	found := &tally{found: map[hit]*Finding{}}
	var at step
	at.reset()
	var header []hit
	inHeader, headerShell, headerRead, inTestOutput, inMarkStep, markStepRan, graphQLWindow := false, false, 0, false, false, false, 0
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
		var line hit
		switch {
		case inTestOutput:
			inTestOutput = !bytes.Equal(text, testOutputEnd)
		case bytes.HasPrefix(text, testOutput):
			inTestOutput = true
		default:
			if bytes.HasPrefix(text, runGroup) {
				inHeader, headerShell, headerRead, header = true, false, 0, header[:0]
				inMarkStep = bytes.Contains(text, markFile)
				markStepRan = markStepRan || inMarkStep
				at.reset()
			} else if inHeader && bytes.HasPrefix(text, shellLine) {
				headerShell = true
			}
			line, graphQLWindow = classifyIn(text, inMarkStep && !inHeader, graphQLWindow)
		}
		ended := inHeader && bytes.HasPrefix(text, endGroup)
		for more && err == nil {
			_, more, err = read.ReadLine()
		}
		switch {
		case line.class == "":
		case inHeader:
			header = append(header, line)
		default:
			at.line(found, line)
		}
		if inHeader {
			headerRead++
		}
		if ended || inHeader && headerRead >= headerLines {
			if !ended || !headerShell {
				for _, h := range header {
					at.line(found, h)
				}
			}
			inHeader, header = false, header[:0]
		}
		if err != nil {
			break
		}
	}
	if inHeader && !headerShell {
		for _, h := range header {
			at.line(found, h)
		}
	}
	if !markStepRan {
		for _, h := range at.taken {
			found.add(h, 1)
		}
	}
	var findings []Finding
	for _, class := range classOrder {
		for _, h := range found.order {
			if f := found.found[h]; h.class == class && f.Lines > 0 {
				findings = append(findings, *f)
			}
		}
	}
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return findings, err
}
