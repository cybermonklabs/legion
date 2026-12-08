package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

type interval struct {
	Start int64 `json:"start_unix_ns"`
	End   int64 `json:"end_unix_ns"`
}

type fileResult struct {
	File  fileRecord   `json:"file"`
	State string       `json:"state"`
	Calls []processRow `json:"calls,omitempty"`
}

type summary struct {
	Expected             int          `json:"expected_files"`
	Completed            int          `json:"completed_files"`
	Missing              []string     `json:"missing"`
	Censored             []string     `json:"censored"`
	Problems             []string     `json:"problems"`
	Complete             bool         `json:"complete"`
	PeakOverlap          int          `json:"completed_peak_overlap"`
	SmallPeakOverlap     int          `json:"completed_small_peak_overlap"`
	LargePeakOverlap     int          `json:"completed_large_peak_overlap"`
	BusyNS               int64        `json:"completed_busy_ns"`
	UserNS               int64        `json:"completed_user_cpu_ns"`
	SystemNS             int64        `json:"completed_system_cpu_ns"`
	LargestChildRSSKiB   int64        `json:"largest_child_peak_rss_kib"`
	LargeEnvelope        *interval    `json:"large_phase_envelope,omitempty"`
	SmallEnvelope        *interval    `json:"small_phase_envelope,omitempty"`
	PlantedErrorObserved bool         `json:"planted_error_observed"`
	Files                []fileResult `json:"files"`
}

// overlap uses half-open intervals. An end and a start at the same timestamp
// never imply overlap. Busy time is the union, not the sum of per-file times.
func overlap(rows []processRow) (int, int64, error) {
	type event struct {
		at    int64
		delta int
	}
	events := make([]event, 0, len(rows)*2)
	for _, row := range rows {
		if row.EndNS <= row.StartNS || row.StartNS <= 0 {
			return 0, 0, fmt.Errorf("nonpositive or reversed interval for %q", row.Path)
		}
		events = append(events, event{row.StartNS, 1}, event{row.EndNS, -1})
	}
	sort.Slice(events, func(i, j int) bool {
		if events[i].at == events[j].at {
			return events[i].delta < events[j].delta
		}
		return events[i].at < events[j].at
	})
	active, peak := 0, 0
	var previous, busy int64
	for _, e := range events {
		if active > 0 {
			busy += e.at - previous
		}
		active += e.delta
		peak = max(peak, active)
		previous = e.at
	}
	return peak, busy, nil
}

func envelope(rows []processRow) *interval {
	if len(rows) == 0 {
		return nil
	}
	r := interval{Start: rows[0].StartNS, End: rows[0].EndNS}
	for _, row := range rows[1:] {
		r.Start, r.End = min(r.Start, row.StartNS), max(r.End, row.EndNS)
	}
	return &r
}

func aggregate(files []fileRecord, starts, ends map[string]processRow) summary {
	s := summary{Expected: len(files), Missing: []string{}, Censored: []string{}, Problems: []string{}}
	byPath := make(map[string][]processRow, len(files))
	known := make(map[string]bool, len(files))
	for _, file := range files {
		known[file.Path] = true
	}
	for id, start := range starts {
		end, complete := ends[id]
		if start.Path == "" {
			if !complete || len(start.Argv) != 2 || start.Argv[1] != "--version" || end.Exit == nil || *end.Exit != 0 {
				s.Problems = append(s.Problems, "invalid/incomplete non-file call: "+id)
			}
			continue
		}
		if !known[start.Path] {
			s.Problems = append(s.Problems, "unexpected file call: "+start.Path)
			continue
		}
		row := start
		if complete {
			row = end
			if start.Path != end.Path || start.StartNS != end.StartNS || !slices.Equal(start.Argv, end.Argv) {
				s.Problems = append(s.Problems, "start/end mismatch: "+id)
			}
		}
		if len(row.Argv) != 6 || !slices.Equal(row.Argv[1:5], []string{"--norc", "--severity=error", "--format=gcc", "--"}) || row.Argv[5] != row.Path {
			s.Problems = append(s.Problems, "unexpected native argv: "+id)
		}
		byPath[start.Path] = append(byPath[start.Path], row)
	}
	for id := range ends {
		if _, ok := starts[id]; !ok {
			s.Problems = append(s.Problems, "end without start: "+id)
		}
	}
	var all, small, large []processRow
	for _, f := range files {
		calls := byPath[f.Path]
		result := fileResult{File: f, State: "missing", Calls: calls}
		switch len(calls) {
		case 0:
			s.Missing = append(s.Missing, f.Path)
		case 1:
			row := calls[0]
			if row.Exit == nil || row.EndNS == 0 {
				result.State = "censored"
				s.Censored = append(s.Censored, f.Path)
			} else if row.PID == 0 || row.PeakRSSKiB <= 0 || row.EndNS <= row.StartNS {
				result.State = "invalid"
				s.Problems = append(s.Problems, "no valid child usage/interval: "+f.Path)
			} else {
				result.State = "completed"
				s.Completed++
				all = append(all, row)
				if f.Bytes >= serialFileBytes {
					large = append(large, row)
				} else {
					small = append(small, row)
				}
				s.UserNS += row.UserNS
				s.SystemNS += row.SystemNS
				s.LargestChildRSSKiB = max(s.LargestChildRSSKiB, row.PeakRSSKiB)
			}
		default:
			result.State = "duplicate"
			s.Problems = append(s.Problems, "multiple calls for "+f.Path)
		}
		s.Files = append(s.Files, result)
	}
	s.PeakOverlap, s.BusyNS, _ = overlap(all)
	s.SmallPeakOverlap, _, _ = overlap(small)
	s.LargePeakOverlap, _, _ = overlap(large)
	s.LargeEnvelope, s.SmallEnvelope = envelope(large), envelope(small)
	s.Complete = len(files) > 0 && s.Completed == len(files) && len(s.Problems) == 0
	sort.Strings(s.Problems)
	return s
}

func summarize(dir string) error {
	var m manifest
	if err := readJSON(filepath.Join(dir, "manifest.json"), &m); err != nil {
		return err
	}
	var files []fileRecord
	if err := readJSON(filepath.Join(dir, "effective-files.json"), &files); err != nil {
		return err
	}
	starts, ends := map[string]processRow{}, map[string]processRow{}
	entries, err := os.ReadDir(filepath.Join(dir, "rows"))
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		target, suffix := starts, ".start.json"
		if strings.HasSuffix(name, ".end.json") {
			target, suffix = ends, ".end.json"
		} else if !strings.HasSuffix(name, suffix) {
			continue
		}
		var row processRow
		if err := readJSON(filepath.Join(dir, "rows", name), &row); err != nil {
			return fmt.Errorf("read durable row %s: %w", name, err)
		}
		target[strings.TrimSuffix(name, suffix)] = row
	}
	s := aggregate(files, starts, ends)
	if m.PlantedPath != "" {
		stdout, err := os.ReadFile(filepath.Join(dir, "checker.stdout"))
		if err != nil {
			return err
		}
		for _, line := range strings.Split(string(stdout), "\n") {
			if strings.HasPrefix(line, m.PlantedPath+":") && strings.Contains(line, "[SC1087]") {
				for _, f := range s.Files {
					if f.File.Path == m.PlantedPath && len(f.Calls) == 1 && f.Calls[0].Exit != nil && *f.Calls[0].Exit == 1 {
						s.PlantedErrorObserved = true
					}
				}
			}
		}
	}
	if err := writeJSON(filepath.Join(dir, "summary.json"), s); err != nil {
		return err
	}
	fmt.Printf("%s: expected=%d completed=%d missing=%d censored=%d problems=%d complete=%t observed_peak_overlap=%d\n", m.Case, s.Expected, s.Completed, len(s.Missing), len(s.Censored), len(s.Problems), s.Complete, s.PeakOverlap)
	if !s.Complete {
		return fmt.Errorf("profile is incomplete; missing/censored/invalid calls are not fast or zero")
	}
	if m.Case == "planted" && !s.PlantedErrorObserved {
		return fmt.Errorf("planted tracked input has no observed SC1087 and native exit 1")
	}
	return nil
}
