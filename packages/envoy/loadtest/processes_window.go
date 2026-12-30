package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const processesWindowFile = "envoy-processes-window.jsonl.gz"

const (
	readingBeforeWindow = "before_window"
	readingAfterReset   = "after_reset"
	readingWindowEnd    = "window_end"
	readingNewest       = "newest"
	readingFinal        = "final"
)

type processWindowRecord struct {
	Pod        string                    `json:"pod,omitempty"`
	Address    string                    `json:"address"`
	Process    int                       `json:"process"`
	Processes  int                       `json:"processes"`
	StartTime  time.Time                 `json:"start_time,omitzero"`
	Ended      bool                      `json:"ended"`
	Window     reportWindow              `json:"window"`
	Unmeasured string                    `json:"unmeasured,omitempty"`
	Missing    map[string]string         `json:"missing"`
	Readings   map[string]processReading `json:"readings"`
}

type processReading struct {
	What        string             `json:"what"`
	At          time.Time          `json:"at,omitzero"`
	CompletedAt time.Time          `json:"completed_at,omitzero"`
	Series      map[string]float64 `json:"series"`
}

func writeProcessesWindow(step, out string, window reportWindow) error {
	in, err := os.Open(filepath.Join(step, judgeProcessesFile))
	if err != nil {
		return fmt.Errorf("the run's per-process scrapes: %w", err)
	}
	defer func() { _ = in.Close() }()
	dst := filepath.Join(out, processesWindowFile)
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	z := gzip.NewWriter(f)
	written, err := encodeProcessesWindow(z, step, in, window)
	if err := errors.Join(err, z.Close(), f.Close()); err != nil {
		return fmt.Errorf("%s: %w", dst, err)
	}
	newLogger("judge-input").Printf("wrote %s: %d processes", dst, written)
	return nil
}

func encodeProcessesWindow(w io.Writer, step string, in io.Reader, window reportWindow) (int, error) {
	dec, enc := json.NewDecoder(in), json.NewEncoder(w)
	written := 0
	for n := 1; ; n++ {
		var r judgeProcessRecord
		if err := dec.Decode(&r); errors.Is(err, io.EOF) {
			return written, nil
		} else if err != nil {
			return written, fmt.Errorf("%s record %d is not a process record: %w", judgeProcessesFile, n, err)
		}
		records, err := processWindowRecords(step, r, window)
		if err != nil {
			return written, err
		}
		for _, rec := range records {
			if err := enc.Encode(rec); err != nil {
				return written, err
			}
			written++
		}
	}
}

func processWindowRecords(step string, r judgeProcessRecord, window reportWindow) ([]processWindowRecord, error) {
	segments := groupByProcess(r.Address, r.Scrapes)
	if len(segments) == 0 {
		segments = []dispatchProcess{{Address: r.Address}}
	}
	good := make([][]processScrape, len(segments))
	for i, p := range segments {
		for _, s := range p.Scrapes {
			if s.Series != nil {
				good[i] = append(good[i], s)
			}
		}
	}
	final, err := readFinalReading(step, r.FinalLog)
	if err != nil {
		return nil, err
	}
	stopped := finalMetricsOwner(good, final)

	records := make([]processWindowRecord, 0, len(good))
	for i, scrapes := range good {
		rec := processWindowRecord{Pod: r.Pod, Address: r.Address, Process: i + 1, Processes: len(good), Ended: true, Window: window,
			Missing: map[string]string{}, Readings: map[string]processReading{}}
		newestIs := "the last good scrape before the pod's counters reset"
		if i == len(good)-1 {
			rec.StartTime, rec.Ended = r.StartTime, r.Ended
			newestIs = "the newest good scrape"
		}

		began := ""
		if !rec.StartTime.IsZero() && !rec.StartTime.Before(window.From) {
			began = "the process started at " + readingTime(rec.StartTime) + ", after the window's start, so its counters began at zero"
		}
		if i > 0 {
			before, after := good[i-1][len(good[i-1])-1], scrapes[0]
			rec.keep(readingAfterReset, "the first good scrape after the pod's counters reset", &after, "")
			if began == "" && !before.At.Before(window.From) {
				began = "the pod's counters reset between " + readingTime(before.At) + " and " + readingTime(after.CompletedAt) +
					", after the window's start, so the process's counters began at zero"
			}
		}
		if began != "" {
			rec.Missing[readingBeforeWindow] = began
		} else {
			rec.keep(readingBeforeWindow, "the last good scrape completed at or before the window's start",
				lastCompletedBy(scrapes, window.From), "no good scrape was completed at or before the window's start")
			rec.Unmeasured = rec.Missing[readingBeforeWindow]
		}
		rec.keep(readingWindowEnd, "the last good scrape completed at or before the window's end",
			lastCompletedBy(scrapes, window.To), "no good scrape was completed at or before the window's end")
		var newest *processScrape
		if len(scrapes) > 0 {
			newest = &scrapes[len(scrapes)-1]
		}
		rec.keep(readingNewest, newestIs, newest, "no scrape of the process was good")

		switch {
		case final != nil && i == stopped:
			rec.Readings[readingFinal] = *final
		case r.FinalLog == "":
			rec.Missing[readingFinal] = "the run kept no log of the process"
		default:
			rec.Missing[readingFinal] = r.FinalLog + " holds no complete final metrics of the process"
		}
		if _, held := rec.Readings[readingFinal]; !held && rec.Unmeasured == "" {
			rec.Unmeasured = rec.Missing[readingNewest]
		}
		records = append(records, rec)
	}
	return records, nil
}

func (r *processWindowRecord) keep(name, what string, scrape *processScrape, none string) {
	switch {
	case scrape == nil:
		r.Missing[name] = none
	case !heldWhole(scrape.Series):
		r.Missing[name] = "the scrape at " + readingTime(scrape.At) + " was cut to the series the scraper keeps of every scrape"
	default:
		r.Readings[name] = processReading{What: what, At: scrape.At, CompletedAt: scrape.CompletedAt, Series: scrape.Series}
	}
}

func heldWhole(series map[string]float64) bool {
	counts := false
	for key := range series {
		name, _, _ := strings.Cut(key, "{")
		if strings.HasSuffix(name, "_sum") {
			return true
		}
		counts = counts || strings.HasSuffix(name, "_count")
	}
	return !counts
}

func lastCompletedBy(scrapes []processScrape, at time.Time) *processScrape {
	for i := len(scrapes) - 1; i >= 0; i-- {
		if completedBy(scrapes[i], at) {
			return &scrapes[i]
		}
	}
	return nil
}

func readingTime(at time.Time) string { return at.UTC().Format(time.RFC3339Nano) }

func finalMetricsOwner(good [][]processScrape, final *processReading) int {
	owner := len(good) - 1
	for final != nil && !final.At.IsZero() && owner > 0 && final.At.Before(good[owner][0].At) {
		owner--
	}
	return owner
}

func readFinalReading(step, name string) (*processReading, error) {
	if name == "" {
		return nil, nil
	}
	path := filepath.Join(step, name)
	log, err := openStepLog(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = log.Close() }()
	var lines bytes.Buffer
	var newest string
	sc := bufio.NewScanner(log)
	sc.Buffer(make([]byte, 1<<16), 1<<20)
	for sc.Scan() {
		if !bytes.Contains(sc.Bytes(), []byte(finalMetricsLinePrefix)) {
			continue
		}
		newest = strings.TrimSpace(sc.Text())
		lines.WriteString(newest + "\n")
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	final, _, err := readFinalMetricsLog(&lines)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if !final.Complete {
		return nil, nil
	}
	reading := &processReading{What: "the final metrics the process logged as it stopped", Series: final.Series}
	fields, _ := parseLineFields(newest)
	for _, field := range fields {
		if field.Key == "time" {
			reading.At, _ = time.Parse(time.RFC3339Nano, field.Value)
		}
	}
	if reading.At.IsZero() {
		reading.What += ", in log lines that hold no time"
	}
	return reading, nil
}
