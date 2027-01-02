package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

const (
	loadtestFilePrefix  = "loadtest-file"
	loadtestFilesPrefix = "loadtest-files"
)

const jobFileChunkBytes = 48 * 1024

func runJobFiles(args []string) error {
	fs := newCommandFlagSet("job-files", "", "")
	step := fs.String("step", "", "the step directory holding the named files (required without -tree)")
	run := fs.String("run", "", "the run id every framed line carries (required)")
	tree := fs.String("tree", "", "in place of -step and names: the directory whose files are written, every one below it")
	prefix := fs.String("prefix", "", "with -tree: what each file's name begins with, before its path below the directory (required)")
	held := fs.String("held", "", "with -tree: a file of framed lines ('-' is standard input) whose whole files the log holds already")
	maxBytes := fs.Int64("max-bytes", 0, "with -tree: the most bytes of files to write (required)")
	maxTime := fs.Duration("max-time", 0, "with -tree: how long to go on taking files (required)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen job-files -step <step dir> -run <id> <name>...")
		_, _ = fmt.Fprintln(fs.Output(), "       loadgen job-files -tree <dir> -prefix <name> -max-bytes <n> -max-time <d> -run <id> [-held <file>]")
		_, _ = fmt.Fprintln(fs.Output(), "Writes each named step file to standard output as framed lines Cloud Logging keeps whole: a")
		_, _ = fmt.Fprintln(fs.Output(), "header 'loadtest-file <run> <name> begin <bytes> <sha256> <chunks>', then one")
		_, _ = fmt.Fprintf(fs.Output(), "'loadtest-file <run> <name> <i>/<n> <base64>' per %d KiB, then 'loadtest-file <run> <name> end'.\n", jobFileChunkBytes/1024)
		_, _ = fmt.Fprintln(fs.Output(), "The last line, 'loadtest-files <run> <name>...', names every file, so that a log that lost its first lines is told from a whole one.")
		_, _ = fmt.Fprintln(fs.Output(), "A name outside the step directory is refused, so no credential leaves the step.")
		_, _ = fmt.Fprintf(fs.Output(), "With -tree it writes the files below a directory, the smallest first, as <prefix>/<path>, then\n<prefix>/%s: every file with its bytes and,\n", jobTreeListFile)
		_, _ = fmt.Fprintln(fs.Output(), "where it was not written, held_as (the name under which the log holds the same bytes) or left_out")
		_, _ = fmt.Fprintln(fs.Output(), "(why: a bound, or a file that could not be read). A file left out is no failure; it is named on")
		_, _ = fmt.Fprintln(fs.Output(), "standard error too.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if *run == "" {
		return errors.New("-run is required: the run id every framed line carries")
	}
	if *tree != "" {
		_, prefixErr := stepFilePath(".", *prefix)
		switch {
		case *step != "":
			return errors.New("-step and -tree are refused together: the named files of a step, or every file below a directory")
		case fs.NArg() > 0:
			return fmt.Errorf("unexpected argument %q: -tree writes every file below its directory", fs.Arg(0))
		case prefixErr != nil:
			return fmt.Errorf("-prefix: %w", prefixErr)
		case *maxBytes <= 0:
			return fmt.Errorf("-max-bytes must be above 0, not %d", *maxBytes)
		case *maxTime <= 0:
			return fmt.Errorf("-max-time must be above 0, not %s", *maxTime)
		}
		return writeJobTree(os.Stdout, newLogger("job-files"), jobTree{dir: *tree, prefix: *prefix, run: *run, heldFile: *held, maxBytes: *maxBytes, maxTime: *maxTime})
	}
	switch {
	case *prefix != "" || *held != "" || *maxBytes != 0 || *maxTime != 0:
		return errors.New("-prefix, -held, -max-bytes and -max-time belong to -tree")
	case *step == "":
		return errors.New("-step is required: the step directory holding the files")
	case fs.NArg() == 0:
		return errors.New("name at least one file of the step to write")
	}
	w := bufio.NewWriterSize(os.Stdout, 1<<20)
	if err := frameStepFiles(w, *step, *run, fs.Args()); err != nil {
		return err
	}
	return w.Flush()
}

func frameStepFiles(w io.Writer, step, run string, names []string) error {
	for _, name := range names {
		if err := frameStepFile(w, step, run, name); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(w, "%s %s %s\n", loadtestFilesPrefix, run, strings.Join(names, " "))
	return err
}

func frameStepFile(w io.Writer, step, run, name string) error {
	path, err := stepFilePath(step, name)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return frameFile(w, run, name, b, sha256Hex(b))
}

func frameFile(w io.Writer, run, name string, b []byte, sum string) error {
	chunks := (len(b) + jobFileChunkBytes - 1) / jobFileChunkBytes
	if _, err := fmt.Fprintf(w, "%s %s %s begin %d %s %d\n", loadtestFilePrefix, run, name, len(b), sum, chunks); err != nil {
		return err
	}
	for i := range chunks {
		start := i * jobFileChunkBytes
		end := min(start+jobFileChunkBytes, len(b))
		if _, err := fmt.Fprintf(w, "%s %s %s %d/%d %s\n", loadtestFilePrefix, run, name, i+1, chunks, base64.StdEncoding.EncodeToString(b[start:end])); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(w, "%s %s %s end\n", loadtestFilePrefix, run, name)
	return err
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
	project := fs.String("project", "", "the Google project that the Job ran in (required)")
	view := fs.String("view", "", "the log view that holds the Job's log, projects/<p>/locations/<l>/buckets/<b>/views/<v> (required)")
	namespace := fs.String("namespace", "", "the Job pod's namespace (required)")
	job := fs.String("job", "", "the Job's name, which labels.\"k8s-pod/job-name\" carries (required)")
	run := fs.String("run", "", "the run id the framed lines carry (required)")
	fromFlag := fs.String("from", "", "the start of the time range to read, RFC3339 (required)")
	toFlag := fs.String("to", "", "the end of the time range to read, RFC3339 (required)")
	out := fs.String("out", "", "the directory the reassembled files are written to (required)")
	loggingAPI := fs.String("logging-api", loggingBase, "Cloud Logging's base URL, for a test server")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen job-files-fetch -project <p> -view <view> -namespace <ns> -job <name> -run <id> -from <t> -to <t> -out <dir>")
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
		return errors.New("-project is required: the Google project that the Job ran in")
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
	if err := loggingViewGiven(*view); err != nil {
		return err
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
	return fetchJobFiles(ctx, *loggingAPI, tokens, pacing, *view, *namespace, *job, *run, from, to, *out)
}

func fetchJobFiles(ctx context.Context, loggingAPI string, tokens oauth2.TokenSource, pacing loggingPacing, view, namespace, job, run string, from, to time.Time, out string) error {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	client := &http.Client{Timeout: 2 * time.Minute}
	lr := &loggingReader{client: client, base: loggingAPI, tokens: tokens, views: []string{view}, pacing: pacing}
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
	if lr.lines == 0 {
		return lr.noLine(ctx, view, fmt.Sprintf("the Job %s for the run %s from %s to %s", job, run, from.UTC().Format(time.RFC3339), to.UTC().Format(time.RFC3339)))
	}
	files, refused := asm.assemble()
	logger := newLogger("job-files-fetch")
	written, outside, err := writeJobFiles(out, files)
	if err != nil {
		return err
	}
	refused = append(refused, outside...)
	logger.Printf("read %d pages, %d lines; wrote %d files (%s)", lr.pages, lr.lines, len(written), strings.Join(written, ", "))
	if len(refused) > 0 {
		sort.Strings(refused)
		return &jobFilesNotWholeError{refused: refused}
	}
	return nil
}

func writeJobFiles(out string, files map[string][]byte) (written, refused []string, err error) {
	for _, name := range sortedKeys(files) {
		path, perr := stepFilePath(out, name)
		if perr != nil {
			refused = append(refused, fmt.Sprintf("%s: %v", name, perr))
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, nil, err
		}
		if err := os.WriteFile(path, files[name], 0o644); err != nil {
			return nil, nil, err
		}
		written = append(written, name)
	}
	return written, refused, nil
}

// jobFilesOfLog writes the files that a Job framed into its own log. A kubelet serves a container's
// newest log file alone, so a long log comes with its first lines gone: all files are whole, or none
// is written.
func jobFilesOfLog(log, run, out string) error {
	asm := newFileAssembler()
	var named []string
	for line := range strings.Lines(log) {
		asm.line(run, line)
		if f := strings.Fields(line); len(f) > 2 && f[0] == loadtestFilesPrefix && f[1] == run {
			named = append(named, f[2:]...)
		}
	}
	if len(named) == 0 {
		return fmt.Errorf("it has no line '%s %s <name>...', which names the files: it is cut, or the Job wrote none", loadtestFilesPrefix, run)
	}
	files, refused := asm.assemble()
	for _, name := range named {
		if asm.files[name] == nil {
			refused = append(refused, name+": no line of it")
		}
		if _, err := stepFilePath(out, name); err != nil {
			refused = append(refused, fmt.Sprintf("%s: %v", name, err))
		}
	}
	if len(refused) > 0 {
		sort.Strings(refused)
		return &jobFilesNotWholeError{refused: refused}
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	_, refused, err := writeJobFiles(out, files)
	if err == nil && len(refused) > 0 {
		err = &jobFilesNotWholeError{refused: refused}
	}
	return err
}

type jobFilesNotWholeError struct{ refused []string }

func (e *jobFilesNotWholeError) Error() string {
	return fmt.Sprintf("%d of the Job's files could not be reassembled: %s", len(e.refused), strings.Join(e.refused, "; "))
}

func onlyHandedOverLacks(err error) bool {
	var e *jobFilesNotWholeError
	return errors.As(err, &e) && !slices.ContainsFunc(e.refused, func(file string) bool {
		return !strings.HasPrefix(file, "steps/") && !strings.HasPrefix(file, "steps-job/")
	})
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
