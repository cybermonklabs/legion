package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/editorengine"
)

type write struct {
	Doc     int             `json:"doc"`
	Page    int             `json:"page"`
	Version int             `json:"version"`
	Batch   json.RawMessage `json:"batch"`
	At      [][2]int        `json:"at"`
	IDs     json.RawMessage `json:"ids"`
	Letters int             `json:"letters"`
}

type news struct {
	Doc   int      `json:"doc"`
	Page  int      `json:"page"`
	From  int      `json:"from"`
	Steps []commit `json:"steps"`
}

type document struct {
	turn   chan struct{}
	blocks []block
	log    []commit
}

type written struct {
	Doc     int     `json:"doc"`
	Letters int     `json:"letters"`
	Between int     `json:"between"`
	Bytes   int     `json:"bytes"`
	Queue   float64 `json:"queue"`
	Wait    float64 `json:"wait"`
	Run     float64 `json:"run"`
	Hold    float64 `json:"hold"`
	All     float64 `json:"all"`
	Again   int     `json:"again"`
	Carry   float64 `json:"carry"`
	At      float64 `json:"at"`
}

type uploaded struct {
	Upload float64 `json:"upload"`
	Wait   float64 `json:"wait"`
	At     float64 `json:"at"`
}

type crowdRun struct {
	engine  *editorengine.Engine
	docs    []*document
	form    string
	db      time.Duration
	before  bool
	began   time.Time
	mu      sync.Mutex
	toPages *bufio.Writer
	samples []written
	uploads []uploaded
	failed  []string
	outside int
}

func (r *crowdRun) fail(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failed = append(r.failed, err.Error())
}

type put struct {
	version int
	blocks  []block
	steps   []commit
	took    editorengine.Timing
	bytes   int
	carry   float64
}

func (r *crowdRun) put(w write, blocks []block, log []commit) (put, error) {
	since := log[w.Version:]
	if r.form == "window" {
		made, err := r.ask(w, blocks, log, window(blocks, since, w.At))
		if !errors.Is(err, errOutside) {
			return made, err
		}
		r.mu.Lock()
		r.outside++
		r.mu.Unlock()
	}
	return r.ask(w, blocks, log, whole(blocks))
}

func (r *crowdRun) ask(w write, blocks []block, log []commit, entries []entry) (put, error) {
	since := log[w.Version:]
	sinceText, err := json.Marshal(since)
	if err != nil {
		return put{}, err
	}
	sent := request(appendBlocks(nil, blocks, entries), len(log), w.Batch, sinceText, w.IDs)
	text, took, err := r.engine.CallTimed(context.Background(), sent)
	if err != nil {
		return put{}, err
	}
	got, err := readAnswer(text)
	if err != nil {
		return put{}, err
	}
	next, _, err := got.apply(blocks, entries)
	return put{len(log), next, got.Steps, took, len(sent), got.Times["carry"]}, err
}

func (r *crowdRun) write(w write) {
	came := time.Now()
	doc := r.docs[w.Doc]
	var made put
	var err error
	again := 0
	if r.before {
		<-doc.turn
		blocks, log := doc.blocks, doc.log
		doc.turn <- struct{}{}
		if made, err = r.put(w, blocks, log); err != nil {
			r.fail(err)
			return
		}
	}
	<-doc.turn
	locked := time.Now()
	if !r.before || made.version != len(doc.log) {
		if r.before {
			again = 1
		}
		if made, err = r.put(w, doc.blocks, doc.log); err != nil {
			doc.turn <- struct{}{}
			r.fail(err)
			return
		}
	}
	if r.db > 0 {
		time.Sleep(r.db)
	}
	from := len(doc.log)
	doc.blocks = made.blocks
	doc.log = append(doc.log, made.steps...)
	r.mu.Lock()
	line, err := json.Marshal(news{w.Doc, w.Page, from, made.steps})
	if err == nil {
		_, err = r.toPages.Write(append(line, '\n'))
	}
	if err == nil {
		err = r.toPages.Flush()
	}
	end := time.Now()
	r.samples = append(r.samples, written{
		Doc: w.Doc, Letters: w.Letters, Between: made.version - w.Version, Bytes: made.bytes,
		Queue: float64(locked.Sub(came)) / ms, Wait: float64(made.took.Wait) / ms, Run: float64(made.took.Run) / ms,
		Hold: float64(end.Sub(locked)) / ms, All: float64(end.Sub(came)) / ms, Again: again, Carry: made.carry,
		At: float64(came.Sub(r.began)) / ms,
	})
	r.mu.Unlock()
	doc.turn <- struct{}{}
	if err != nil {
		r.fail(err)
	}
}

func crowd(args []string) error {
	flags := flag.NewFlagSet("crowd", flag.ExitOnError)
	paths := flags.String("docs", "", "")
	writers := flags.Int("writers", 6, "")
	pages := flags.String("pages", "", "")
	length := flags.Duration("for", time.Minute, "")
	away := flags.Duration("away", 0, "how long a message is on its way, in each direction")
	db := flags.Duration("db", 0, "how long the database takes under the lock")
	form := flags.String("form", "whole", "")
	before := flags.Bool("before", false, "call before the lock, and again under it where the text has changed")
	instances := flags.Int("instances", 6, "")
	upload := flags.String("upload", "", "")
	uploads := flags.Int("uploads", 0, "how many uploads are on the way at once")
	pause := flags.Duration("pause", 0, "between two uploads of one sender")
	warm := flags.Int("warm", 1200, "")
	out := flags.String("out", "", "")
	name := flags.String("name", "", "")
	if err := flags.Parse(args); err != nil {
		return err
	}
	engine, err := engineOf(*instances)
	if err != nil {
		return err
	}
	defer engine.Close()
	run := &crowdRun{engine: engine, form: *form, db: *db, before: *before}
	var first caseFile
	for path := range strings.SplitSeq(*paths, ",") {
		file, err := readCases(path)
		if err != nil {
			return err
		}
		if len(run.docs) == 0 {
			first = file
		}
		doc := &document{turn: make(chan struct{}, 1), blocks: file.Blocks, log: []commit{}}
		doc.turn <- struct{}{}
		run.docs = append(run.docs, doc)
	}
	calls := make(chan []byte)
	var warming sync.WaitGroup
	for range *instances {
		warming.Go(func() {
			for sent := range calls {
				text, err := engine.Call(context.Background(), sent)
				if err == nil {
					_, err = readAnswer(text)
				}
				if err != nil {
					run.fail(fmt.Errorf("warm-up: %w", err))
				}
			}
		})
	}
	for i := 0; i < *warm && len(first.Cases) > 0; i++ {
		sent, _ := first.request(*form, first.Cases[i%len(first.Cases)])
		calls <- sent
	}
	close(calls)
	warming.Wait()
	child := exec.Command(*pages, "--docs", *paths, "--writers", fmt.Sprint(*writers), "--seconds", fmt.Sprint(length.Seconds()), "--away", fmt.Sprint(away.Milliseconds()))
	child.Stderr = os.Stderr
	stdin, err := child.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := child.StdoutPipe()
	if err != nil {
		return err
	}
	run.toPages = bufio.NewWriterSize(stdin, 1<<20)
	if err := child.Start(); err != nil {
		return err
	}
	lines := bufio.NewReaderSize(stdout, 1<<20)
	if _, err := lines.ReadString('\n'); err != nil {
		return err
	}
	run.began = time.Now()
	stop := make(chan struct{})
	var busy, writes sync.WaitGroup
	if *uploads > 0 {
		sent, err := os.ReadFile(*upload)
		if err != nil {
			return err
		}
		for range *uploads {
			busy.Go(func() {
				for {
					began := time.Now()
					text, took, err := engine.CallTimed(context.Background(), sent)
					if err == nil && strings.HasPrefix(text, `{"error"`) {
						err = errors.New(text[:min(len(text), 300)])
					}
					if err != nil {
						run.fail(fmt.Errorf("upload: %w", err))
					}
					run.mu.Lock()
					run.uploads = append(run.uploads, uploaded{float64(time.Since(began)) / ms, float64(took.Wait) / ms, float64(began.Sub(run.began)) / ms})
					run.mu.Unlock()
					select {
					case <-stop:
						return
					case <-time.After(*pause):
					}
				}
			})
		}
	}
	if _, err := stdin.Write([]byte("go\n")); err != nil {
		return err
	}
	var pagesSay string
	for {
		line, err := lines.ReadBytes('\n')
		if err != nil {
			return fmt.Errorf("the writers ended early: %w; %v", err, run.failed)
		}
		if line[0] == '#' {
			pagesSay = strings.TrimSpace(string(line[1:]))
			break
		}
		var w write
		if err := json.Unmarshal(line, &w); err != nil {
			return err
		}
		writes.Go(func() { run.write(w) })
	}
	writes.Wait()
	close(stop)
	stdin.Close()
	if err := child.Wait(); err != nil {
		return err
	}
	busy.Wait()
	return run.report(*name, *out, pagesSay, *length)
}

func (r *crowdRun) report(name, out, pages string, length time.Duration) error {
	to, err := os.Create(out)
	if err != nil {
		return err
	}
	defer to.Close()
	lines := json.NewEncoder(to)
	for _, one := range r.samples {
		if err := lines.Encode(one); err != nil {
			return err
		}
	}
	for _, one := range r.uploads {
		if err := lines.Encode(one); err != nil {
			return err
		}
	}
	all := func(of func(written) float64) string {
		var values []float64
		for _, one := range r.samples {
			values = append(values, of(one))
		}
		if len(values) == 0 {
			return "none"
		}
		slices.Sort(values)
		return fmt.Sprintf("median %8.2f  p95 %8.2f  p99 %8.2f  most %8.2f", at(values, 0.5), at(values, 0.95), at(values, 0.99), values[len(values)-1])
	}
	again := 0
	for _, one := range r.samples {
		again += one.Again
	}
	fmt.Printf("\n== %s: %d writes in %s (%.0f a second), %d called again under the lock, %d asked again with the whole text, %d failed\n", name, len(r.samples), length, float64(len(r.samples))/length.Seconds(), again, r.outside, len(r.failed))
	for _, failed := range r.failed[:min(3, len(r.failed))] {
		fmt.Println("   failed:", failed)
	}
	fmt.Println("   wait for the document ", all(func(w written) float64 { return w.Queue }))
	fmt.Println("   wait for an instance  ", all(func(w written) float64 { return w.Wait }))
	fmt.Println("   in the instance       ", all(func(w written) float64 { return w.Run }))
	fmt.Println("   document held         ", all(func(w written) float64 { return w.Hold }))
	fmt.Println("   whole write           ", all(func(w written) float64 { return w.All }))
	fmt.Println("   steps in between      ", all(func(w written) float64 { return float64(w.Between) }))
	fmt.Println("   letters in a batch    ", all(func(w written) float64 { return float64(w.Letters) }))
	fmt.Println("   writers:", pages)
	if len(r.uploads) > 0 {
		var took []float64
		for _, one := range r.uploads {
			took = append(took, one.Upload)
		}
		slices.Sort(took)
		fmt.Printf("   uploads: %d, median %.0f ms, most %.0f ms\n", len(took), at(took, 0.5), took[len(took)-1])
	}
	return nil
}
