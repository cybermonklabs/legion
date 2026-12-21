package upkeeptest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

// CopyOptions are what the production-shaped copy is built and written to from: the port of the
// copy measurement's harness under scripts/e2e/index-upkeep-copy, run with python3.
type CopyOptions struct {
	Root string // the checkout root
	Dir  string // the run's evidence directory
	// LibPQ names the copy's database to the Python children by libpq's own variables (PGHOST,
	// PGPORT, PGUSER, PGPASSWORD, PGDATABASE, PGSSLMODE), so no connection string is on a command line.
	LibPQ map[string]string
	// Path and TempDir are the PATH and TMPDIR the Python children run with, which the driver reads
	// from its own environment and hands over: a file under internal/dispatch reads no environment of
	// its own (textcheck's TestNoReaderBypassesTheSettingsTable).
	Path, TempDir string
	LiveRows      int
	Parts         int    // setup.py's load and update sessions
	SetupMemory   string // setup.py's own maintenance_work_mem for its builds (SETUP_MWM)
	// Migrated builds the copy in the embeddings table the server's migrations made, with every index
	// they made (setup.py's SETUP_TABLE=migrated), rather than in schema.sql's table.
	Migrated bool
	Output   io.Writer
}

func (o CopyOptions) port() string { return filepath.Join(o.Root, "scripts/e2e/index-upkeep-copy") }

// command is python3 running one file of the port, its output to <Dir>/<label>.log and to Output,
// in a process group of its own, which the end of ctx kills whole: setup.py's load runs in
// processes of its own.
func (o CopyOptions) command(ctx context.Context, label string, args ...string) (*exec.Cmd, *os.File, error) {
	log, err := os.OpenFile(filepath.Join(o.Dir, label+".log"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, nil, err
	}
	cmd := exec.CommandContext(ctx, "python3", args...)
	cmd.Dir = o.port()
	cmd.Env = []string{"PATH=" + o.Path, "TMPDIR=" + o.TempDir, "PYTHONUNBUFFERED=1",
		"SETUP_MWM=" + o.SetupMemory}
	if o.Migrated {
		cmd.Env = append(cmd.Env, "SETUP_TABLE=migrated")
	}
	for key, value := range o.LibPQ {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); !errors.Is(err, syscall.ESRCH) {
			return err
		}
		return os.ErrProcessDone
	}
	out := io.Writer(log)
	if o.Output != nil {
		out = io.MultiWriter(log, o.Output)
	}
	cmd.Stdout, cmd.Stderr = out, out
	return cmd, log, nil
}

// python runs one file of the port to its end and returns its exit status's error.
func (o CopyOptions) python(ctx context.Context, label string, args ...string) error {
	cmd, log, err := o.command(ctx, label, args...)
	if err != nil {
		return err
	}
	err = cmd.Run()
	if closeErr := log.Close(); err == nil {
		err = closeErr
	}
	return err
}

// exitCode is the exit status of a child that ran and exited, or -1.
func exitCode(err error) int {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return -1
}

// BuildCopy builds the starting state with setup.py at LiveRows, then compares the copy's summary
// statistics, read from the database, with what the generator draws for that many rows
// (summary.py), and returns the comparison. A copy that differs fails copy_summary.
func BuildCopy(ctx context.Context, o CopyOptions) (json.RawMessage, error) {
	setupJSON := filepath.Join(o.Dir, "setup.json")
	// The empty DSN is libpq's: the children read the database from o.LibPQ.
	if err := o.python(ctx, "setup", "setup.py", "", strconv.Itoa(o.LiveRows), strconv.Itoa(o.Parts), setupJSON); err != nil {
		return nil, fmt.Errorf("setup.py: %w", err)
	}
	expected := filepath.Join(o.Dir, "copy-expected.json")
	read := filepath.Join(o.Dir, "copy-read.json")
	for _, step := range []struct {
		path string
		args []string
	}{
		{expected, []string{"summary.py", "expect", strconv.Itoa(o.LiveRows), setupJSON}},
		{read, []string{"summary.py", "read", "", setupJSON}},
	} {
		if err := o.capture(ctx, step.path, step.args...); err != nil {
			return nil, err
		}
	}
	verdict := filepath.Join(o.Dir, "copy-summary.json")
	err := o.capture(ctx, verdict, "summary.py", "compare", expected, read)
	raw, readErr := os.ReadFile(verdict)
	if err != nil && exitCode(err) == 1 && readErr == nil {
		return raw, failed("copy_summary", "the copy's statistics differ from the generator's: %s", raw)
	}
	if err != nil {
		return nil, err
	}
	return raw, readErr
}

// capture runs one file of the port with its standard output to path and its standard error to
// <Dir>/<path's name>.log.
func (o CopyOptions) capture(ctx context.Context, path string, args ...string) error {
	label := filepath.Base(path)
	cmd, log, err := o.command(ctx, label, args...)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		log.Close()
		return err
	}
	cmd.Stdout = file
	err = cmd.Run()
	for _, f := range []*os.File{file, log} {
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
	}
	if err != nil {
		return fmt.Errorf("%v: %w", args, err)
	}
	return nil
}

// Background is one file of the port running beside the run, writer.py or sampler.py, which stops
// when its stop file exists.
type Background struct {
	Dir      string
	stopFile string
	cmd      *exec.Cmd
	log      *os.File
	done     chan struct{}
	err      error
}

func (o CopyOptions) background(ctx context.Context, label, dir, stopFile string, args ...string) (*Background, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	cmd, log, err := o.command(ctx, label, args...)
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		log.Close()
		return nil, err
	}
	b := &Background{Dir: dir, stopFile: stopFile, cmd: cmd, log: log, done: make(chan struct{})}
	go func() { b.err = cmd.Wait(); close(b.done) }()
	return b, nil
}

// StartWriter starts writer.py at mix and scale, its evidence (writer.jsonl, stmts.tsv) in <Dir>/<label>.
func StartWriter(ctx context.Context, o CopyOptions, label, mix string, scale float64) (*Background, error) {
	dir := filepath.Join(o.Dir, label)
	return o.background(ctx, label, dir, filepath.Join(dir, "stop"), "writer.py", "", dir, mix, strconv.FormatFloat(scale, 'f', -1, 64))
}

// StartSampler starts sampler.py, which reads the database's counters, progress views and backends
// every 5 s into <Dir>/<label>/samples.jsonl. The scratch server's data directory is not on this
// host, so its disk and write-ahead-log readings stay empty there; the run reads those through SQL.
func StartSampler(ctx context.Context, o CopyOptions, label string) (*Background, error) {
	dir := filepath.Join(o.Dir, label)
	samples := filepath.Join(dir, "samples.jsonl")
	return o.background(ctx, label, dir, samples+".stop", "sampler.py", "", "/nonexistent-data-directory", samples)
}

// Exited reports a child that ended before Stop asked it to, with its exit.
func (b *Background) Exited() (bool, error) {
	select {
	case <-b.done:
		return true, b.err
	default:
		return false, nil
	}
}

// Stop asks the child to stop through its stop file and waits for its exit, which follows its last
// statements.
func (b *Background) Stop() error {
	err := os.WriteFile(b.stopFile, nil, 0600)
	if err == nil {
		select {
		case <-b.done:
			err = b.err
		case <-time.After(5 * time.Minute):
			_ = b.cmd.Cancel()
			<-b.done
			err = fmt.Errorf("%s did not stop within 5 minutes of its stop file", b.cmd.Args[1])
		}
	}
	if closeErr := b.log.Close(); err == nil {
		err = closeErr
	}
	return err
}

// WriterRates judges a stopped writer's last window seconds with rates.py: each class offered its
// rate and committed every row it offered, or the run fails writer_rates.
func WriterRates(ctx context.Context, o CopyOptions, w *Background, mix string, scale float64, window time.Duration) (json.RawMessage, error) {
	path := filepath.Join(o.Dir, filepath.Base(w.Dir)+"-rates.json")
	err := o.capture(ctx, path, "rates.py", w.Dir, mix, strconv.FormatFloat(scale, 'f', -1, 64),
		strconv.FormatFloat(window.Seconds(), 'f', -1, 64))
	raw, readErr := os.ReadFile(path)
	if err != nil && exitCode(err) == 1 && readErr == nil {
		return raw, failed("writer_rates", "the writer did not reach its rates: %s", raw)
	}
	if err != nil {
		return nil, err
	}
	return raw, readErr
}
