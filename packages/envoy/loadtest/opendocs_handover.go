package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"time"
)

type openDocsHandover struct {
	Measured  openDocsSeriesWindow      `json:"measured"`
	Processes []openDocsHandoverProcess `json:"processes"`
	Owners    []openDocsHandoverOwner   `json:"owners"`
}

type openDocsHandoverProcess struct {
	Process string `json:"process"`
	Ended   string `json:"ended"`
}

type openDocsHandoverOwner struct {
	Doc   string `json:"doc"`
	At    string `json:"at"`
	Owner string `json:"owner"`
	Fence int64  `json:"fence"`
}

func openDocsRecordHandover(dir, path string) error {
	var file openDocsMarkersFile
	if err := readJSONFile(filepath.Join(dir, openDocsMarkersName), &file); err != nil {
		return err
	}
	var handover openDocsHandover
	if err := readJSONFile(path, &handover); err != nil {
		return err
	}
	var report openDocsReport
	reportPath := filepath.Join(dir, openDocsReportName)
	if err := readJSONFile(reportPath, &report); err != nil {
		return err
	}
	started, err := openDocsReportTime(reportPath, "started", report.Started)
	if err != nil {
		return err
	}
	from := started.Add(time.Duration(report.WarmupS * float64(time.Second)))
	to := from.Add(time.Duration(report.DurationS * float64(time.Second)))
	handover.Measured = openDocsSeriesWindow{From: from.UTC().Format(time.RFC3339Nano), To: to.UTC().Format(time.RFC3339Nano)}
	for d := range file.Documents {
		doc := &file.Documents[d]
		doc.Processes = nil
		for _, socket := range report.Sockets {
			if socket.Doc != doc.ID || socket.Process == "" {
				continue
			}
			opened, err := time.Parse(time.RFC3339Nano, socket.Opened)
			if err != nil {
				return fmt.Errorf("handover socket opened: %w", err)
			}
			if opened.After(to) {
				continue
			}
			if socket.Closed != "" {
				closed, err := time.Parse(time.RFC3339Nano, socket.Closed)
				if err != nil {
					return fmt.Errorf("handover socket closed: %w", err)
				}
				if closed.Before(from) {
					continue
				}
			}
			doc.Processes = append(doc.Processes, socket.Process)
		}
		slices.Sort(doc.Processes)
		doc.Processes = slices.Compact(doc.Processes)
	}
	file.Handover = &handover
	return openDocsWriteJSON(filepath.Join(dir, openDocsMarkersName), file)
}

func openDocsHandoverFaults(file openDocsMarkersFile) []string {
	h := file.Handover
	if h == nil {
		return nil
	}
	from, err := time.Parse(time.RFC3339Nano, h.Measured.From)
	if err != nil {
		return []string{fmt.Sprintf("handover measured.from: %v", err)}
	}
	to, err := time.Parse(time.RFC3339Nano, h.Measured.To)
	if err != nil || !to.After(from) {
		return []string{"handover measured.to must be a timestamp after measured.from"}
	}
	var faults []string
	lifetimes := map[string]openDocsHandoverProcess{}
	for _, process := range h.Processes {
		if process.Process == "" {
			faults = append(faults, "handover process has no name")
			continue
		}
		if _, exists := lifetimes[process.Process]; exists {
			faults = append(faults, "handover process "+process.Process+" has more than one lifetime")
		}
		lifetimes[process.Process] = process
		if process.Ended != "" {
			at, err := time.Parse(time.RFC3339Nano, process.Ended)
			if err != nil || at.Before(from) || at.After(to) {
				faults = append(faults, "handover process "+process.Process+" ended outside the measured window")
			}
		}
	}
	ended := false
	type ownerAt struct {
		at time.Time
		openDocsHandoverOwner
	}
	owners := map[string][]ownerAt{}
	for _, owner := range h.Owners {
		at, err := time.Parse(time.RFC3339Nano, owner.At)
		if err != nil {
			faults = append(faults, fmt.Sprintf("handover owner observation of %s: %v", owner.Doc, err))
			continue
		}
		if at.Before(from) || at.After(to) || owner.Owner == "" {
			continue
		}
		if owner.Doc == "" || owner.Fence < 1 {
			faults = append(faults, "handover owner observation needs a document, owner and positive fence")
			continue
		}
		owners[owner.Doc] = append(owners[owner.Doc], ownerAt{at, owner})
	}
	moved, proven := false, false
	multi := 0
	for _, doc := range file.Documents {
		if doc.Sockets < 2 {
			continue
		}
		multi++
		processes := slices.Clone(doc.Serving)
		slices.Sort(processes)
		processes = slices.Compact(processes)
		processes = slices.DeleteFunc(processes, func(process string) bool { return process == "" })
		if len(processes) < 2 {
			faults = append(faults, fmt.Sprintf("document %s: only %d process served its sockets", doc.ID, len(processes)))
		}
		for _, process := range slices.Concat(doc.Processes, processes) {
			if _, ok := lifetimes[process]; !ok {
				faults = append(faults, fmt.Sprintf("document %s: process %s has no lifetime", doc.ID, process))
			}
		}
		for _, process := range doc.Processes {
			if lifetime, ok := lifetimes[process]; ok && lifetime.Ended != "" {
				at, err := time.Parse(time.RFC3339Nano, lifetime.Ended)
				if err == nil && at.After(from) && at.Before(to) {
					ended = true
				}
			}
		}
		observations := owners[doc.ID]
		slices.SortFunc(observations, func(a, b ownerAt) int { return a.at.Compare(b.at) })
		for i := 1; i < len(observations); i++ {
			before, after := observations[i-1], observations[i]
			if before.Owner == after.Owner {
				continue
			}
			if !after.at.After(before.at) || after.Fence <= before.Fence {
				faults = append(faults, "document "+doc.ID+": changed owner without a later observation and raised fence")
				continue
			}
			moved = true
			hasBefore, hasAfter := false, false
			for _, marker := range doc.Acknowledged {
				at, err := time.Parse(time.RFC3339Nano, doc.AcknowledgedAt[marker])
				if err != nil {
					continue
				}
				if at.Before(from) || at.After(to) {
					continue
				}
				hasBefore = hasBefore || at.Before(before.at)
				hasAfter = hasAfter || at.After(after.at)
			}
			proven = proven || hasBefore && hasAfter
		}
	}
	if multi == 0 {
		faults = append(faults, "handover has no document with multiple sockets")
	}
	if !moved {
		faults = append(faults, "handover: no owner moved in the measured window")
	}
	if moved && !proven {
		faults = append(faults, "handover unproven: no acknowledged markers before and after an observed owner move on the same document")
	}
	if !ended {
		faults = append(faults, "handover unproven: no serving process ended inside the measured window")
	}
	return faults
}
