package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/editorengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type speedCase struct {
	Between int             `json:"between"`
	Edit    string          `json:"edit"`
	Near    bool            `json:"near"`
	Batch   json.RawMessage `json:"batch"`
	At      [][2]int        `json:"at"`
	Since   []commit        `json:"since"`
	IDs     json.RawMessage `json:"ids"`
}

type caseFile struct {
	Rows    int         `json:"rows"`
	Size    int         `json:"size"`
	Version int         `json:"version"`
	Blocks  []block     `json:"blocks"`
	Cases   []speedCase `json:"cases"`
}

func readCases(path string) (caseFile, error) {
	var out caseFile
	text, err := os.ReadFile(path)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(text, &out)
}

func (f caseFile) entries(form string, c speedCase) []entry {
	if form == "window" {
		return window(f.Blocks, c.Since, c.At)
	}
	return whole(f.Blocks)
}

func (f caseFile) request(form string, c speedCase) ([]byte, []entry) {
	entries := f.entries(form, c)
	since, _ := json.Marshal(c.Since)
	return request(appendBlocks(nil, f.Blocks, entries), f.Version, c.Batch, since, c.IDs), entries
}

func dump(args []string) error {
	flags := flag.NewFlagSet("dump", flag.ExitOnError)
	path := flags.String("cases", "", "")
	out := flags.String("out", "", "")
	form := flags.String("form", "whole", "")
	if err := flags.Parse(args); err != nil {
		return err
	}
	file, err := readCases(*path)
	if err != nil {
		return err
	}
	to, err := os.Create(*out)
	if err != nil {
		return err
	}
	defer to.Close()
	lines := bufio.NewWriterSize(to, 1<<20)
	text := appendBlocks(nil, file.Blocks, whole(file.Blocks))
	head, _ := json.Marshal(map[string]any{"rows": file.Rows, "form": *form, "text": string(text)})
	lines.Write(append(head, '\n'))
	for _, c := range file.Cases {
		entries := file.entries(*form, c)
		since, _ := json.Marshal(c.Since)
		blocks := []byte(nil)
		if *form == "window" {
			blocks = appendBlocks(nil, file.Blocks, entries)
		}
		sent := request(blocks, file.Version, c.Batch, since, c.IDs)
		spans := make([][3]int, len(entries))
		for i, one := range entries {
			spans[i] = [3]int{one.from, one.to, one.size}
		}
		line, err := json.Marshal(map[string]any{"between": c.Between, "edit": c.Edit, "near": c.Near, "at": c.At, "request": string(sent), "entries": spans})
		if err != nil {
			return err
		}
		lines.Write(append(line, '\n'))
	}
	return lines.Flush()
}

type sample struct {
	Engine  string             `json:"engine"`
	Form    string             `json:"form"`
	Rows    int                `json:"rows"`
	Between int                `json:"between"`
	Edit    string             `json:"edit"`
	Near    bool               `json:"near"`
	Ways    string             `json:"ways"`
	Bytes   int                `json:"bytes"`
	Out     int                `json:"out"`
	Blocks  int                `json:"blocks"`
	All     float64            `json:"all"`
	Parts   map[string]float64 `json:"parts"`
	Error   string             `json:"error,omitempty"`
}

const ms = float64(time.Millisecond)

func engineOf(instances int) (*editorengine.Engine, error) {
	heap, _ := strconv.ParseUint(os.Getenv("SPEED_HEAP_MIB"), 10, 64)
	engine, err := editorengine.New(editorengine.Config{Instances: instances, HeapLimit: heap << 20})
	if err != nil {
		return nil, err
	}
	began := time.Now()
	if err = engine.Install(pmdoc.SchemaJSON()); err == nil {
		err = engine.Warm(context.Background())
	}
	if err != nil {
		return nil, err
	}
	fmt.Printf("%d instances started in %s, GOMAXPROCS %d\n", instances, time.Since(began).Round(time.Millisecond), runtime.GOMAXPROCS(0))
	return engine, nil
}

func heap(args []string) error {
	flags := flag.NewFlagSet("heap", flag.ExitOnError)
	paths := flags.String("cases", "", "")
	rounds := flags.Int("rounds", 3, "")
	if err := flags.Parse(args); err != nil {
		return err
	}
	for path := range strings.SplitSeq(*paths, ",") {
		file, err := readCases(path)
		if err != nil {
			return err
		}
		engine, err := engineOf(1)
		if err != nil {
			return err
		}
		type tally struct {
			calls, over int
			other       string
			took        []float64
		}
		by := map[string]*tally{}
		var names []string
		for range *rounds {
			for _, c := range file.Cases {
				name := fmt.Sprintf("%3d between, %s", c.Between, c.Edit)
				if by[name] == nil {
					by[name] = &tally{}
					names = append(names, name)
				}
				one := by[name]
				one.calls++
				sent, _ := file.request("whole", c)
				_, took, err := engine.CallTimed(context.Background(), sent)
				switch {
				case errors.Is(err, editorengine.ErrMemoryLimit):
					one.over++
				case err != nil:
					one.other = err.Error()
				default:
					one.took = append(one.took, float64(took.Run)/ms)
				}
			}
		}
		for _, name := range names {
			one := by[name]
			slices.Sort(one.took)
			middle := 0.0
			if len(one.took) > 0 {
				middle = at(one.took, 0.5)
			}
			fmt.Printf("HEAP %6d blocks, %s: %d of %d calls passed the memory limit, median of the others %.0f ms %s\n", file.Rows, name, one.over, one.calls, middle, one.other)
		}
		engine.Close()
	}
	return nil
}

func one(args []string) error {
	flags := flag.NewFlagSet("one", flag.ExitOnError)
	paths := flags.String("cases", "", "")
	out := flags.String("out", "", "")
	forms := flags.String("forms", "whole,window", "")
	calls := flags.Int("calls", 200, "")
	warm := flags.Int("warm", 300, "")
	warmFor := flags.Duration("warm-for", 60*time.Second, "")
	if err := flags.Parse(args); err != nil {
		return err
	}
	to, err := os.Create(*out)
	if err != nil {
		return err
	}
	defer to.Close()
	lines := json.NewEncoder(to)
	for path := range strings.SplitSeq(*paths, ",") {
		file, err := readCases(path)
		if err != nil {
			return err
		}
		for form := range strings.SplitSeq(*forms, ",") {
			engine, err := engineOf(1)
			if err != nil {
				return err
			}
			began, done := time.Now(), 0
			for ; done < *warm && time.Since(began) < *warmFor; done++ {
				c := file.Cases[(done*37)%len(file.Cases)]
				sent, _ := file.request(form, c)
				if _, err := engine.Call(context.Background(), sent); err != nil {
					fmt.Printf("warm-up of %d blocks, %s: %v\n", file.Rows, form, err)
				}
			}
			fmt.Printf("%d blocks, %s: %d calls to warm up in %s\n", file.Rows, form, done, time.Since(began).Round(time.Millisecond))
			byBetween := map[int][]speedCase{}
			var betweens []int
			for _, c := range file.Cases {
				if byBetween[c.Between] == nil {
					betweens = append(betweens, c.Between)
				}
				byBetween[c.Between] = append(byBetween[c.Between], c)
			}
			for _, between := range betweens {
				cases := byBetween[between]
				var all []float64
				for i := range *calls {
					c := cases[i%len(cases)]
					got := measure(engine, file, form, c)
					if got.Error != "" && i < 3 {
						fmt.Printf("%d blocks, %s, %d between, %s: %s\n", file.Rows, form, between, c.Edit, got.Error)
					}
					all = append(all, got.All)
					if err := lines.Encode(got); err != nil {
						return err
					}
				}
				slices.Sort(all)
				fmt.Printf("V8 %6d blocks %-6s %3d between: median %8.2f ms, p99 %8.2f, most %8.2f\n", file.Rows, form, between, at(all, 0.5), at(all, 0.99), all[len(all)-1])
			}
			engine.Close()
		}
	}
	return nil
}

func at(sorted []float64, p float64) float64 {
	return sorted[min(len(sorted)-1, int(float64(len(sorted))*p))]
}

func measure(engine *editorengine.Engine, file caseFile, form string, c speedCase) sample {
	began := time.Now()
	sent, entries := file.request(form, c)
	made := time.Since(began)
	text, took, err := engine.CallTimed(context.Background(), sent)
	got := sample{Engine: "V8", Form: form, Rows: file.Rows, Between: c.Between, Edit: c.Edit, Near: c.Near, Bytes: len(sent), Out: len(text), All: float64(took.Run) / ms}
	if err != nil {
		got.Error = err.Error()
		return got
	}
	read, err := readAnswer(text)
	if err != nil {
		got.Error = err.Error()
		return got
	}
	var ways []string
	for _, result := range read.Results {
		ways = append(ways, result.Way+result.Why)
	}
	got.Ways = strings.Join(ways, "+")
	if _, got.Blocks, err = read.apply(file.Blocks, entries); err != nil {
		got.Error = err.Error()
	}
	got.Parts = read.Times
	got.Parts["in"] = float64(took.In) / ms
	got.Parts["out"] = float64(took.Out) / ms
	got.Parts["go"] = float64(made) / ms
	rest := got.All - got.Parts["in"] - got.Parts["out"]
	for _, name := range []string{"parse", "tree", "carry", "apply", "blocks"} {
		rest -= read.Times[name]
	}
	got.Parts["text"] = rest
	return got
}
