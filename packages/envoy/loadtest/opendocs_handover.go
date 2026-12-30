package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"time"
)

type openDocsHandover struct {
	Measured     openDocsSeriesWindow    `json:"measured"`
	Ends         []openDocsHandoverEnd   `json:"ends"`
	Running      []string                `json:"running"`
	Owners       []openDocsHandoverOwner `json:"owners"`
	OwnersUnread int                     `json:"owners_unread"`
}

type openDocsHandoverEnd struct {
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
	if h.OwnersUnread > 0 {
		faults = append(faults, fmt.Sprintf("handover: the owners of the documents could not be read %d times", h.OwnersUnread))
	}
	ends, endFaults := openDocsHandoverEnds(h.Ends)
	owners, ownerFaults := openDocsHandoverOwners(h.Owners, from, to)
	faults = slices.Concat(faults, endFaults, ownerFaults)
	documents, lost, moved, whole := 0, 0, 0, 0
	for _, doc := range file.Documents {
		if doc.Sockets < 2 {
			continue
		}
		documents++
		serving := slices.DeleteFunc(slices.Clone(doc.Serving), func(process string) bool { return process == "" })
		if len(serving) < 2 {
			faults = append(faults, fmt.Sprintf("document %s: only %d process served its sockets at the end", doc.ID, len(serving)))
		}
		lostProcess := false
		for _, process := range slices.Compact(slices.Sorted(slices.Values(slices.Concat(doc.Processes, serving)))) {
			at, ended := ends[process]
			switch {
			case ended && at.After(from) && at.Before(to):
				lostProcess = true
			case ended:
				faults = append(faults, fmt.Sprintf("document %s: process %s ended outside the measured window", doc.ID, process))
			case !slices.Contains(h.Running, process):
				faults = append(faults, fmt.Sprintf("document %s: process %s is gone, and nothing saw it end", doc.ID, process))
			}
		}
		move, moveFaults := openDocsHandoverMove(doc, owners[doc.ID], from, to)
		faults = append(faults, moveFaults...)
		if lostProcess {
			lost++
		}
		if move != openDocsNoMove {
			moved++
		}
		if lostProcess && len(serving) > 1 && move == openDocsMoveBetweenEdits {
			whole++
		}
	}
	if whole == 0 {
		faults = append(faults, fmt.Sprintf("handover unproven: of %d documents with several sockets, %d lost a serving process inside the measured window and %d changed its owner there, "+
			"and none did both with an acknowledged edit before and after its owner's change", documents, lost, moved))
	}
	return faults
}

func openDocsHandoverEnds(rows []openDocsHandoverEnd) (map[string]time.Time, []string) {
	ends := map[string]time.Time{}
	var faults []string
	for _, row := range rows {
		at, err := time.Parse(time.RFC3339Nano, row.Ended)
		if err != nil || row.Process == "" {
			faults = append(faults, fmt.Sprintf("handover: the end %q of process %q cannot be read", row.Ended, row.Process))
			continue
		}
		if last, ended := ends[row.Process]; !ended || at.After(last) {
			ends[row.Process] = at
		}
	}
	return ends, faults
}

type openDocsOwnerAt struct {
	at    time.Time
	owner string
	fence int64
}

func openDocsHandoverOwners(rows []openDocsHandoverOwner, from, to time.Time) (map[string][]openDocsOwnerAt, []string) {
	owners := map[string][]openDocsOwnerAt{}
	var faults []string
	for _, row := range rows {
		at, err := time.Parse(time.RFC3339Nano, row.At)
		if err != nil || row.Doc == "" || row.Owner == "" || row.Fence < 1 {
			faults = append(faults, fmt.Sprintf("handover: an observation needs a time, a document, an owner and a positive fence, not %+v", row))
			continue
		}
		if !at.Before(from) && !at.After(to) {
			owners[row.Doc] = append(owners[row.Doc], openDocsOwnerAt{at, row.Owner, row.Fence})
		}
	}
	for _, observed := range owners {
		slices.SortFunc(observed, func(a, b openDocsOwnerAt) int { return a.at.Compare(b.at) })
	}
	return owners, faults
}

type openDocsMove int

const (
	openDocsNoMove openDocsMove = iota
	openDocsMoveSeen
	openDocsMoveBetweenEdits
)

func openDocsHandoverMove(doc openDocsMarkersDocument, observed []openDocsOwnerAt, from, to time.Time) (openDocsMove, []string) {
	move := openDocsNoMove
	var faults []string
	for i := 1; i < len(observed); i++ {
		before, after := observed[i-1], observed[i]
		if before.owner == after.owner {
			continue
		}
		if !after.at.After(before.at) || after.fence <= before.fence {
			faults = append(faults, "document "+doc.ID+": changed owner without a later observation and raised fence")
			continue
		}
		move = max(move, openDocsMoveSeen)
		earlier, later := false, false
		for _, marker := range doc.Acknowledged {
			at, err := time.Parse(time.RFC3339Nano, doc.AcknowledgedAt[marker])
			if err != nil || at.Before(from) || at.After(to) {
				continue
			}
			earlier = earlier || at.Before(before.at)
			later = later || at.After(after.at)
		}
		if earlier && later {
			move = openDocsMoveBetweenEdits
		}
	}
	return move, faults
}
