// Command run300 sends made-up searches to a server of Dispatch in each of the three forms of search by meaning, one at a time, and writes what each took.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

var commit = "unknown"

const (
	exitUsage    = 2
	exitDatabase = 3
	exitServer   = 4
	exitForms    = 5
	exitSearches = 6
	exitWords    = 7
)

type refusal struct {
	code int
	text string
}

func (r *refusal) Error() string { return r.text }

func refuse(code int, format string, args ...any) error {
	return &refusal{code, fmt.Sprintf(format, args...)}
}

type settings struct {
	searches, out, work, server string
	pool, limit                 int
	cosine                      float64
	embedDelay, warmMost, most  time.Duration
}

const requestConnections = 4

func (s settings) searchPool() int { return s.pool - requestConnections }

type search struct {
	N      int    `json:"n"`
	Scope  string `json:"scope"`
	Q      string `json:"q"`
	Size   int    `json:"size"`
	Style  string `json:"style"`
	Narrow string `json:"narrow"`

	text, project string
	since         string
}

var forms = []string{"off", "on", "all"}

var formOrders = [][]string{
	{"off", "on", "all"}, {"on", "all", "off"}, {"all", "off", "on"},
	{"all", "on", "off"}, {"off", "all", "on"}, {"on", "off", "all"},
}

var console = io.Writer(os.Stdout)

func say(format string, args ...any) { fmt.Fprintf(console, format+"\n", args...) }

func main() {
	err := command(os.Args[1:])
	if err == nil {
		return
	}
	code := 1
	var refused *refusal
	if errors.As(err, &refused) {
		code = refused.code
	} else if errors.Is(err, context.Canceled) {
		err = errors.New("by a signal, before all searches had run")
	}
	fmt.Fprintln(os.Stderr, "run300: stopped: "+err.Error())
	os.Exit(code)
}

func command(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if len(args) == 2 && args[0] == "clean" {
		return clean(ctx, args[1])
	}
	var s settings
	flags := flag.NewFlagSet("run300", flag.ContinueOnError)
	flags.StringVar(&s.searches, "searches", "", "file of the made-up searches")
	flags.StringVar(&s.out, "out", "", "new folder for the results")
	flags.StringVar(&s.work, "work", os.TempDir(), "folder in which the server gets a temporary folder")
	flags.StringVar(&s.server, "server-bin", "/usr/local/bin/envoy-dispatch", "the server's program")
	flags.IntVar(&s.pool, "pool", 24, "DISPATCH_POOL_SIZE_SHARED of the server; searches read on all but 4 of these connections")
	flags.IntVar(&s.limit, "limit", 0, "send only the first searches of the file, 0 for all")
	flags.Float64Var(&s.cosine, "cosine", 0.80, "how near each search's vector lies to the stored vector it is made from")
	flags.DurationVar(&s.embedDelay, "embed-delay", 376*time.Millisecond, "how long the stand-in for the model takes to answer")
	flags.DurationVar(&s.warmMost, "warm-most", 15*time.Minute, "longest time of the warm-up")
	flags.DurationVar(&s.most, "most", 40*time.Minute, "longest time of the counted searches; the summary then covers those that ran")
	if err := flags.Parse(args); err != nil {
		return &refusal{exitUsage, err.Error()}
	}
	if s.searches == "" || s.out == "" || flags.NArg() != 0 || s.cosine <= 0 || s.cosine > 1 || s.pool < 9 {
		return refuse(exitUsage, "usage: run300 --searches FILE --out NEW_FOLDER [--server-bin FILE] [--work FOLDER] [--pool N, at least 9] [--limit N] [--cosine C, above 0 and at most 1] [--embed-delay D] [--warm-most D] [--most D], or run300 clean MARK")
	}
	if os.Getenv("DATABASE_URL") == "" {
		return refuse(exitUsage, "DATABASE_URL is not set")
	}
	searches, err := readSearches(s.searches, s.limit)
	if err != nil {
		return refuse(exitUsage, "the file of searches: %v", err)
	}
	if err := os.Mkdir(s.out, 0o755); err != nil {
		return refuse(exitUsage, "--out must be a new folder: %v", err)
	}
	printed, err := os.Create(filepath.Join(s.out, "console.txt"))
	if err != nil {
		return err
	}
	defer func() { _ = printed.Close() }()
	console = io.MultiWriter(os.Stdout, printed)
	return measure(ctx, s, searches)
}

func readSearches(path string, limit int) ([]*search, error) {
	text, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var searches []*search
	lines := bufio.NewScanner(bytes.NewReader(text))
	for lines.Scan() && (limit <= 0 || len(searches) < limit) {
		one := &search{}
		if err := json.Unmarshal(lines.Bytes(), one); err != nil || one.Q == "" || one.Scope != "all" && one.Scope != "one" {
			return nil, fmt.Errorf("line %d is not a search", len(searches)+1)
		}
		searches = append(searches, one)
	}
	if len(searches) == 0 {
		return nil, errors.New("it holds no search")
	}
	return searches, lines.Err()
}

func measure(ctx context.Context, s settings, searches []*search) (failed error) {
	began := time.Now()
	random := make([]byte, 4)
	_, _ = rand.Read(random)
	mark := "run300/" + hex.EncodeToString(random)
	say("run300 at commit %s, %d searches in %d forms, mark %s", commit, len(searches), len(forms), mark)

	db, err := openDatabase(ctx)
	if err != nil {
		return refuse(exitDatabase, "%v", err)
	}
	defer db.close()
	model, err := db.check(ctx)
	if err != nil {
		return err
	}
	vectors, err := db.fill(ctx, searches, model, s.cosine)
	if err != nil {
		return err
	}
	before, err := db.tables(ctx)
	if err != nil {
		return err
	}
	embedder, err := startEmbedder(model.host, vectors, s.embedDelay)
	if err != nil {
		return err
	}
	defer embedder.close()
	server, err := startServer(ctx, s, model, embedder, mark)
	if err != nil {
		return err
	}
	defer func() {
		bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		ended := finish(bounded, s, db, server, mark, before)
		failed = errors.Join(failed, ended)
		if embedder.unknown.Load() > 0 {
			say("WARNING: the server asked for the vectors of %d texts that are no search of this run; they got a random vector", embedder.unknown.Load())
		}
		failed = errors.Join(failed, findWords(ctx, s.out, searches, db))
		say("ended after %s", time.Since(began).Round(time.Second))
	}()

	if err := proveForms(ctx, db, server, searches); err != nil {
		return err
	}
	w := newWarmth()
	open, err := warmUp(ctx, s, db, server, searches, w, s.warmMost)
	if err != nil {
		return err
	}
	return count(ctx, s, db, server, searches, w, open)
}

func finish(ctx context.Context, s settings, db *database, server *server, mark string, before map[string][3]int64) error {
	if err := db.reopen(ctx); err != nil {
		return errors.Join(fmt.Errorf("the rows of search_records are still there; delete them with: run300 clean %s: %w", mark, err), server.stop())
	}
	recorded := db.awaitRecords(ctx, mark, server.sent.Load())
	stepsErr := writeSteps(ctx, s, db, server)
	stopped := server.stop()
	deleted, err := db.deleteRecords(ctx, mark)
	if err != nil {
		return fmt.Errorf("the rows of search_records are still there; delete them with: run300 clean %s: %w", mark, err)
	}
	say("search_records: %d searches sent, %d rows found, %d rows deleted by id, %d left", server.sent.Load(), recorded, deleted, db.records(ctx, mark))
	after, err := db.tables(ctx)
	if err != nil {
		return err
	}
	say("tables whose rows changed while the server ran (inserted, updated, deleted):")
	for _, line := range changes(before, after) {
		say("  %s", line)
	}
	return errors.Join(stepsErr, stopped)
}

func clean(ctx context.Context, mark string) error {
	if !regexp.MustCompile(`^run300/[0-9a-f]{8}$`).MatchString(mark) {
		return refuse(exitUsage, "the mark has the form run300/01234567; the first line of the run names it")
	}
	db, err := openDatabase(ctx)
	if err != nil {
		return refuse(exitDatabase, "%v", err)
	}
	defer db.close()
	deleted, err := db.deleteRecords(ctx, mark)
	if err != nil {
		return err
	}
	say("search_records: %d rows deleted by id, %d left", deleted, db.records(ctx, mark))
	return nil
}

var wordForm = regexp.MustCompile(`[A-Za-z_]{2,}`)

func findWords(ctx context.Context, out string, searches []*search, db *database) error {
	private := map[string]bool{}
	for _, one := range searches {
		for _, word := range wordForm.FindAllString(one.Q, -1) {
			if len(word) >= 4 {
				private[word] = true
			}
		}
	}
	words := len(private)
	for _, project := range db.projects {
		private[project.key] = true
	}
	files, _ := filepath.Glob(filepath.Join(out, "*"))
	found := 0
	for _, file := range files {
		text, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		for _, word := range wordForm.FindAllString(string(text), -1) {
			if private[word] {
				found++
			}
		}
	}
	say("looked in %d files for %d words of the searches and %d names of projects: %d found", len(files), words, len(db.projects), found)
	if found > 0 {
		return refuse(exitWords, "the results hold words of the searches or names of projects: do not send them")
	}
	return nil
}

func writeFile(folder, name string, lines []string) error {
	return os.WriteFile(filepath.Join(folder, name), []byte(strings.Join(lines, "\n")+"\n"), 0o644)
}
