package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

//go:embed pinned/ci-reading-v18.py
var ciReadingV18 []byte

//go:embed pinned/ci-reading-v23.py
var ciReadingV23 []byte

//go:embed reading-clock.py
var readingClock []byte

// readingPins are the canonical CI readings this provider runs unchanged, each over one window.
var readingPins = map[string]readerPin{
	"ci-reading-v18": {Profile: "ci-reading-v18", Version: "18", Filename: "ci-reading.py", SHA256: "d44a0e8e17d4aa443c112013744253fd5d1236f73be04951705db959010262d5", Source: "ci-reading.py@18"},
	"ci-reading-v23": {Profile: "ci-reading-v23", Version: "23", Filename: "ci-reading.py", SHA256: "172515a541f9d06235275bf624fd7989c357b8fcdd21f716e781f01e1fb0577d", Source: "ci-reading.py@23"},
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
	if len(m.Sources) != 0 || len(m.Reports) != 0 || m.Race != nil || m.BaseSHA != "" || m.HeadSHA != "" || !reflect.DeepEqual(m.Options, readerOptions{}) || !reflect.DeepEqual(declared, consumerBinding{}) {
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

// trainCommentsPath is the Dispatch read version 23 keeps in its cache beside GitHub's answers.
const trainCommentsPath = "/api/v1/issues/INFRA-8297/comments"

// trainLine is one line of the reduced train file: the only forms the private adapter writes.
var trainLine = regexp.MustCompile(`^(?:(READY|STACKED) #([1-9][0-9]*) ([0-9a-f]{40})|(WITHDRAW) #([1-9][0-9]*)) ([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z)$`)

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
			return fmt.Errorf("train line %d is not READY #<n> <sha> <time>, STACKED #<n> <sha> <time> or WITHDRAW #<n> <time>", i+1)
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

// readingMasks are the Dispatch keys and links the reader's own source spells, longest first. The
// public summary carries each as a marker, which the private adapter restores from the same
// embedded source.
func readingMasks(source []byte) []string {
	var masks []string
	for _, p := range []*regexp.Regexp{regexp.MustCompile(`dispatch://[^\s)\]"'` + "`" + `,]+`), regexp.MustCompile(`[A-Z]+-[0-9]+`)} {
		for _, m := range p.FindAll(source, -1) {
			masks = append(masks, string(m))
		}
	}
	slices.Sort(masks)
	masks = slices.Compact(masks)
	slices.SortStableFunc(masks, func(a, b string) int { return len(b) - len(a) })
	return masks
}

func maskMarker(i int) string { return fmt.Sprintf("[[mask %d]]", i) }

// maskLine replaces each of the reader's own Dispatch keys and links in a printed line by its marker.
func maskLine(line string, masks []string) string {
	for i, m := range masks {
		line = strings.ReplaceAll(line, m, maskMarker(i))
	}
	return line
}

func unmaskLine(line string, masks []string) string {
	for i := len(masks) - 1; i >= 0; i-- {
		line = strings.ReplaceAll(line, maskMarker(i), masks[i])
	}
	return line
}

// readingSummary is the public, Dispatch-key-free summary of one reading: every line the reader
// printed, its own Dispatch citations masked, and the window's merges into main.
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

// runReading runs one pinned reading over the manifest's window. proof runs it in Actions with
// the job's own token; diagnose replays a recorded gh session under the clock it froze; record
// runs it live in the issue pod and records every gh call, and the Dispatch read when no train
// lines are bound, into sessionPath.
func runReading(ctx context.Context, mode string, m *proofManifest, capturesPath, sessionPath, scratch string, r *invocation) (int, error) {
	pin := readingPins[m.Profile]
	source := readingSources[m.Profile]
	if err := validateReader(pin, source); err != nil {
		return 1, err
	}
	work := filepath.Join(scratch, "reading")
	bin := filepath.Join(work, "bin")
	cache := filepath.Join(work, "cache")
	for _, d := range []string{work, bin, cache} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return 1, err
		}
	}
	script := filepath.Join(work, pin.Filename)
	clock := filepath.Join(work, "reading-clock.py")
	if err := errors.Join(writePrivate(script, source), writePrivate(clock, readingClock)); err != nil {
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
	// Version 23 asks Dispatch for the train's lines; the public reading reads none, and says so
	// the same way in proof and diagnose.
	refuse := "#!/bin/sh\necho 'the public reading reads no Dispatch' >&2\nexit 1\n"
	shims := map[string]string{"dispatch": refuse}
	path := "PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")
	gh := "gh"
	var env []string
	summary := readingSummary{Profile: m.Profile, Reader: pin, Arguments: m.Reading.arguments(), Merges: []windowMerge{}}
	switch mode {
	case "proof":
		// The reading's gh calls are the job's own: its token goes to gh alone.
		env = append(childEnv(path), "GH_TOKEN="+os.Getenv("GITHUB_TOKEN"))
	case "diagnose":
		index := filepath.Join(work, "session")
		frozen, identity, err := indexSession(captures["gh-session"], index)
		if err != nil {
			return 1, fmt.Errorf("gh session %s: %w", captures["gh-session"], err)
		}
		summary.Clock, summary.Recording = frozen, &identity
		r.Files = append(r.Files, identity)
		shims["gh"] = fmt.Sprintf("#!/bin/sh\nexec '%s' replay-call gh \"$@\"\n", self)
		gh = filepath.Join(bin, "gh")
		env = append(childEnv(path), "CI_READING_NOW="+frozen, "CI_READING_SESSION="+index)
	case "record":
		frozen := time.Now().UTC().Format("2006-01-02T15:04:05Z")
		summary.Clock = frozen
		recording := []string{"CI_READING_NOW=" + frozen, "CI_READING_RECORDING=" + sessionPath, "CI_READING_RECORD_STATE=" + filepath.Join(work, "record")}
		tools := []string{"gh"}
		if m.Reading.TrainLines == nil {
			tools = append(tools, "dispatch")
		}
		for _, tool := range tools {
			real, err := exec.LookPath(tool)
			if err != nil {
				return 1, err
			}
			shims[tool] = fmt.Sprintf("#!/bin/sh\nexec '%s' record-call %s \"$@\"\n", self, tool)
			recording = append(recording, "CI_READING_REAL_"+strings.ToUpper(tool)+"="+real)
		}
		gh = filepath.Join(bin, "gh")
		line, err := json.Marshal(sessionCall{Tool: "clock", Now: frozen})
		if err != nil {
			return 1, err
		}
		f, err := os.OpenFile(sessionPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return 2, fmt.Errorf("record needs a new session file: %w", err)
		}
		_, err = f.Write(append(line, '\n'))
		if err := errors.Join(err, f.Close()); err != nil {
			return 1, err
		}
		// The pod's own gh and dispatch keep the credentials they read from the environment.
		env = append(append(os.Environ(), path), recording...)
	}
	for tool, content := range shims {
		if err := writeShim(filepath.Join(bin, tool), content); err != nil {
			return 1, err
		}
	}
	if t := m.Reading.TrainLines; t != nil {
		var content []byte
		if mode == "proof" {
			content, err = manifestBlob(ctx, scratch, r.SourceCommit, t.Path)
		} else {
			content, err = os.ReadFile(captures[t.Path])
		}
		if err != nil {
			return 1, fmt.Errorf("train lines: %w", err)
		}
		if digest := fmt.Sprintf("%x", sha256.Sum256(content)); digest != t.SHA256 || int64(len(content)) != t.Bytes {
			return 1, fmt.Errorf("train lines: expected %s/%d, actual %s/%d", t.SHA256, t.Bytes, digest, len(content))
		}
		answer, err := trainCache(content)
		if err != nil {
			return 1, fmt.Errorf("train lines: %w", err)
		}
		name := filepath.Join(cache, fmt.Sprintf("%x.json", sha1.Sum([]byte("dispatch\n"+trainCommentsPath))))
		if err := writePrivate(name, answer); err != nil {
			return 1, err
		}
		summary.TrainLines, summary.TrainLineCount = t, bytes.Count(content, []byte("\n"))
	}
	python, err := exec.CommandContext(ctx, "python3", "-I", "-c", "import sys; print(sys.version.split()[0])").Output()
	if err != nil {
		return 1, fmt.Errorf("python3: %w", err)
	}
	summary.Python = strings.TrimSpace(string(python))
	args := append([]string{"python3", "-I", clock, script}, summary.Arguments...)
	args = append(args, "--cache-dir", cache)
	r.Readers, r.Arguments = []readerPin{pin}, append(append([]string{"python3", "-I", "reading-clock.py", pin.Filename}, summary.Arguments...), "--cache-dir", "<private scratch>")
	if err := r.save(); err != nil {
		return 1, err
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = work, env, &stdout, &stderr
	runErr := cmd.Run()
	status := 0
	var exit *exec.ExitError
	switch {
	case runErr == nil:
	case errors.As(runErr, &exit) && exit.ExitCode() >= 0:
		status = exit.ExitCode()
	default:
		return -1, fmt.Errorf("reading did not run: %w", runErr)
	}
	summary.ExitCode, summary.State = status, readingState(status)
	masks := readingMasks(source)
	if summary.Report, err = maskOutput("report", stdout.String(), masks); err != nil {
		return status, err
	}
	if summary.Stderr, err = maskOutput("stderr", stderr.String(), masks); err != nil {
		return status, err
	}
	if len(summary.Report) > 0 {
		if h := readingHeader.FindStringSubmatch(summary.Report[0]); h != nil {
			summary.WindowStart, summary.WindowEnd = h[1], h[2]
		} else if status == 0 {
			return status, fmt.Errorf("the reading's first line names no window")
		}
	}
	if status == 0 {
		if summary.Merges, err = windowMerges(ctx, gh, env, summary.WindowStart, summary.WindowEnd); err != nil {
			return status, fmt.Errorf("the window's merges into main: %w", err)
		}
	}
	content, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		return status, err
	}
	report := []byte(strings.Join(summary.Report, "\n") + "\n")
	if err := errors.Join(
		writePrivate(filepath.Join(r.output, "reading.json"), append(content, '\n')),
		writePrivate(filepath.Join(r.output, "report.txt"), report),
		writePrivate(filepath.Join(r.output, "reader.stderr"), []byte(strings.Join(summary.Stderr, "\n")+"\n")),
	); err != nil {
		return status, err
	}
	return status, r.inventory("reading-summary", "", "reading.json", filepath.Join(r.output, "reading.json"))
}

// readingCaptures reads the local inputs of a diagnostic or a recording: diagnose names the
// recorded gh session, and each mode but proof names the local file of the bound train lines.
func readingCaptures(mode string, m *proofManifest, capturesPath, output string) (map[string]string, error) {
	var want []string
	if mode == "diagnose" {
		want = append(want, "gh-session")
	}
	if t := m.Reading.TrainLines; t != nil && mode != "proof" {
		want = append(want, t.Path)
	}
	if len(want) == 0 && capturesPath == "" {
		return nil, nil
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

// maskOutput masks the reader's own Dispatch citations in each printed line, and refuses the
// whole reading when any other issue key or Dispatch link is left: nothing of it is published.
func maskOutput(name, raw string, masks []string) ([]string, error) {
	lines := []string{}
	if raw == "" {
		return lines, nil
	}
	for i, line := range strings.Split(strings.TrimSuffix(raw, "\n"), "\n") {
		masked := maskLine(line, masks)
		if kind := publicLeak(masked, "an issue key", "a Dispatch link"); kind != "" {
			return nil, fmt.Errorf("the reading's %s line %d holds %s that is not one of the reader's own citations; nothing is published", name, i+1, kind)
		}
		lines = append(lines, masked)
	}
	return lines, nil
}

func writeShim(name, content string) error {
	if err := os.WriteFile(name, []byte(content), 0o700); err != nil {
		return err
	}
	return os.Chmod(name, 0o700)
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
// the recorded session, from which a diagnose replays it.
func record(tool string, argv []string) int {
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
	n, err := nextOccurrence(state, callKey(tool, argv))
	if err != nil {
		fmt.Fprintln(os.Stderr, "record:", err)
		return 1
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(real, argv...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, &stdout, &stderr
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
	line, err := json.Marshal(sessionCall{Tool: tool, Argv: argv, Occurrence: n, Exit: exit,
		Stdout: base64.StdEncoding.EncodeToString(stdout.Bytes()), Stderr: base64.StdEncoding.EncodeToString(stderr.Bytes())})
	if err == nil {
		err = withLock(state, func() error {
			f, err := os.OpenFile(session, os.O_APPEND|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			_, err = f.Write(append(line, '\n'))
			return errors.Join(err, f.Close())
		})
	}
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
		if err != nil {
			fmt.Fprintln(os.Stderr, "replay:", err)
			return 1
		}
		out.to.Write(b)
	}
	return c.Exit
}

// windowMerge is one pull request merged into main inside the reading's window.
type windowMerge struct {
	Number   int64  `json:"number"`
	MergedAt string `json:"merged_at"`
}

const mergedSearch = `query($q:String!,$after:String){search(query:$q,type:ISSUE,first:100,after:$after){issueCount pageInfo{hasNextPage endCursor} nodes{... on PullRequest{number mergedAt baseRefName}}}}`

// windowMerges lists the pull requests merged into main in [start, end), by day slices halved
// while a slice holds more than the 1,000 results GitHub's search returns. The consumer's
// concurrent CI changes are checked against it.
func windowMerges(ctx context.Context, gh string, env []string, start, end string) ([]windowMerge, error) {
	from, err := time.Parse(time.RFC3339, start)
	if err != nil {
		return nil, err
	}
	to, err := time.Parse(time.RFC3339, end)
	if err != nil {
		return nil, err
	}
	got := make(map[int64]string)
	var walk func(a, b time.Time) error
	walk = func(a, b time.Time) error {
		q := fmt.Sprintf("repo:%s is:pr is:merged base:main merged:%s..%s", proofRepository, a.Format(time.RFC3339), b.Format(time.RFC3339))
		after := ""
		for {
			args := []string{"api", "graphql", "-f", "query=" + mergedSearch, "-f", "q=" + q}
			if after != "" {
				args = append(args, "-f", "after="+after)
			}
			cmd := exec.CommandContext(ctx, gh, args...)
			cmd.Env = env
			out, err := cmd.Output()
			if err != nil {
				return fmt.Errorf("gh api graphql: %w", err)
			}
			var s struct {
				Data struct {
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
			if s.Data.Search.IssueCount > 1000 && b.Sub(a) > 10*time.Minute {
				mid := a.Add(b.Sub(a) / 2).Truncate(time.Second)
				return errors.Join(walk(a, mid), walk(mid, b))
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
