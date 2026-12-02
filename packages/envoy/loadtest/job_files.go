package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

// The run's two steps leave the Job's outputs in its log and read them back in the issue pod
// (dispatch://INFRA-7159/comment/05550215-58b1-4e8f-84e2-580569d06cd4, point 3). loadgen job-files
// writes a named step file to the Job's stdout as framed lines Cloud Logging keeps whole, and
// loadgen job-files-fetch reads those lines back from Cloud Logging and reassembles each file.

// loadtestFilePrefix starts every framed line, so Cloud Logging's filter and the reassembler pick
// the run's file lines out of the Job's log.
const loadtestFilePrefix = "loadtest-file"

// jobFileChunkBytes is the most bytes one chunk line carries before base64: 48 KiB, so a chunk's
// base64 (about 64 KiB) stays well inside Cloud Logging's per-entry limit and each line is one
// whole log entry.
const jobFileChunkBytes = 48 * 1024

func runJobFiles(args []string) error {
	fs := flag.NewFlagSet("job-files", flag.ExitOnError)
	step := fs.String("step", "", "the step directory holding the files (required)")
	run := fs.String("run", "", "the run id every framed line carries (required)")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: loadgen job-files -step <step dir> -run <id> <name>...")
		fmt.Fprintln(fs.Output(), "Writes each named step file to standard output as framed lines Cloud Logging keeps whole: a")
		fmt.Fprintln(fs.Output(), "header 'loadtest-file <run> <name> begin <bytes> <sha256> <chunks>', then one")
		fmt.Fprintln(fs.Output(), "'loadtest-file <run> <name> <i>/<n> <base64>' per 48 KiB, then 'loadtest-file <run> <name> end'.")
		fmt.Fprintln(fs.Output(), "A name outside the step directory is refused, so no credential leaves the step.")
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	switch {
	case *step == "":
		return errors.New("-step is required: the step directory holding the files")
	case *run == "":
		return errors.New("-run is required: the run id every framed line carries")
	case fs.NArg() == 0:
		return errors.New("name at least one file of the step to write")
	}
	w := newBufferedStdout()
	for _, name := range fs.Args() {
		if err := frameStepFile(w, *step, *run, name); err != nil {
			return err
		}
	}
	return w.Flush()
}

// newBufferedStdout buffers the framed lines so a large file is not written a syscall a line.
func newBufferedStdout() *bufferedWriter { return &bufferedWriter{w: os.Stdout} }

type bufferedWriter struct {
	w io.Writer
	b []byte
}

func (bw *bufferedWriter) Write(p []byte) (int, error) {
	bw.b = append(bw.b, p...)
	if len(bw.b) >= 1<<20 {
		return len(p), bw.Flush()
	}
	return len(p), nil
}

func (bw *bufferedWriter) Flush() error {
	if len(bw.b) == 0 {
		return nil
	}
	_, err := bw.w.Write(bw.b)
	bw.b = bw.b[:0]
	return err
}

// frameStepFile writes name's bytes to w as a begin header, one base64 chunk per jobFileChunkBytes
// and an end line, each line a whole log entry.
func frameStepFile(w io.Writer, step, run, name string) error {
	path, err := stepFilePath(step, name)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(path)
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

// stepFilePath is the absolute path of name inside the step directory, refused when name holds
// whitespace (a framed name is one token), is absolute, or points outside the step: no credential
// outside the step is ever framed.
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

// jobFilesFetchCommand is loadgen job-files-fetch with where its access tokens come from and how
// far apart its Logging reads go: the command reads with googleTokenSource at loggingQuota, a test
// with a static source and no wait.
func jobFilesFetchCommand(ctx context.Context, args []string, tokenSource func(context.Context) (oauth2.TokenSource, error), pacing loggingPacing) error {
	fs := flag.NewFlagSet("job-files-fetch", flag.ExitOnError)
	project := fs.String("project", "", "the Google project whose Cloud Logging holds the Job's log (required)")
	namespace := fs.String("namespace", "", "the Job pod's namespace (required)")
	job := fs.String("job", "", "the Job's name, which labels.\"k8s-pod/job-name\" carries (required)")
	run := fs.String("run", "", "the run id the framed lines carry (required)")
	fromFlag := fs.String("from", "", "the start of the time range to read, RFC3339 (required)")
	toFlag := fs.String("to", "", "the end of the time range to read, RFC3339 (required)")
	out := fs.String("out", "", "the directory the reassembled files are written to (required)")
	loggingAPI := fs.String("logging-api", loggingBase, "Cloud Logging's base URL, for a test server")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: loadgen job-files-fetch -project <p> -namespace <ns> -job <name> -run <id> -from <t> -to <t> -out <dir>")
		fmt.Fprintln(fs.Output(), "Reads the Job pod's container entries from Cloud Logging, reassembles each framed file, and")
		fmt.Fprintln(fs.Output(), "writes it to -out; a file with a missing chunk, a wrong byte count or a wrong sha256 is refused by name.")
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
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

// fetchJobFiles reads the Job pod's framed lines of run from Cloud Logging over [from, to),
// reassembles each file and writes it to out. A file with a missing chunk, a wrong byte count or a
// wrong sha256 is refused by name, and the rest are written. It reuses mix_logging.go's
// loggingReader (its pacing and paging).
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
	files, refused := asm.assemble(run)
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

// jobFilesFilter selects the Job pod's framed lines of one run: the container entries of the
// namespace and the Job, whose textPayload starts with "loadtest-file <run> ". The base URL comes
// from a flag (loggingBase) and the path is Logging's own v2/entries:list (loggingReader), so no
// listener route is named by a literal of this package.
func jobFilesFilter(namespace, job, run string) string {
	return fmt.Sprintf(`resource.type="k8s_container" resource.labels.namespace_name=%s labels."k8s-pod/job-name"=%s textPayload:%s`,
		strconv.Quote(namespace), strconv.Quote(job), strconv.Quote(loadtestFilePrefix+" "+run+" "))
}

// fileAssembler reassembles the run's framed files from the log's lines, which may arrive out of
// order and across pages. Each file keeps its header (bytes, sha256, chunk count) and its chunks by
// index, and a file whose lines were malformed keeps the first problem.
type fileAssembler struct {
	files map[string]*assembledFile
}

type assembledFile struct {
	begun   bool
	ended   bool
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

// line reads one framed line of run; a line of another run or not a framed line is ignored.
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
			f.problem = "a begin header that is not 'begin <bytes> <sha256> <chunks>'"
			return
		}
		bytes, err1 := strconv.ParseInt(fields[4], 10, 64)
		chunks, err2 := strconv.Atoi(fields[6])
		if err1 != nil || err2 != nil {
			f.problem = "a begin header whose byte or chunk count is not a number"
			return
		}
		f.begun, f.bytes, f.sha256, f.chunks = true, bytes, fields[5], chunks
	case "end":
		f.ended = true
	default:
		if len(fields) != 5 {
			f.problem = "a chunk line that is not '<i>/<n> <base64>'"
			return
		}
		index, _, ok := strings.Cut(verb, "/")
		i, err := strconv.Atoi(index)
		if !ok || err != nil || i < 1 {
			f.problem = "a chunk line whose index is not '<i>/<n>'"
			return
		}
		chunk, err := base64.StdEncoding.DecodeString(fields[4])
		if err != nil {
			f.problem = fmt.Sprintf("a chunk whose base64 did not decode: %v", err)
			return
		}
		f.data[i] = chunk
	}
}

// assemble is the reassembled bytes of each whole file, and one message per file refused by name:
// a file with no begin header, a missing chunk, a wrong byte count or a wrong sha256.
func (a *fileAssembler) assemble(run string) (map[string][]byte, []string) {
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
