// Package joblogrefusals reads, once, the log of each workflow job the CI lane owes a read
// (cievents.JobLogOwedHandler), and writes one github_job_log_refusal line for each class of
// GitHub rate refusal the log holds. A refusal of an Actions job's token, or of an App token a job
// mints, reaches no Dispatch reading of GitHub's headers: the job's log is the one place it is
// written.
//
// The classes are the refusals a done check of GitHub's budgets counts: a primary refusal
// ("API rate limit exceeded for ..."), a secondary one ("exceeded a secondary rate limit",
// "triggered an abuse detection mechanism"), a GraphQL one (RATE_LIMITED, "API rate limit already
// exceeded for ..."), and a refusal of git's or curl's HTTP transport ("returned error: 429").
// A script that met a refusal and carried on writes a line of its own, "github-rate-refusal
// class=<class> credential=<credential>", which counts as a refusal of that class, and runs the
// step cievents.RefusalMarkStep, so its passing job is read too.
//
// The header GitHub prints before a run step's output, a group that opens "##[group]Run ", holds
// the step's script and ends with its "shell: " line and "##[endgroup]". Its lines are skipped: a
// script that looks for these words names them without meeting a refusal. A group of a script's
// own output that opens "##[group]Run " holds no "shell: " line, and its lines count.
package joblogrefusals

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"regexp"
	"slices"
)

// The classes of a refusal.
const (
	Primary   = "primary"
	Secondary = "secondary"
	GraphQL   = "graphql"
	Git       = "git"
)

// UnknownCredential is the credential of a refusal whose line names none.
const UnknownCredential = "unknown"

// Finding is one class of refusal in a log: how many lines of the log hold it, and the credential
// the first line that names one names ("installation:<id>", "user:<id>", "installation" where GitHub
// named an installation and no id, as it does for an Actions job's token), else UnknownCredential.
type Finding struct {
	Class      string
	Credential string
	Lines      int
}

var (
	markLine       = regexp.MustCompile(`github-rate-refusal class=(primary|secondary|graphql|git)(?: credential=(\S+))?`)
	graphQLLimited = regexp.MustCompile(`\bRATE_LIMITED\b`)
	credentialID   = regexp.MustCompile(`for (installation|user) ID (\d+)`)

	secondaryPhrases = [][]byte{[]byte("exceeded a secondary rate limit"), []byte("triggered an abuse detection mechanism"), []byte("SecondaryRateLimit")}
	graphQLPhrase    = []byte("API rate limit already exceeded for ")
	primaryPhrase    = []byte("API rate limit exceeded for ")
	gitPhrase        = []byte("returned error: 429")
	bareInstallation = []byte("for installation.")

	byteOrderMark = []byte("\uFEFF")
	runGroup      = []byte("##[group]Run ")
	endGroup      = []byte("##[endgroup]")
	shellLine     = []byte("shell: ")
	classOrder    = []string{Primary, Secondary, GraphQL, Git}
	headerLines   = 20_000
)

// Classify answers the class of the refusal line holds, and the credential it names, or false where
// it holds none.
func Classify(line []byte) (class, credential string, ok bool) {
	if mark := markLine.FindSubmatch(line); mark != nil {
		credential = UnknownCredential
		if len(mark[2]) > 0 {
			credential = string(mark[2])
		}
		return string(mark[1]), credential, true
	}
	switch {
	case slices.ContainsFunc(secondaryPhrases, func(phrase []byte) bool { return bytes.Contains(line, phrase) }):
		class = Secondary
	case bytes.Contains(line, graphQLPhrase) || graphQLLimited.Match(line):
		class = GraphQL
	case bytes.Contains(line, primaryPhrase):
		class = Primary
	case bytes.Contains(line, gitPhrase):
		class = Git
	default:
		return "", "", false
	}
	return class, credentialOf(line), true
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

// afterStamp is line past the byte-order mark and the time GitHub writes before each line of a log
// ("2026-12-20T21:49:45.1507657Z "), where it has them.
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

// scanBuffer bounds the part of one line Scan holds at once; a longer line is read in parts that
// overlap by phraseOverlap bytes, so no phrase is cut in two.
const (
	scanBuffer    = 64 << 10
	phraseOverlap = 256
)

type hit struct{ class, credential string }

type tally map[string]*Finding

func (t tally) add(h hit) {
	f := t[h.class]
	if f == nil {
		f = &Finding{Class: h.class, Credential: UnknownCredential}
		t[h.class] = f
	}
	f.Lines++
	if f.Credential == UnknownCredential {
		f.Credential = h.credential
	}
}

// Scan reads log to its end and answers its findings, one a class, in the order of Primary,
// Secondary, GraphQL and Git. It answers the findings of what it read with any error of the read.
func Scan(log io.Reader) ([]Finding, error) {
	found := tally{}
	var header []hit
	inHeader, headerShell, headerRead := false, false, 0
	read := bufio.NewReaderSize(log, scanBuffer)
	var carried, lineStart []byte
	var line hit
	var err error
	for {
		var part []byte
		var more bool
		part, more, err = read.ReadLine()
		if err != nil {
			break
		}
		continued := carried != nil
		if continued {
			part = append(carried, part...)
		} else {
			lineStart = append(lineStart[:0], part[:min(len(part), 64)]...)
			text := afterStamp(lineStart)
			switch {
			case bytes.HasPrefix(text, runGroup):
				inHeader, headerShell, headerRead, header = true, false, 0, header[:0]
			case inHeader && bytes.HasPrefix(text, shellLine):
				headerShell = true
			}
		}
		if line.class == "" {
			if class, credential, ok := Classify(part); ok {
				line = hit{class, credential}
			}
		}
		if more {
			carried = append(make([]byte, 0, phraseOverlap), part[max(0, len(part)-phraseOverlap):]...)
			continue
		}
		carried = nil
		ended := inHeader && bytes.HasPrefix(afterStamp(lineStart), endGroup)
		if inHeader && line.class != "" {
			header = append(header, line)
		} else if line.class != "" {
			found.add(line)
		}
		line = hit{}
		if inHeader {
			headerRead++
		}
		if ended || inHeader && headerRead >= headerLines {
			if !ended || !headerShell {
				for _, h := range header {
					found.add(h)
				}
			}
			inHeader, header = false, header[:0]
		}
	}
	if inHeader && !headerShell {
		for _, h := range header {
			found.add(h)
		}
	}
	findings := make([]Finding, 0, len(found))
	for _, class := range classOrder {
		if f := found[class]; f != nil {
			findings = append(findings, *f)
		}
	}
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return findings, err
}
