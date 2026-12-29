package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

const loadtestFilePrefix = "loadtest-file"

const jobFileChunkBytes = 48 * 1024

func runJobFiles(args []string) error {
	fs := newCommandFlagSet("job-files", "", "")
	step := fs.String("step", "", "the step directory holding the files (required)")
	run := fs.String("run", "", "the run id every framed line carries (required)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen job-files -step <step dir> -run <id> <name>...")
		_, _ = fmt.Fprintln(fs.Output(), "Writes each named step file to standard output as framed lines Cloud Logging keeps whole: a")
		_, _ = fmt.Fprintln(fs.Output(), "header 'loadtest-file <run> <name> begin <bytes> <sha256> <chunks>', then one")
		_, _ = fmt.Fprintf(fs.Output(), "'loadtest-file <run> <name> <i>/<n> <base64>' per %d KiB, then 'loadtest-file <run> <name> end'.\n", jobFileChunkBytes/1024)
		_, _ = fmt.Fprintln(fs.Output(), "A name outside the step directory is refused, so no credential leaves the step.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case *step == "":
		return errors.New("-step is required: the step directory holding the files")
	case *run == "":
		return errors.New("-run is required: the run id every framed line carries")
	case fs.NArg() == 0:
		return errors.New("name at least one file of the step to write")
	}
	w := bufio.NewWriterSize(os.Stdout, 1<<20)
	for _, name := range fs.Args() {
		if err := frameStepFile(w, *step, *run, name); err != nil {
			return err
		}
	}
	return w.Flush()
}

func frameStepFile(w io.Writer, step, run, name string) error {
	if filepath.Base(name) == outboxOldestFile {
		return errors.New("private oldest-owner JSONL stays in the run artifacts")
	}
	path, err := stepFilePath(step, name)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	b, err = publicStepFile(name, b)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(b)
	chunks := (len(b) + jobFileChunkBytes - 1) / jobFileChunkBytes
	if _, err := fmt.Fprintf(w, "%s %s %s begin %d %s %d\n", loadtestFilePrefix, run, name, len(b), hex.EncodeToString(sum[:]), chunks); err != nil {
		return err
	}
	for i := range chunks {
		start := i * jobFileChunkBytes
		end := min(start+jobFileChunkBytes, len(b))
		if _, err := fmt.Fprintf(w, "%s %s %s %d/%d %s\n", loadtestFilePrefix, run, name, i+1, chunks, base64.StdEncoding.EncodeToString(b[start:end])); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(w, "%s %s %s end\n", loadtestFilePrefix, run, name)
	return err
}

func publicStepFile(name string, b []byte) ([]byte, error) {
	switch filepath.Base(name) {
	case attributionPassesFile:
		var r attributionPassesRecord
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, errors.New("invalid private attribution record")
		}
		return json.Marshal(publicAttribution(r))
	case judgeInputFile:
		var j judgeInputJSON
		if err := json.Unmarshal(b, &j); err != nil {
			return nil, errors.New("invalid judge input")
		}
		j.OutboxOldest = publicOutboxOldest(j.OutboxOldest)
		if j.AttributionPasses != nil {
			r := publicAttribution(*j.AttributionPasses)
			j.AttributionPasses = &r
		}
		return json.Marshal(j)
	default:
		return b, nil
	}
}

func publicOutboxOldest(readings []outboxOldestRead) []outboxOldestRead {
	out := make([]outboxOldestRead, 0, len(readings))
	for _, r := range readings {
		if r.Owner != nil {
			r.Owner = new("present")
		}
		if r.Error != nil {
			if *r.Error == "timeout" || strings.Contains(*r.Error, "deadline exceeded") {
				r.Error = new("timeout")
			} else {
				r.Error = new("unavailable")
			}
		}
		destinations := make([]outboxOldestDestination, 0, len(r.Destinations))
		for _, d := range r.Destinations {
			destinations = append(destinations, outboxOldestDestination{Kind: d.Kind})
		}
		r.Destinations = destinations
		out = append(out, r)
	}
	return out
}

var publicACKFragment = regexp.MustCompile(`^(?:` + strings.Join([]string{
	`the pass has no complete event-id list`,
	`the pass's event-id list is not distinct and increasing`,
	`a sent batch line has no valid first_id and last_id, so its pass membership is unknown`,
	`a sent batch has invalid first_id/last_id`,
	`the sent batch line has no valid (?:first_id|last_id|sent|published|commit_to_ack_sent_stamped|commit_to_ack_unstamped|max_commit_to_ack_ms|max_commit_to_ack_id|commit_to_ack_before_commit_gap_ms)`,
	`the sent batch line has no valid commit_to_ack_before_commit_ids`,
	`the sent batch line has no (?:max_commit_to_ack_ms measurement|sent count|commit_to_ack_sent_stamped count)`,
	`the sent batch includes events without commit stamps`,
	`sent=[0-9]+ over span [0-9]+–[0-9]+ does not prove membership of every event in that span`,
	`published=-?[0-9]+ does not establish publication of the [0-9]+ sent events`,
	`only [0-9]+ of [0-9]+ sent events are stamped and published`,
	`distinct sent batches overlap at event [0-9]+`,
	`their acknowledgements cannot be assigned once`,
	`maximum event [0-9]+ is outside its sent span [0-9]+–[0-9]+`,
	`maximum event [0-9]+ is not in the pass`,
	`its own events' maximum is unknown`,
	`the intersecting sent batches include [0-9]+ events? without a commit stamp when acknowledged`,
	`their pass membership and timing are unknown`,
	`sent batch evidence proves acknowledgements for [0-9]+ of [0-9]+ events of the pass`,
	`the sent batch has invalid compact ID ranges`,
	`the sent batch membership count overflows`,
	`the sent batch membership overlaps or is outside first_id/last_id`,
	`the four membership cardinalities do not sum to published`,
	`the maximum does not identify an event in timed_ids`,
	`the maximum has no timed_ids population`,
	`invalid commit_to_ack_before_commit_ids`,
	`commit_to_ack_before_commit_ids is not a subset of unstamped_ids`,
	`event [0-9]+ is (?:unstamped|unacked|absent from published membership)`,
	`maximum event [0-9]+ is outside the pass and exceeds 1 s`,
	`no positive timed ACK population for the pass`,
	`incomplete acknowledgement evidence`,
}, `|`) + `)$`)

func publicACKReason(reason string) string {
	for _, fragment := range strings.Split(reason, "; ") {
		if fragment != "" && !publicACKFragment.MatchString(fragment) {
			return "incomplete acknowledgement evidence"
		}
	}
	return reason
}

func publicAttribution(r attributionPassesRecord) attributionPassesRecord {
	owners := map[string]string{}
	owner := func(key string) string {
		if key == "" {
			return ""
		}
		if _, ok := owners[key]; !ok {
			owners[key] = fmt.Sprintf("owner-%d", len(owners)+1)
		}
		return owners[key]
	}
	r.Passes = append([]attributionPass(nil), r.Passes...)
	for i := range r.Passes {
		r.Passes[i].LargestLane.Owner = owner(r.Passes[i].LargestLane.Owner)
		r.Passes[i].AckUnmeasured = publicACKReason(r.Passes[i].AckUnmeasured)
	}
	r.Commits = append([]attributionCommit(nil), r.Commits...)
	for i := range r.Commits {
		r.Commits[i].Owner = owner(r.Commits[i].Owner)
	}
	if r.Staging != nil {
		staging := *r.Staging
		staging.Issue = owner(staging.Issue)
		r.Staging = &staging
	}
	if r.CommitUnmeasured != "" {
		r.CommitUnmeasured = "immutable commit capture unavailable"
	}
	return r
}

func stepFilePath(dir, name string) (string, error) {
	switch {
	case name == "":
		return "", errors.New("an empty file name")
	case strings.ContainsAny(name, " \t\r\n"):
		return "", fmt.Errorf("the name %q holds whitespace: a framed name is one token", name)
	case filepath.IsAbs(name):
		return "", fmt.Errorf("the name %q is absolute: a name is a file inside the step directory", name)
	}
	full := filepath.Join(dir, filepath.Clean(name))
	rel, err := filepath.Rel(dir, full)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("the name %q is outside the step directory", name)
	}
	return full, nil
}

func runJobFilesFetch(args []string) error {
	return jobFilesFetchCommand(context.Background(), args, googleTokenSource, loggingQuota)
}

func jobFilesFetchCommand(ctx context.Context, args []string, tokenSource func(context.Context) (oauth2.TokenSource, error), pacing loggingPacing) error {
	fs := newCommandFlagSet("job-files-fetch", "", "")
	project := fs.String("project", "", "the Google project whose Cloud Logging holds the Job's log (required)")
	namespace := fs.String("namespace", "", "the Job pod's namespace (required)")
	job := fs.String("job", "", "the Job's name, which labels.\"k8s-pod/job-name\" carries (required)")
	run := fs.String("run", "", "the run id the framed lines carry (required)")
	fromFlag := fs.String("from", "", "the start of the time range to read, RFC3339 (required)")
	toFlag := fs.String("to", "", "the end of the time range to read, RFC3339 (required)")
	out := fs.String("out", "", "the directory the reassembled files are written to (required)")
	loggingAPI := fs.String("logging-api", loggingBase, "Cloud Logging's base URL, for a test server")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen job-files-fetch -project <p> -namespace <ns> -job <name> -run <id> -from <t> -to <t> -out <dir>")
		_, _ = fmt.Fprintln(fs.Output(), "Reads the Job pod's container entries from Cloud Logging, reassembles each framed file, and")
		_, _ = fmt.Fprintln(fs.Output(), "writes it to -out; a file with a missing chunk, a wrong byte count or a wrong sha256 is refused by name.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *project == "":
		return errors.New("-project is required: the Google project whose Cloud Logging holds the Job's log")
	case *namespace == "":
		return errors.New("-namespace is required: the Job pod's namespace")
	case *job == "":
		return errors.New("-job is required: the Job's name")
	case *run == "":
		return errors.New("-run is required: the run id the framed lines carry")
	case *fromFlag == "" || *toFlag == "":
		return errors.New("-from and -to are required: the time range to read, RFC3339")
	case *out == "":
		return errors.New("-out is required: the directory the reassembled files are written to")
	}
	from, err := time.Parse(time.RFC3339, *fromFlag)
	if err != nil {
		return fmt.Errorf("-from: %w", err)
	}
	to, err := time.Parse(time.RFC3339, *toFlag)
	if err != nil {
		return fmt.Errorf("-to: %w", err)
	}
	tokens, err := tokenSource(ctx)
	if err != nil {
		return err
	}
	return fetchJobFiles(ctx, *loggingAPI, tokens, pacing, *project, *namespace, *job, *run, from, to, *out)
}

func fetchJobFiles(ctx context.Context, loggingAPI string, tokens oauth2.TokenSource, pacing loggingPacing, project, namespace, job, run string, from, to time.Time, out string) error {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	client := &http.Client{Timeout: 2 * time.Minute}
	lr := &loggingReader{client: client, base: loggingAPI, tokens: tokens, views: []string{"projects/" + project}, pacing: pacing}
	filter := jobFilesFilter(namespace, job, run) + " " + timeFilter(from.UTC(), to.UTC())
	asm := newFileAssembler()
	if err := lr.read(ctx, filter, loggingPageSize, func(entries []loggingEntry) bool {
		for _, e := range entries {
			asm.line(run, e.TextPayload)
		}
		return true
	}); err != nil {
		return err
	}
	files, refused := asm.assemble()
	logger := newLogger("job-files-fetch")
	var written []string
	for _, name := range sortedKeys(files) {
		path, perr := stepFilePath(out, name)
		if perr != nil {
			refused = append(refused, fmt.Sprintf("%s: %v", name, perr))
			continue
		}
		if err := os.WriteFile(path, files[name], 0o644); err != nil {
			return err
		}
		written = append(written, name)
	}
	logger.Printf("read %d pages, %d lines; wrote %d files (%s)", lr.pages, lr.lines, len(written), strings.Join(written, ", "))
	if len(refused) > 0 {
		sort.Strings(refused)
		return fmt.Errorf("%d of the Job's files could not be reassembled: %s", len(refused), strings.Join(refused, "; "))
	}
	return nil
}

func jobFilesFilter(namespace, job, run string) string {
	return fmt.Sprintf(`resource.type="k8s_container" resource.labels.namespace_name=%s labels."k8s-pod/job-name"=%s textPayload:%s`,
		strconv.Quote(namespace), strconv.Quote(job), strconv.Quote(loadtestFilePrefix+" "+run+" "))
}

type fileAssembler struct {
	files map[string]*assembledFile
}

type assembledFile struct {
	begun   bool
	bytes   int64
	sha256  string
	chunks  int
	data    map[int][]byte
	problem string
}

func newFileAssembler() *fileAssembler { return &fileAssembler{files: map[string]*assembledFile{}} }

func (a *fileAssembler) fileOf(name string) *assembledFile {
	f := a.files[name]
	if f == nil {
		f = &assembledFile{data: map[int][]byte{}}
		a.files[name] = f
	}
	return f
}

func setProblem(f *assembledFile, msg string) {
	if f.problem == "" {
		f.problem = msg
	}
}

func (a *fileAssembler) line(run, text string) {
	fields := strings.Fields(text)
	if len(fields) < 4 || fields[0] != loadtestFilePrefix || fields[1] != run {
		return
	}
	name := fields[2]
	f := a.fileOf(name)
	switch verb := fields[3]; verb {
	case "begin":
		if len(fields) != 7 {
			setProblem(f, "a begin header that is not 'begin <bytes> <sha256> <chunks>'")
			return
		}
		bytes, err1 := strconv.ParseInt(fields[4], 10, 64)
		chunks, err2 := strconv.Atoi(fields[6])
		if err1 != nil || err2 != nil {
			setProblem(f, "a begin header whose byte or chunk count is not a number")
			return
		}
		f.begun, f.bytes, f.sha256, f.chunks = true, bytes, fields[5], chunks
	case "end":
	default:
		if len(fields) != 5 {
			setProblem(f, "a chunk line that is not '<i>/<n> <base64>'")
			return
		}
		index, _, ok := strings.Cut(verb, "/")
		i, err := strconv.Atoi(index)
		if !ok || err != nil || i < 1 {
			setProblem(f, "a chunk line whose index is not '<i>/<n>'")
			return
		}
		chunk, err := base64.StdEncoding.DecodeString(fields[4])
		if err != nil {
			setProblem(f, fmt.Sprintf("a chunk whose base64 did not decode: %v", err))
			return
		}
		f.data[i] = chunk
	}
}

func (a *fileAssembler) assemble() (map[string][]byte, []string) {
	out := map[string][]byte{}
	var refused []string
	for _, name := range sortedKeys(a.files) {
		f := a.files[name]
		switch {
		case f.problem != "":
			refused = append(refused, fmt.Sprintf("%s: %s", name, f.problem))
			continue
		case !f.begun:
			refused = append(refused, fmt.Sprintf("%s: no begin header", name))
			continue
		}
		var buf []byte
		missing := false
		for i := 1; i <= f.chunks; i++ {
			chunk, ok := f.data[i]
			if !ok {
				refused = append(refused, fmt.Sprintf("%s: chunk %d of %d is missing", name, i, f.chunks))
				missing = true
				break
			}
			buf = append(buf, chunk...)
		}
		if missing {
			continue
		}
		if int64(len(buf)) != f.bytes {
			refused = append(refused, fmt.Sprintf("%s: reassembled %d bytes, the header said %d", name, len(buf), f.bytes))
			continue
		}
		sum := sha256.Sum256(buf)
		if got := hex.EncodeToString(sum[:]); got != f.sha256 {
			refused = append(refused, fmt.Sprintf("%s: sha256 %s, the header said %s", name, got, f.sha256))
			continue
		}
		out[name] = buf
	}
	return out, refused
}
