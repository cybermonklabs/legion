package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/programfile"
)

//go:embed pinned/ci-reading-v18.py
var ciReadingV18 []byte

//go:embed pinned/ci-reading-v23.py
var ciReadingV23 []byte

//go:embed reading-clock.py
var readingClock []byte

// readingPins are the canonical CI readings this provider runs, each over one window. Each is a
// copy of its Dispatch version made by one transform, readingCopy, in two parts: each Dispatch
// citation reads as a neutral marker, every other issue key of this deployment's projects reads
// ACME-<n>, and nothing else changes. readingOriginals holds the hash of the version each copy
// came from.
var readingPins = map[string]readerPin{
	"ci-reading-v18": {Profile: "ci-reading-v18", Version: "18", Filename: "ci-reading.py", SHA256: "61d01c60ac2436ebbc1ffe73a3465ceb5fc60ea32522b563529a8929d054ae3b", Source: "ci-reading.py@18, its citations as markers and its keys as ACME-<n>"},
	"ci-reading-v23": {Profile: "ci-reading-v23", Version: "23", Filename: "ci-reading.py", SHA256: "296131373b7e83ca2ef18e95bf4635049b99bc2ad26b09f253f778e42ea4c2d6", Source: "ci-reading.py@23, its citations as markers and its keys as ACME-<n>"},
}

var readingOriginals = map[string]string{
	"ci-reading-v18": "d44a0e8e17d4aa443c112013744253fd5d1236f73be04951705db959010262d5",
	"ci-reading-v23": "172515a541f9d06235275bf624fd7989c357b8fcdd21f716e781f01e1fb0577d",
}

var readingSources = map[string][]byte{"ci-reading-v18": ciReadingV18, "ci-reading-v23": ciReadingV23}

func isReadingProfile(profile string) bool {
	_, ok := readingPins[profile]
	return ok
}

// readingInput is a reading's window, in one of the two merge-relative forms the consumers'
// checks name, and for version 23 the reduced train lines the private adapter wrote.
type readingInput struct {
	End        string     `json:"end,omitempty"`
	Days       int        `json:"days,omitempty"`
	Start      string     `json:"start,omitempty"`
	Merges     int        `json:"merges,omitempty"`
	TrainLines *boundFile `json:"train_lines,omitempty"`
}

// boundFile is a file of this repository at the manifest's commit, bound by its digest and length.
type boundFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

// readingTime is the window time the readings print: UTC seconds.
var readingTime = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$`)

// readingArguments is the reader's own window argv; every other option keeps the reader's default.
func (w *readingInput) arguments() []string {
	if w.Merges > 0 {
		return []string{"--start", w.Start, "--merges", fmt.Sprint(w.Merges)}
	}
	return []string{"--end", w.End, "--days", fmt.Sprint(w.Days)}
}

func (m *proofManifest) validateReading() error {
	if m.Binding.Consumer == "" || m.Binding.Population == "" {
		return fmt.Errorf("binding needs consumer and reviewed complete population description")
	}
	declared := m.Binding
	declared.Consumer, declared.Population = "", ""
	if len(m.Sources) != 0 || len(m.Reports) != 0 || m.Race != nil || len(m.Moves) != 0 || m.PullRequest != nil || len(m.Suites) != 0 || len(m.InputExceptions) != 0 || m.BaseSHA != "" || m.HeadSHA != "" || !reflect.DeepEqual(m.Options, readerOptions{}) || !reflect.DeepEqual(declared, consumerBinding{}) {
		return fmt.Errorf("a reading profile takes only its reading window and the consumer and population, no sources, reports, commits, options or other binding")
	}
	w := m.Reading
	if w == nil {
		return fmt.Errorf("a reading profile needs reading")
	}
	endDays := w.End != "" || w.Days != 0
	startMerges := w.Start != "" || w.Merges != 0
	switch {
	case endDays == startMerges:
		return fmt.Errorf("reading needs exactly one window: end and days, or start and merges")
	case endDays && (!readingTime.MatchString(w.End) || w.Days < 1):
		return fmt.Errorf("reading end must be UTC seconds (2026-12-04T05:00:00Z) and days at least 1")
	case startMerges && (!readingTime.MatchString(w.Start) || w.Merges < 1):
		return fmt.Errorf("reading start must be UTC seconds (2026-12-04T05:00:00Z) and merges at least 1")
	}
	if t := w.TrainLines; t != nil {
		if m.Profile != "ci-reading-v23" {
			return fmt.Errorf("only ci-reading-v23 reads train lines")
		}
		if !validMember(t.Path) || !digestPattern.MatchString(t.SHA256) || t.Bytes < 1 {
			return fmt.Errorf("train_lines needs a repository path, its sha256 and its positive length")
		}
	}
	return nil
}

// trainIssueLine is the line of a reader's source that names the train's issue.
var trainIssueLine = regexp.MustCompile(`(?m)^TRAIN_ISSUE = "([A-Z][A-Z0-9]*-[0-9]+)"$`)

// trainCommentsPath is the Dispatch read a reader keeps in its cache beside GitHub's answers, for
// the train issue its source names; version 18 names none.
func trainCommentsPath(source []byte) (string, error) {
	m := trainIssueLine.FindSubmatch(source)
	if m == nil {
		return "", fmt.Errorf("the reader names no train issue")
	}
	return "/api/v1/issues/" + string(m[1]) + "/comments", nil
}

// trainLine is one line of the reduced train file: the only forms the private adapter writes. A
// READY or STACKED line without a SHA stands for a comment that names a pull request but no full
// head SHA, which version 23 counts as such.
var trainLine = regexp.MustCompile(`^(?:(READY|STACKED) #([1-9][0-9]*)(?: ([0-9a-f]{40}))?|(WITHDRAW) #([1-9][0-9]*)) ([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z)$`)

// publicLeak finds what no public file of a reading may hold: an issue key, a Dispatch link, a
// hostname or a session id. It names the kind, never the text.
var publicLeaks = []struct {
	kind    string
	pattern *regexp.Regexp
}{
	{"an issue key", regexp.MustCompile(`[A-Z]+-[0-9]+`)},
	{"a Dispatch link", regexp.MustCompile(`(?i)dispatch://`)},
	{"a hostname", regexp.MustCompile(`(?i)(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+(?:[a-z]{2,63})\b`)},
	{"a session id", regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)},
}

func publicLeak(line string, kinds ...string) string {
	for _, l := range publicLeaks {
		if (len(kinds) == 0 || slices.Contains(kinds, l.kind)) && l.pattern.MatchString(line) {
			return l.kind
		}
	}
	return ""
}

// scanTrainLines refuses a reduced train file holding anything but the allowed line forms, or
// any line that the public scan refuses.
func scanTrainLines(content []byte) error {
	if len(content) == 0 || content[len(content)-1] != '\n' {
		return fmt.Errorf("train lines must be newline-terminated lines")
	}
	for i, line := range strings.Split(strings.TrimSuffix(string(content), "\n"), "\n") {
		if kind := publicLeak(line); kind != "" {
			return fmt.Errorf("train line %d holds %s", i+1, kind)
		}
		if !trainLine.MatchString(line) {
			return fmt.Errorf("train line %d is not READY or STACKED #<n> [<sha>] <time>, or WITHDRAW #<n> <time>", i+1)
		}
	}
	return nil
}

// trainCache is the reduced file in the form version 23 keeps its Dispatch read in: a list of
// comments, each with its first line and its creation time.
func trainCache(content []byte) ([]byte, error) {
	if err := scanTrainLines(content); err != nil {
		return nil, err
	}
	type comment struct {
		Body      string `json:"body"`
		CreatedAt string `json:"created_at"`
	}
	var comments []comment
	for _, line := range strings.Split(strings.TrimSuffix(string(content), "\n"), "\n") {
		at := strings.LastIndexByte(line, ' ')
		comments = append(comments, comment{Body: line[:at], CreatedAt: line[at+1:]})
	}
	return json.Marshal(comments)
}

// issueKey is the shape of an issue key; check-private-names.sh rule 6 counts one only with no
// letter or digit on either side.
var issueKey = regexp.MustCompile(`[A-Z][A-Z0-9]*-[0-9]+`)

func alnum(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
}

// acmeKeys is the transform's second part: each issue key of one of the projects, standing alone
// as rule 6 reads it, becomes ACME-<n>. back maps each ACME key to the key it stands for; two keys
// with one number refuse the transform.
func acmeKeys(original []byte, projects []string) ([]byte, map[string]string, error) {
	if bytes.Contains(original, []byte("ACME-")) {
		return nil, nil, fmt.Errorf("the reader already holds an ACME key")
	}
	var out bytes.Buffer
	back := map[string]string{}
	last := 0
	for _, at := range issueKey.FindAllIndex(original, -1) {
		key := string(original[at[0]:at[1]])
		project, n, _ := strings.Cut(key, "-")
		if project == "LEGION" || !slices.Contains(projects, project) || at[0] > 0 && alnum(original[at[0]-1]) || at[1] < len(original) && alnum(original[at[1]]) {
			continue
		}
		acme := "ACME-" + n
		if was, ok := back[acme]; ok && was != key {
			return nil, nil, fmt.Errorf("%s and %s would both read %s", was, key, acme)
		}
		back[acme] = key
		out.Write(original[last:at[0]])
		out.WriteString(acme)
		last = at[1]
	}
	out.Write(original[last:])
	return out.Bytes(), back, nil
}

// citation is a Dispatch citation in a reader's source: dispatch:// with an issue key, or with the
// reader's own {TRAIN_ISSUE} in an f-string, and the rest of its path. A comment id carried on in
// the next adjacent string literal (`.../comment/"` then `"<id>...`) belongs to it. The bare
// scheme that version 23's ctl_fixed checks and ctl_terms_ref's pattern matches, and the help
// text's placeholders, name no Dispatch item, so they do not match and stay as they are.
var citation = regexp.MustCompile(`dispatch://(?:[A-Z][A-Z0-9]*-[0-9]+|\{TRAIN_ISSUE\})(?:/[A-Za-z0-9_-]+)*(?:@v?[0-9]+)?(?:/("\s*")([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}))?`)

// citationMarker is the neutral text a copy prints where its Dispatch version cites an item.
var citationMarker = regexp.MustCompile(`\[citation [1-9][0-9]*\]`)

// citationMarkers is the transform's first part: each Dispatch citation becomes a marker numbered
// in source order, one for each distinct citation, so no Dispatch link reaches a public summary.
// A citation split across two string literals keeps the literals' break, and its comment id
// leaves with it. back maps each marker to the citation it stands for, with the reader's
// TRAIN_ISSUE spelled out.
func citationMarkers(original []byte) ([]byte, map[string]string, error) {
	if citationMarker.Match(original) {
		return nil, nil, fmt.Errorf("the reader already holds a citation marker")
	}
	train := ""
	if m := trainIssueLine.FindSubmatch(original); m != nil {
		train = string(m[1])
	}
	var out bytes.Buffer
	markers := map[string]string{}
	back := map[string]string{}
	last := 0
	for _, at := range citation.FindAllSubmatchIndex(original, -1) {
		cited, kept := string(original[at[0]:at[1]]), ""
		if at[2] >= 0 {
			cited, kept = string(original[at[0]:at[2]])+string(original[at[4]:at[5]]), string(original[at[2]:at[3]])
		}
		marker, ok := markers[cited]
		if !ok {
			marker = fmt.Sprintf("[citation %d]", len(markers)+1)
			markers[cited] = marker
			if strings.Contains(cited, "{TRAIN_ISSUE}") {
				if train == "" {
					return nil, nil, fmt.Errorf("%s cites TRAIN_ISSUE, which the reader does not set", cited)
				}
				back[marker] = strings.ReplaceAll(cited, "{TRAIN_ISSUE}", train)
			} else {
				back[marker] = cited
			}
		}
		out.Write(original[last:at[0]])
		out.WriteString(marker + kept)
		last = at[1]
	}
	out.Write(original[last:])
	return out.Bytes(), back, nil
}

// readingCopy is the one transform from a reader's Dispatch version to its embedded copy:
// citationMarkers, then acmeKeys over what is left. back maps each marker and each ACME key back.
func readingCopy(original []byte, projects []string) ([]byte, map[string]string, error) {
	marked, back, err := citationMarkers(original)
	if err != nil {
		return nil, nil, err
	}
	copied, keys, err := acmeKeys(marked, projects)
	if err != nil {
		return nil, nil, err
	}
	maps.Copy(back, keys)
	return copied, back, nil
}

// originalKeys checks that original is the Dispatch version a reading's copy came from and that
// the transform turns it into the embedded copy byte for byte, and returns the map back.
func originalKeys(profile string, original []byte, projects []string) (map[string]string, error) {
	if digest := fmt.Sprintf("%x", sha256.Sum256(original)); digest != readingOriginals[profile] {
		return nil, fmt.Errorf("the original of %s: expected sha256 %s, actual %s", profile, readingOriginals[profile], digest)
	}
	copied, back, err := readingCopy(original, projects)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(copied, readingSources[profile]) {
		return nil, fmt.Errorf("the original of %s, its citations as markers and its keys as ACME-<n>, is not the embedded copy", profile)
	}
	return back, nil
}

// mapKeysBack turns each citation marker and each ACME key of a printed text back into what it
// stands for.
func mapKeysBack(text string, back map[string]string) string {
	restore := func(k string) string {
		if was, ok := back[k]; ok {
			return was
		}
		return k
	}
	return issueKey.ReplaceAllStringFunc(citationMarker.ReplaceAllStringFunc(text, restore), restore)
}

// projectsOf lists the projects whose keys a map back holds as ACME keys.
func projectsOf(back map[string]string) []string {
	var projects []string
	for acme, key := range back {
		if !strings.HasPrefix(acme, "ACME-") {
			continue
		}
		project, _, _ := strings.Cut(key, "-")
		if !slices.Contains(projects, project) {
			projects = append(projects, project)
		}
	}
	return projects
}

// readProjects lists this deployment's Dispatch projects from the answer of `dispatch api --path
// /api/v1/projects`, which only the issue pod can read, taken before the recording starts.
func readProjects(name string) ([]string, error) {
	out, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	type project struct {
		Key string `json:"key"`
	}
	var list []project
	if err := json.Unmarshal(out, &list); err != nil {
		var wrapped struct {
			Projects []project `json:"projects"`
		}
		if err := json.Unmarshal(out, &wrapped); err != nil {
			return nil, fmt.Errorf("the projects are no list: %w", err)
		}
		list = wrapped.Projects
	}
	var keys []string
	for _, p := range list {
		if p.Key != "" {
			keys = append(keys, p.Key)
		}
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("dispatch lists no project")
	}
	return keys, nil
}

// readKeys reads a key map a recording wrote.
func readKeys(name string) (map[string]string, error) {
	raw, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	var back map[string]string
	if err := decodeStrict(raw, &back); err != nil {
		return nil, fmt.Errorf("keys %s: %w", name, err)
	}
	return back, nil
}

// summaryLeaks are what a public summary line may hold only where the embedded copy's own source
// spells the same text. The summary holds numbers, text the copy spells, the reduced train lines
// and names read from GitHub's public API for this public repository, so the scan looks for what
// would be new in public: an issue key (the copy holds only ACME-<n> forms of this deployment's
// keys) and a session id. A Dispatch link is refused wherever it comes from: the copy cites by
// marker, so even a placeholder of its help text that printed would publish nothing. The scan
// refuses no hostname as such: the report prints test and workflow file names (`code-pass.json`,
// `matrix.model.id`) that any hostname rule takes for hosts, and check-private-names.sh's own host
// rules run over the summary instead.
var summaryLeaks = []struct {
	kind          string
	pattern       *regexp.Regexp
	spelledByCopy bool
}{
	{"an issue key", issueKey, true},
	{"a Dispatch link", regexp.MustCompile(`(?i)dispatch://`), false},
	{"a session id", regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`), true},
}

func summaryLeak(line string, source []byte) string {
	for _, l := range summaryLeaks {
		for _, m := range l.pattern.FindAllString(line, -1) {
			if !l.spelledByCopy || !bytes.Contains(source, []byte(m)) {
				return l.kind
			}
		}
	}
	return ""
}

// privateNamesScript is the repository's check-private-names.sh: in Actions in the checkout the
// workflow made, elsewhere in the repository the command runs in.
func privateNamesScript(ctx context.Context) (string, error) {
	root := os.Getenv("GITHUB_WORKSPACE")
	if root == "" {
		out, err := exec.CommandContext(ctx, "git", "rev-parse", "--show-toplevel").Output()
		if err != nil {
			return "", fmt.Errorf("check-private-names.sh: no checkout of this repository holds it: %w", err)
		}
		root = strings.TrimSpace(string(out))
	}
	name := filepath.Join(root, ".github", "scripts", "check-private-names.sh")
	if _, err := os.Stat(name); err != nil {
		return "", fmt.Errorf("check-private-names.sh: %w", err)
	}
	return name, nil
}

// privateNames runs check-private-names.sh's public-only rules over the summary's printed lines,
// written to a private file in scratch. It names no match: the script's output may quote one.
func privateNames(ctx context.Context, script, scratch string, lines []string) error {
	name := filepath.Join(scratch, "summary-scan.txt")
	if err := writePrivate(name, []byte(strings.Join(lines, "\n")+"\n")); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "bash", script, name)
	cmd.Env = append(childEnv(), "PRIVATE_NAME_PUBLIC_ONLY=yes")
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("check-private-names.sh refuses the reading's summary (%v); nothing is published", err)
	}
	return nil
}

func printedLines(raw string) []string {
	if raw == "" {
		return []string{}
	}
	return strings.Split(strings.TrimSuffix(raw, "\n"), "\n")
}

// readingSummary is the public summary of one reading: every line the embedded copy printed, which
// holds no key of this deployment's projects, the window's merges into main, and how long it ran.
type readingSummary struct {
	Profile        string        `json:"profile"`
	Reader         readerPin     `json:"reader"`
	Arguments      []string      `json:"arguments"`
	State          string        `json:"state"`
	ExitCode       int           `json:"exit_code"`
	WindowStart    string        `json:"window_start,omitempty"`
	WindowEnd      string        `json:"window_end,omitempty"`
	Report         []string      `json:"report"`
	Stderr         []string      `json:"stderr"`
	Merges         []windowMerge `json:"merges_into_main"`
	TrainLines     *boundFile    `json:"train_lines,omitempty"`
	TrainLineCount int           `json:"train_line_count,omitempty"`
	Clock          string        `json:"frozen_clock,omitempty"`
	Recording      *fileIdentity `json:"recording,omitempty"`
	Python         string        `json:"python"`
	Seconds        float64       `json:"seconds"`
	Differential   string        `json:"differential,omitempty"`
}

// readingHeader is the reader's own first line, which names the window it computed.
var readingHeader = regexp.MustCompile(`^# CI and merge-path reading of cybermonklabs/legion, ([0-9T:Z-]{20}) to ([0-9T:Z-]{20})$`)

// readingStates maps the reader's documented exits: 3 stops below a budget floor, 4 is a
// merge-counted window that is not complete yet.
func readingState(code int) string {
	switch code {
	case 0:
		return "complete"
	case 3:
		return "stopped"
	case 4:
		return "pending"
	}
	return "failed"
}

const refuseDispatch = "#!/bin/sh\necho 'the public reading reads no Dispatch' >&2\nexit 1\n"

// runReading runs one pinned reading over the manifest's window. proof runs the embedded copy in
// Actions with the job's own token; diagnose replays a recorded gh session under the clock it
// froze. record runs the reader's Dispatch version live in the issue pod, once its transform is the
// embedded copy, records every gh call, and the Dispatch read when no train lines are bound, into
// sessionPath, and writes the keys to map back. A diagnose given that version and those keys also
// replays the version and requires its report to equal the copy's with the keys mapped back.
func runReading(ctx context.Context, mode string, m *proofManifest, capturesPath, sessionPath, scratch string, o readingOptions, r *invocation) (int, error) {
	pin := readingPins[m.Profile]
	source := readingSources[m.Profile]
	if err := validateReader(pin, source); err != nil {
		return 1, err
	}
	self, err := os.Executable()
	if err != nil {
		return 1, err
	}
	captures, err := readingCaptures(mode, m, capturesPath, r.output)
	if err != nil {
		return 2, err
	}
	summary := readingSummary{Profile: m.Profile, Reader: pin, Arguments: m.Reading.arguments(), Merges: []windowMerge{}}
	cache := filepath.Join(scratch, "reading-cache")
	if mode == "record" {
		if o.cacheDir == "" {
			return 2, fmt.Errorf("record needs its own --cache-dir, from which a stopped recording resumes")
		}
		cache = o.cacheDir
	}
	if err := os.MkdirAll(cache, 0o700); err != nil {
		return 1, err
	}
	var trainLines []byte
	if t := m.Reading.TrainLines; t != nil {
		if mode == "proof" {
			trainLines, err = manifestBlob(ctx, scratch, r.SourceCommit, t.Path)
		} else {
			trainLines, err = os.ReadFile(captures[t.Path])
		}
		if err != nil {
			return 1, fmt.Errorf("train lines: %w", err)
		}
		if digest := fmt.Sprintf("%x", sha256.Sum256(trainLines)); digest != t.SHA256 || int64(len(trainLines)) != t.Bytes {
			return 1, fmt.Errorf("train lines: expected %s/%d, actual %s/%d", t.SHA256, t.Bytes, digest, len(trainLines))
		}
		if err := scanTrainLines(trainLines); err != nil {
			return 1, fmt.Errorf("train lines: %w", err)
		}
		summary.TrainLines, summary.TrainLineCount = t, bytes.Count(trainLines, []byte("\n"))
		// The reduced train file is public already; the uploaded directory keeps it beside the summary.
		if err := writePrivate(filepath.Join(r.output, "train-lines.txt"), trainLines); err != nil {
			return 1, err
		}
	}
	// The train data a version 23 run reads from its Dispatch cache: the reduced lines bound in the
	// manifest, or in the pod the train issue's full Dispatch read, taken outside the recording.
	var seed []byte
	if trainLines != nil {
		if seed, err = trainCache(trainLines); err != nil {
			return 1, fmt.Errorf("train lines: %w", err)
		}
	}
	if name, ok := captures["train-comments"]; ok {
		if trainLines != nil {
			return 2, fmt.Errorf("a reading takes the full train read or reduced train lines, not both")
		}
		if seed, err = os.ReadFile(name); err == nil && !json.Valid(seed) {
			err = fmt.Errorf("the full train read is no JSON")
		}
		if err != nil {
			return 1, err
		}
	}
	var original []byte
	var back map[string]string
	if name, ok := captures["original"]; ok {
		if original, err = os.ReadFile(name); err != nil {
			return 1, err
		}
		var projects []string
		if mode == "record" {
			projects, err = readProjects(captures["projects"])
		} else if back, err = readKeys(captures["keys"]); err == nil {
			projects = projectsOf(back)
		}
		if err != nil {
			return 1, err
		}
		got, err := originalKeys(m.Profile, original, projects)
		if err != nil {
			return 1, err
		}
		if mode != "record" && !maps.Equal(got, back) {
			return 1, fmt.Errorf("the keys file is not the keys of the original")
		}
		back = got
	}
	python, err := exec.CommandContext(ctx, "python3", "-I", "-c", "import sys; print(sys.version.split()[0])").Output()
	if err != nil {
		return 1, fmt.Errorf("python3: %w", err)
	}
	summary.Python = strings.TrimSpace(string(python))
	work := filepath.Join(scratch, "reading")
	replayShim := fmt.Sprintf("#!/bin/sh\nexec '%s' replay-call gh \"$@\"\n", self)
	shims := map[string]string{"dispatch": refuseDispatch}
	script, gh := source, "gh"
	arguments := summary.Arguments
	var env []string
	state := ""
	mergeFloor := 0
	switch mode {
	case "proof":
		// The reading's gh calls are the job's own: its token goes to gh alone.
		env = append(childEnv(), "GH_TOKEN="+os.Getenv("GITHUB_TOKEN"))
		floors, floor, err := readingFloors(ctx, env)
		if err != nil {
			return 1, err
		}
		mergeFloor = floor
		arguments = append(slices.Clone(arguments), floors...)
	case "diagnose":
		index := filepath.Join(scratch, "session")
		frozen, identity, err := indexSession(captures["gh-session"], index)
		if err != nil {
			return 1, fmt.Errorf("gh session %s: %w", captures["gh-session"], err)
		}
		summary.Clock, summary.Recording = frozen, &identity
		r.Files = append(r.Files, identity)
		shims["gh"], gh = replayShim, filepath.Join(work, "bin", "gh")
		env = append(childEnv(), "CI_READING_NOW="+frozen, "CI_READING_SESSION="+index)
	case "record":
		script = original
		frozen := time.Now().UTC().Format("2006-01-02T15:04:05Z")
		if _, err := os.Stat(sessionPath); err == nil {
			// A resumed recording keeps the clock it froze first, so its calls stay one session.
			if frozen, err = sessionClock(sessionPath); err != nil {
				return 1, err
			}
		}
		summary.Clock = frozen
		state = cache + "-record"
		// The pod's gh runs only as the first gh on PATH, so the recorded call gets the pod's PATH back.
		env = append(os.Environ(), "CI_READING_NOW="+frozen, "CI_READING_RECORDING="+sessionPath, "CI_READING_RECORD_STATE="+state, "CI_READING_REAL_PATH="+os.Getenv("PATH"))
		real, err := exec.LookPath("gh")
		if err != nil {
			return 1, err
		}
		shims["gh"] = fmt.Sprintf("#!/bin/sh\nexec '%s' record-call gh \"$@\"\n", self)
		env = append(env, "CI_READING_REAL_GH="+real)
		gh = filepath.Join(work, "bin", "gh")
		if _, err := os.Stat(sessionPath); errors.Is(err, os.ErrNotExist) {
			line, err := json.Marshal(sessionCall{Tool: "clock", Now: frozen})
			if err != nil {
				return 1, err
			}
			if err := writeNew(sessionPath, append(line, '\n')); err != nil {
				return 1, err
			}
		}
	}
	r.Readers, r.Arguments = []readerPin{pin}, append(append([]string{"python3", "-I", "reading-clock.py", pin.Filename}, arguments...), "--cache-dir", "<private scratch>")
	if err := r.save(); err != nil {
		return 1, err
	}
	started := time.Now()
	readCtx, cancel := ctx, context.CancelFunc(func() {})
	if o.limit > 0 {
		after := o.after
		if after == nil {
			after = time.After
		}
		var stop context.CancelCauseFunc
		readCtx, stop = context.WithCancelCause(ctx)
		expired := after(o.limit)
		go func() {
			select {
			case <-expired:
				stop(errReadingLimit)
			case <-readCtx.Done():
			}
		}()
		cancel = func() { stop(context.Canceled) }
	}
	// The limit also bounds the window's merge inventory, which reads after the reader. Whether the
	// limit ended the reading is readCtx's cause, which the first end of readCtx sets for good: the
	// group stop the limit starts can outlast ctx's own end, and ctx ending then is no limit.
	defer cancel()
	run, env, err := runScript(readCtx, work, cache, state, script, arguments, shims, env, seed)
	limited := errors.Is(context.Cause(readCtx), errReadingLimit)
	if err != nil && !limited {
		return -1, err
	}
	summary.Seconds = time.Since(started).Seconds()
	status := run.status
	summary.ExitCode, summary.State = status, readingState(status)
	if limited {
		status, summary.ExitCode, summary.State = 3, -1, "stopped at the time limit"
	}
	summary.Report, summary.Stderr = printedLines(run.stdout), printedLines(run.stderr)
	if status == 3 && mode != "record" {
		// A stopped reading fails and publishes nothing: no report, and no cache or raw answer
		// leaves the runner; a later dispatch starts again from nothing.
		summary.Report = []string{}
		run.stdout = ""
	}
	if mode != "record" {
		for name, lines := range map[string][]string{"report": summary.Report, "stderr": summary.Stderr} {
			for i, line := range lines {
				if kind := summaryLeak(line, source); kind != "" {
					return status, fmt.Errorf("the reading's %s line %d holds %s that the embedded copy does not spell; nothing is published", name, i+1, kind)
				}
			}
		}
		script, err := privateNamesScript(ctx)
		if err != nil {
			return status, err
		}
		if err := privateNames(ctx, script, scratch, append(slices.Clone(summary.Report), summary.Stderr...)); err != nil {
			return status, err
		}
	}
	if len(summary.Report) > 0 {
		if h := readingHeader.FindStringSubmatch(summary.Report[0]); h != nil {
			summary.WindowStart, summary.WindowEnd = h[1], h[2]
		} else if status == 0 {
			return status, fmt.Errorf("the reading's first line names no window")
		}
	}
	if status == 0 && !limited {
		if summary.Merges, err = windowMerges(readCtx, gh, state, env, summary.WindowStart, summary.WindowEnd, mergeFloor); err != nil {
			if errors.Is(context.Cause(readCtx), errReadingLimit) {
				return status, fmt.Errorf("the reading's time limit ended during the window's merges into main; nothing is published")
			}
			return status, fmt.Errorf("the window's merges into main: %w", err)
		}
	}
	if mode == "diagnose" && original != nil {
		index := filepath.Join(scratch, "session-original")
		if _, _, err := indexSession(captures["gh-session"], index); err != nil {
			return status, err
		}
		env := append(childEnv(), "CI_READING_NOW="+summary.Clock, "CI_READING_SESSION="+index)
		was, _, err := runScript(ctx, filepath.Join(scratch, "reading-original"), filepath.Join(scratch, "reading-original", "cache"), "", original, summary.Arguments, map[string]string{"dispatch": refuseDispatch, "gh": replayShim}, env, seed)
		if err != nil {
			return status, err
		}
		summary.Differential = differential(was, run, back)
		if err := writePrivate(filepath.Join(r.output, "original-report.txt"), []byte(was.stdout)); err != nil {
			return status, err
		}
	}
	if mode == "record" && back != nil {
		keys, err := json.MarshalIndent(back, "", "  ")
		if err != nil {
			return status, err
		}
		if err := writePrivate(filepath.Join(r.output, "keys.json"), append(keys, '\n')); err != nil {
			return status, err
		}
	}
	content, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		return status, err
	}
	if err := errors.Join(
		writePrivate(filepath.Join(r.output, "reading.json"), append(content, '\n')),
		writePrivate(filepath.Join(r.output, "report.txt"), []byte(run.stdout)),
		writePrivate(filepath.Join(r.output, "reader.stderr"), []byte(run.stderr)),
	); err != nil {
		return status, err
	}
	if err := r.inventory("reading-summary", "", "reading.json", filepath.Join(r.output, "reading.json")); err != nil {
		return status, err
	}
	if summary.Differential != "" && summary.Differential != "equal" {
		return 1, fmt.Errorf("differential: %s", summary.Differential)
	}
	return status, nil
}

// readTime is a range of times at which a reading read what it counts: the clock the run had, never
// a number of the window. budgetLeft is the core budget the last answer it saw had left, which the
// order of its concurrent calls decides.
var (
	readTime   = regexp.MustCompile(`at read time, \S+ to \S+`)
	budgetLeft = regexp.MustCompile(`core budget left \d+`)
)

func comparable(report string) []string {
	var lines []string
	for _, l := range printedLines(report) {
		lines = append(lines, budgetLeft.ReplaceAllString(readTime.ReplaceAllString(l, "at read time"), "core budget left"))
	}
	return lines
}

// differential compares a replay of the reader's Dispatch version with a replay of its copy: the
// same exit and the same printed lines once the copy's keys are mapped back, read times and the
// budget left aside.
func differential(was, run readingRun, back map[string]string) string {
	a, b := comparable(was.stdout), comparable(mapKeysBack(run.stdout, back))
	if was.status == run.status && slices.Equal(a, b) {
		return "equal"
	}
	line := 0
	for line < len(a) && line < len(b) && a[line] == b[line] {
		line++
	}
	return fmt.Sprintf("the Dispatch version exits %d and the copy %d; their reports first differ at line %d", was.status, run.status, line+1)
}

// readingRun is what one run of a reader printed and how it exited.
type readingRun struct {
	stdout, stderr string
	status         int
}

// readingStopGrace is how long a stopped reading's process group has between its SIGTERM and its
// SIGKILL. It outlasts legion gh's own stop, which gives each helper it runs in a group of its own
// about a second of grace and a second of wait, so a gh call ends those helpers before it is killed.
const readingStopGrace = 30 * time.Second

// stopGroup stops the process group that leader leads: SIGTERM, readingStopGrace for the group to
// be gone, then SIGKILL to what is left and the same wait again. exec's Wait returns only once
// this returns, so a call of the reading does not outlive runScript into a deleted working
// directory or, while recording, append to the session after the reading has returned. A SIGTERM
// that finds no group answers os.ErrProcessDone, exec's answer for a process that had already
// finished. Any other SIGTERM error is returned, and the SIGKILL still follows the grace.
//
// The group number may outlive a leader Cmd.Wait has reaped, but no new group takes it while any
// member lives, and the poll stops at the first ESRCH, so a reuse needs a PID wrap-around inside
// one 20 ms poll; packages/daemon/internal/procgroup accepts the same window.
func stopGroup(leader int) error {
	group := -leader
	err := syscall.Kill(group, syscall.SIGTERM)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	if !groupGone(group, readingStopGrace) {
		_ = syscall.Kill(group, syscall.SIGKILL)
		groupGone(group, readingStopGrace)
	}
	return err
}

// ownGroup puts cmd, the reader or a call of the window's merge listing, in a process group of its
// own, which the end of cmd's context stops whole (stopGroup). In record mode the stop first
// writes the recording's stopped mark, so record commits no call the stop ends, even one whose
// failure reaches record-call before its own context ends.
func ownGroup(cmd *exec.Cmd, state string) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		// Join's arguments run in order: the mark is written before the group is signalled.
		return errors.Join(setStopped(state, true), stopGroup(cmd.Process.Pid))
	}
	cmd.WaitDelay = 30 * time.Second
}

// stoppedMark is the file of a recording's state directory that says the reading was stopped.
const stoppedMark = "stopped"

// errReadingStopped is record's answer for a call the reading's stop interrupted.
var errReadingStopped = errors.New("the reading stopped; this call is not recorded")

// errReadingLimit is the cause of a reading's context that its own --reading-limit ended.
var errReadingLimit = errors.New("the reading's time limit")

// setStopped writes or clears the stopped mark of state under the lock record commits each call
// under, so a call committed before the mark is whole and none commits after it. With no state,
// outside record mode, there is no mark.
func setStopped(state string, stopped bool) error {
	if state == "" {
		return nil
	}
	if err := os.MkdirAll(state, 0o700); err != nil {
		return err
	}
	mark := filepath.Join(state, stoppedMark)
	return withLock(state, func() error {
		if stopped {
			return os.WriteFile(mark, nil, 0o600)
		}
		if err := os.Remove(mark); !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	})
}

// groupScanEvery is how long the stop asks signal 0 alone before it also reads the group's members
// from /proc, and how often it reads them after that.
const groupScanEvery = 250 * time.Millisecond

// groupGone asks, until wait is over, whether the process group has no member left that runs.
// Signal 0 sends nothing and answers ESRCH once the group has no member at all. A member that has
// exited but that its parent has not reaped still answers it, and runs no more code; that parent
// can be a reaper outside the reading, such as systemd --user or a container's init for a member
// whose own parent the stop ended, and a loaded machine's reaps it seconds later (10.9 s, measured
// with systemd --user on a machine at load 1100). So once signal 0 has answered for
// groupScanEvery, the stop also reads the group's members from /proc every groupScanEvery, and
// two reads in a row that find no member still running end the wait: two, so a member that a
// surviving one starts during a read is not missed by both.
func groupGone(group int, wait time.Duration) bool {
	deadline := time.Now().Add(wait)
	scan, quiet := time.Now().Add(groupScanEvery), 0
	for ; ; time.Sleep(20 * time.Millisecond) {
		if errors.Is(syscall.Kill(group, 0), syscall.ESRCH) {
			return true
		}
		if now := time.Now(); !now.Before(scan) {
			scan = now.Add(groupScanEvery)
			if running, err := groupRunning(-group); err == nil && !running {
				if quiet++; quiet == 2 {
					return true
				}
			} else {
				quiet = 0
			}
		}
		if !time.Now().Before(deadline) {
			return false
		}
	}
}

// groupRunning says whether /proc lists a member of process group pgrp that has not exited: one
// whose state, the field after its command's name, is neither Z (exited, not yet reaped) nor X
// (being freed). A process that ends during the read is passed over; a /proc that cannot be
// listed is an error, which groupGone reads as a member still running.
func groupRunning(pgrp int) (bool, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return false, err
	}
	want := strconv.Itoa(pgrp)
	for _, e := range entries {
		if e.Name()[0] < '0' || e.Name()[0] > '9' {
			continue
		}
		stat, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
		if err != nil {
			continue
		}
		// The command's name may hold spaces and parentheses; the fields after its last ')' are
		// state, ppid and pgrp.
		fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
		if len(fields) > 2 && fields[2] == want && fields[0] != "Z" && fields[0] != "X" {
			return true, nil
		}
	}
	return false, nil
}

// runScript runs a reader's bytes once over the window in dir, with its own cache, the shims
// first on its PATH, and the train lines seeded at the Dispatch path its source names. It returns
// the environment the run had, which the window's merges read with too. state is the recording's
// state directory, which only record mode passes: the run clears its stopped mark first, and the
// run's stop writes it. Every other mode passes "", so a CI_READING_RECORD_STATE that env inherits
// takes no lock and no mark in a recording the run does not own.
func runScript(ctx context.Context, dir, cache, state string, script []byte, arguments []string, shims map[string]string, env []string, seed []byte) (readingRun, []string, error) {
	bin := filepath.Join(dir, "bin")
	for _, d := range []string{dir, bin, cache} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return readingRun{}, nil, err
		}
	}
	name, clock := filepath.Join(dir, "ci-reading.py"), filepath.Join(dir, "reading-clock.py")
	if err := errors.Join(writePrivate(name, script), writePrivate(clock, readingClock)); err != nil {
		return readingRun{}, nil, err
	}
	for tool, content := range shims {
		if err := writeShim(filepath.Join(bin, tool), content); err != nil {
			return readingRun{}, nil, err
		}
	}
	if seed != nil {
		path, err := trainCommentsPath(script)
		if err != nil {
			return readingRun{}, nil, err
		}
		if err := writePrivate(filepath.Join(cache, fmt.Sprintf("%x.json", sha1.Sum([]byte("dispatch\n"+path)))), seed); err != nil {
			return readingRun{}, nil, err
		}
	}
	// The last PATH in the environment is the one the run sees.
	env = append(env, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	// A resumed recording starts with no stopped mark from the stop that ended the last one.
	if err := setStopped(state, false); err != nil {
		return readingRun{}, nil, err
	}
	args := append(append([]string{"-I", clock, name}, arguments...), "--cache-dir", cache)
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "python3", args...)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, env, &stdout, &stderr
	// The reading leads a process group of its own, so its stop reaches every gh call it started.
	// Each reader writes a cache file under a temporary name and renames it into place, so a stop
	// leaves no cache file half written, at most a stray temporary file.
	ownGroup(cmd, state)
	run := readingRun{}
	var exit *exec.ExitError
	switch err := cmd.Run(); {
	case err == nil:
	case errors.As(err, &exit) && exit.ExitCode() >= 0:
		run.status = exit.ExitCode()
	default:
		run.stdout, run.stderr = stdout.String(), stderr.String()
		return run, env, fmt.Errorf("reading did not run: %w", err)
	}
	run.stdout, run.stderr = stdout.String(), stderr.String()
	return run, env, nil
}

// readingCaptures reads the local inputs of a diagnostic or a recording. diagnose names the
// recorded gh session, and may name the reader's Dispatch version as original with the keys its
// recording wrote; record names that version; each names the local file of bound train lines.
func readingCaptures(mode string, m *proofManifest, capturesPath, output string) (map[string]string, error) {
	if mode == "proof" {
		return nil, nil
	}
	want := []string{"original", "projects"}
	if mode == "diagnose" {
		want = []string{"gh-session"}
	}
	if t := m.Reading.TrainLines; t != nil {
		if slices.Contains([]string{"gh-session", "original", "keys"}, t.Path) {
			return nil, fmt.Errorf("train lines may not be named %s", t.Path)
		}
		want = append(want, t.Path)
	}
	if capturesPath == "" {
		return nil, fmt.Errorf("captures must name %v", want)
	}
	raw, err := os.ReadFile(capturesPath)
	if err != nil {
		return nil, err
	}
	var captures map[string]string
	if err := decodeStrict(raw, &captures); err != nil {
		return nil, err
	}
	if _, ok := captures["original"]; ok && mode == "diagnose" {
		want = append(want, "original", "keys")
	}
	if _, ok := captures["train-comments"]; ok && mode != "proof" {
		want = append(want, "train-comments")
	}
	if len(captures) != len(want) {
		return nil, fmt.Errorf("captures must name exactly %v", want)
	}
	for _, k := range want {
		p, ok := captures[k]
		if !ok {
			return nil, fmt.Errorf("missing capture %s", k)
		}
		if p, err = filepath.Abs(p); err != nil {
			return nil, err
		}
		if p == output || strings.HasPrefix(p, output+string(filepath.Separator)) {
			return nil, fmt.Errorf("diagnostic captures must be outside retained report directory")
		}
		captures[k] = p
	}
	return captures, nil
}

func writeShim(name, content string) error {
	return programfile.Write(name, os.O_TRUNC, 0o700, strings.NewReader(content))
}

// sessionCall is one recorded call of a gh session: the tool, its exact argv, its occurrence
// among calls with that argv, and what it answered. The session's first line is the clock the
// capture froze: {"tool": "clock", "now": "<UTC seconds>"}.
type sessionCall struct {
	Tool       string   `json:"tool"`
	Now        string   `json:"now,omitempty"`
	Argv       []string `json:"argv,omitempty"`
	Occurrence int      `json:"occurrence"`
	Exit       int      `json:"exit"`
	Stdout     string   `json:"stdout,omitempty"`
	Stderr     string   `json:"stderr,omitempty"`
	// Gzip says Stdout and Stderr are gzipped before base64: a run listing page is about 1.4 MB.
	Gzip bool `json:"gzip,omitempty"`
}

func callKey(tool string, argv []string) string {
	key, _ := json.Marshal(append([]string{tool}, argv...))
	sum := sha256.Sum256(key)
	return hex.EncodeToString(sum[:])
}

// indexSession splits a recorded session into one file per call, so each replayed call reads
// only its own answer, and returns the frozen clock and the session's identity.
func indexSession(name, index string) (string, fileIdentity, error) {
	digest, size, err := hashFile(name)
	if err != nil {
		return "", fileIdentity{}, err
	}
	identity := fileIdentity{Kind: "gh-session", Source: "gh-session", SHA256: digest, Bytes: size}
	f, err := os.Open(name)
	if err != nil {
		return "", identity, err
	}
	defer f.Close()
	if err := os.MkdirAll(filepath.Join(index, "calls"), 0o700); err != nil {
		return "", identity, err
	}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 1<<20), 1<<30)
	frozen := ""
	for n := 0; scanner.Scan(); n++ {
		var c sessionCall
		if err := json.Unmarshal(scanner.Bytes(), &c); err != nil {
			return "", identity, fmt.Errorf("line %d: %w", n+1, err)
		}
		if n == 0 {
			if c.Tool != "clock" || !readingTime.MatchString(c.Now) {
				return "", identity, fmt.Errorf("the first line must be the frozen clock")
			}
			frozen = c.Now
			continue
		}
		name := filepath.Join(index, "calls", fmt.Sprintf("%s.%d.json", callKey(c.Tool, c.Argv), c.Occurrence))
		if _, err := os.Stat(name); err == nil {
			return "", identity, fmt.Errorf("line %d repeats a call's occurrence", n+1)
		}
		if err := writePrivate(name, scanner.Bytes()); err != nil {
			return "", identity, err
		}
	}
	if err := scanner.Err(); err != nil {
		return "", identity, err
	}
	if frozen == "" {
		return "", identity, fmt.Errorf("empty session")
	}
	return frozen, identity, nil
}

// withLock runs f holding the exclusive lock of dir, which the reading's concurrent calls share.
func withLock(dir string, f func() error) error {
	lock, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	return f()
}

// nextOccurrence counts a call among the calls with the same tool and argv, from 0, when it starts.
func nextOccurrence(dir, key string) (int, error) {
	n := 0
	err := withLock(dir, func() error {
		counter := filepath.Join(dir, key+".next")
		if b, err := os.ReadFile(counter); err == nil {
			fmt.Sscan(string(b), &n)
		}
		return os.WriteFile(counter, []byte(fmt.Sprint(n+1)), 0o600)
	})
	return n, err
}

// record runs one call of a reading with the real tool and appends the call and its answer to
// the recorded session, from which a diagnose replays it. ctx ends on the reading's stop, whose
// SIGTERM main's signal handler takes. The stop writes the state's stopped mark before its
// SIGTERM, so a call whose failure the stop made, before ctx ended, finds the mark when it commits.
func record(ctx context.Context, tool string, argv []string) int {
	session, state := os.Getenv("CI_READING_RECORDING"), os.Getenv("CI_READING_RECORD_STATE")
	real := os.Getenv("CI_READING_REAL_" + strings.ToUpper(tool))
	if session == "" || state == "" || real == "" {
		fmt.Fprintln(os.Stderr, "record: no recording")
		return 1
	}
	if err := os.MkdirAll(state, 0o700); err != nil {
		fmt.Fprintln(os.Stderr, "record:", err)
		return 1
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, real, argv...)
	// SIGTERM rather than exec's SIGKILL, so legion gh stops the helpers it runs in groups of
	// their own before it ends.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, &stdout, &stderr
	cmd.Env = append(os.Environ(), "PATH="+os.Getenv("CI_READING_REAL_PATH"))
	exit := 0
	var exitErr *exec.ExitError
	switch err := cmd.Run(); {
	case err == nil:
	case errors.As(err, &exitErr) && exitErr.ExitCode() >= 0:
		exit = exitErr.ExitCode()
	default:
		fmt.Fprintln(os.Stderr, "record:", err)
		return 1
	}
	// A call the reading's stop interrupted answers with the stop, not with GitHub: it is not
	// recorded, so the resumed recording asks it again.
	if ctx.Err() != nil {
		fmt.Fprintln(os.Stderr, "record:", errReadingStopped)
		return 1
	}
	// A call that the session REST budget of a pod made before daemon API contract entry
	// 20261215031312 refused is that pod's answer, not GitHub's: it is not recorded, so the resumed
	// recording asks it again and records the answer. Such a pod keeps its budget until it is made
	// again, so this check is removed only once DaemonAPIFloor (packages/daemon/internal/api) is at
	// or above entry 20261215031312, when no pod with the budget can run roles.
	if exit != 0 && strings.Contains(stderr.String(), "LEGION_GH_SESSION_REST_BUDGET") {
		os.Stderr.Write(stderr.Bytes())
		return exit
	}
	err := withLock(state, func() error {
		if _, err := os.Stat(filepath.Join(state, stoppedMark)); err == nil {
			return errReadingStopped
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		counter := filepath.Join(state, callKey(tool, argv)+".next")
		n := 0
		if b, err := os.ReadFile(counter); err == nil {
			fmt.Sscan(string(b), &n)
		}
		line, err := json.Marshal(sessionCall{Tool: tool, Argv: argv, Occurrence: n, Exit: exit, Gzip: true,
			Stdout: gzip64(stdout.Bytes()), Stderr: gzip64(stderr.Bytes())})
		if err != nil {
			return err
		}
		f, err := os.OpenFile(session, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, err = f.Write(append(line, '\n'))
		if err := errors.Join(err, f.Close()); err != nil {
			return err
		}
		return os.WriteFile(counter, []byte(fmt.Sprint(n+1)), 0o600)
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "record:", err)
		return 1
	}
	os.Stdout.Write(stdout.Bytes())
	os.Stderr.Write(stderr.Bytes())
	return exit
}

// replay answers one call of a reading from its recorded session: the next occurrence of the
// same tool and argv. A call the session does not hold fails, never reaches the network.
func replay(tool string, argv []string) int {
	index := os.Getenv("CI_READING_SESSION")
	if index == "" {
		fmt.Fprintln(os.Stderr, "replay: no recorded session")
		return 1
	}
	key := callKey(tool, argv)
	n, err := nextOccurrence(index, key)
	if err != nil {
		fmt.Fprintln(os.Stderr, "replay:", err)
		return 1
	}
	raw, err := os.ReadFile(filepath.Join(index, "calls", fmt.Sprintf("%s.%d.json", key, n)))
	if err != nil {
		fmt.Fprintf(os.Stderr, "replay: the session holds no occurrence %d of this %s call\n", n, tool)
		return 1
	}
	var c sessionCall
	if err := json.Unmarshal(raw, &c); err != nil {
		fmt.Fprintln(os.Stderr, "replay:", err)
		return 1
	}
	for _, out := range []struct {
		text string
		to   *os.File
	}{{c.Stdout, os.Stdout}, {c.Stderr, os.Stderr}} {
		b, err := base64.StdEncoding.DecodeString(out.text)
		if err == nil && c.Gzip {
			var z *gzip.Reader
			if z, err = gzip.NewReader(bytes.NewReader(b)); err == nil {
				b, err = io.ReadAll(z)
			}
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "replay:", err)
			return 1
		}
		out.to.Write(b)
	}
	return c.Exit
}

// gzip64 is a recorded answer as the session keeps it: gzipped, then base64.
func gzip64(b []byte) string {
	var out bytes.Buffer
	z := gzip.NewWriter(&out)
	z.Write(b)
	z.Close()
	return base64.StdEncoding.EncodeToString(out.Bytes())
}

// windowMerge is one pull request merged into main inside the reading's window.
type windowMerge struct {
	Number   int64  `json:"number"`
	MergedAt string `json:"merged_at"`
}

const mergedSearch = `query($q:String!,$after:String){rateLimit{remaining cost} search(query:$q,type:ISSUE,first:100,after:$after){issueCount pageInfo{hasNextPage endCursor} nodes{... on PullRequest{number mergedAt baseRefName}}}}`

// windowMerges lists the pull requests merged into main in [start, end), by day slices halved
// while a slice holds more than the 1,000 results GitHub's search returns. The consumer's
// concurrent CI changes are checked against it. With a floor, the proof's GraphQL floor, it reads
// the points left from rate_limit before the first page and from each page's rateLimit after it,
// and takes no page unless readerQueryPoints, the most a page may cost, still leave the floor.
// state is runScript's: the recording's state directory in record mode, else "".
func windowMerges(ctx context.Context, gh, state string, env []string, start, end string, floor int) ([]windowMerge, error) {
	from, err := time.Parse(time.RFC3339, start)
	if err != nil {
		return nil, err
	}
	to, err := time.Parse(time.RFC3339, end)
	if err != nil {
		return nil, err
	}
	remaining := 0
	if floor > 0 {
		cmd := exec.CommandContext(ctx, gh, "api", "rate_limit", "--jq", ".resources.graphql.remaining")
		cmd.Env = env
		ownGroup(cmd, state)
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("gh api rate_limit: %w", err)
		}
		if _, err := fmt.Sscan(string(out), &remaining); err != nil || remaining < 0 {
			return nil, fmt.Errorf("the job token's remaining GraphQL budget is %q", strings.TrimSpace(string(out)))
		}
	}
	got := make(map[int64]string)
	var walk func(a, b time.Time) error
	walk = func(a, b time.Time) error {
		q := fmt.Sprintf("repo:%s is:pr is:merged base:main merged:%s..%s", proofRepository, a.Format(time.RFC3339), b.Format(time.RFC3339))
		after := ""
		for {
			if floor > 0 && remaining-readerQueryPoints < floor {
				return fmt.Errorf("stopped, the GraphQL budget is %d points; another merge-inventory page could spend below the floor of %d", remaining, floor)
			}
			args := []string{"api", "graphql", "-f", "query=" + mergedSearch, "-f", "q=" + q}
			if after != "" {
				args = append(args, "-f", "after="+after)
			}
			cmd := exec.CommandContext(ctx, gh, args...)
			cmd.Env = env
			ownGroup(cmd, state)
			out, err := cmd.Output()
			if err != nil {
				return fmt.Errorf("gh api graphql: %w", err)
			}
			var s struct {
				Data struct {
					RateLimit *struct {
						Remaining *int `json:"remaining"`
						Cost      int  `json:"cost"`
					} `json:"rateLimit"`
					Search struct {
						IssueCount int `json:"issueCount"`
						PageInfo   struct {
							HasNextPage bool   `json:"hasNextPage"`
							EndCursor   string `json:"endCursor"`
						} `json:"pageInfo"`
						Nodes []struct {
							Number      int64  `json:"number"`
							MergedAt    string `json:"mergedAt"`
							BaseRefName string `json:"baseRefName"`
						} `json:"nodes"`
					} `json:"search"`
				} `json:"data"`
			}
			if err := json.Unmarshal(out, &s); err != nil {
				return err
			}
			if floor > 0 {
				rate := s.Data.RateLimit
				if rate == nil || rate.Remaining == nil || *rate.Remaining < 0 || rate.Cost < 1 || rate.Cost > readerQueryPoints {
					return fmt.Errorf("a merge-inventory page names no GraphQL points left, or a cost outside 1 to %d", readerQueryPoints)
				}
				remaining = *rate.Remaining
				if remaining < floor {
					return fmt.Errorf("stopped, the merge inventory's GraphQL budget is %d points, below the floor of %d", remaining, floor)
				}
			}
			if s.Data.Search.IssueCount > 1000 && b.Sub(a) > 10*time.Minute {
				mid := a.Add(b.Sub(a) / 2).Truncate(time.Second)
				// A failed first half stops the inventory: its last request may have been charged
				// with no budget read, so the second half would spend on a stale remaining.
				if err := walk(a, mid); err != nil {
					return err
				}
				return walk(mid, b)
			}
			for _, n := range s.Data.Search.Nodes {
				t, err := time.Parse(time.RFC3339, n.MergedAt)
				if err == nil && n.BaseRefName == "main" && !t.Before(from) && t.Before(to) {
					got[n.Number] = t.UTC().Format(time.RFC3339)
				}
			}
			if !s.Data.Search.PageInfo.HasNextPage {
				return nil
			}
			after = s.Data.Search.PageInfo.EndCursor
		}
	}
	for a := from; a.Before(to); a = a.Add(24 * time.Hour) {
		b := a.Add(24 * time.Hour)
		if b.After(to) {
			b = to
		}
		if err := walk(a, b); err != nil {
			return nil, err
		}
	}
	merges := make([]windowMerge, 0, len(got))
	for n, t := range got {
		merges = append(merges, windowMerge{n, t})
	}
	slices.SortFunc(merges, func(a, b windowMerge) int { return int(a.Number - b.Number) })
	return merges, nil
}

// readingOptions are an invocation's reading limits: how long the reading may run before it stops
// and fails, and in record mode the persistent cache directory a recording resumes from.
type readingOptions struct {
	limit    time.Duration
	cacheDir string
	// after is the clock the limit runs on: the channel it returns fires when the limit is over.
	// Nil is the wall clock, time.After; a test fires it at a point of the reading it chooses.
	after func(time.Duration) <-chan time.Time
}

// refuse names an option the mode and profile do not take: a window reading in proof needs
// --reading-limit, which the workflow passes for the dispatch's reading input alone, and no other
// profile takes it; only record takes --cache-dir, and record runs only a reading profile.
func (o readingOptions) refuse(mode, profile string) error {
	switch {
	case mode == "proof" && isReadingProfile(profile) != (o.limit > 0):
		return fmt.Errorf("a window reading in proof needs --reading-limit, the dispatch's reading input, and no other profile takes it")
	case mode != "record" && o.cacheDir != "":
		return fmt.Errorf("only record takes --cache-dir")
	case mode == "record" && !isReadingProfile(profile):
		return fmt.Errorf("record runs only a reading profile")
	}
	return nil
}

// readerInFlight is how many calls a pinned reader has open at once. Each reader checks the
// budget it last saw against its floor before it takes one of its 4 call slots, so by the time a
// call is charged up to 4 others may be charged too.
const readerInFlight = 4

// readerQueryPoints is the most GraphQL points one query of a pinned reader was charged in the
// pod's version 23 train-window recording: its batched commit and pull request queries.
const readerQueryPoints = 8

// readingFloor is the --floor of a proof reading for a job token with this hourly core limit: a
// third of the limit, rounded up, plus the calls that may be charged after the reader last saw the
// budget at the floor (the 4 in flight and the one it is about to make), so what is left never
// drops below a third.
func readingFloor(limit int) int {
	return (limit+2)/3 + readerInFlight + 1
}

// graphqlFloor is the --graphql-floor of a proof reading for a job token with this hourly GraphQL
// limit, by the same rule in points: the queries that may be charged after the reader last saw
// the budget at the floor each cost at most readerQueryPoints. The copy's own default of 1,000
// points is never used, since a token whose limit is near it could not read at all.
func graphqlFloor(limit int) int {
	return (limit+2)/3 + (readerInFlight+1)*readerQueryPoints
}

// readingFloors reads the job token's hourly core and GraphQL limits from rate_limit, which costs
// no call, at the start of a proof reading, and returns the reader's arguments for both floors and
// the GraphQL floor, which the window's merge inventory keeps after the reader.
func readingFloors(ctx context.Context, env []string) ([]string, int, error) {
	cmd := exec.CommandContext(ctx, "gh", "api", "rate_limit", "--jq", ".resources.core.limit, .resources.graphql.limit")
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		return nil, 0, fmt.Errorf("gh api rate_limit: %w", err)
	}
	var core, graphql int
	if _, err := fmt.Sscan(string(out), &core, &graphql); err != nil || core < 1 || graphql < 1 {
		return nil, 0, fmt.Errorf("the job token's core and GraphQL limits are %q", strings.TrimSpace(string(out)))
	}
	floor := graphqlFloor(graphql)
	return []string{"--floor", fmt.Sprint(readingFloor(core)), "--graphql-floor", fmt.Sprint(floor)}, floor, nil
}

// sessionClock is the frozen clock of a recorded session, its first line.
func sessionClock(name string) (string, error) {
	f, err := os.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	var c sessionCall
	if err := json.NewDecoder(f).Decode(&c); err != nil || c.Tool != "clock" || !readingTime.MatchString(c.Now) {
		return "", fmt.Errorf("session %s does not begin with its frozen clock", name)
	}
	return c.Now, nil
}
