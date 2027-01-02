// Command passed notes how Bazel built and started each target that it saw pass.
//
//	passed -events <file> -targets <file> [-targets <file>] -built <file> [-parts <file>]
//	passed -merge <file> -built <file>
//
// The record of a test says what the test used, and not that the way passes in which Bazel builds and starts its target: the run that made the record
// was none of Bazel's. Only Bazel's own run shows that. So the file -built, which the command leaveout reads, gives a target a way only where Bazel
// says in its events (--build_event_json_file) that it passed.
//
// For each target the file keeps what the latest of Bazel's runs of it showed, and when that run began. A target that did not pass there keeps its
// status and no way, so that two files that runs wrote at the same time can be merged: -merge takes the file of the other run into -built, and for
// each target the run that began later counts. A file that cannot be read counts as empty, and the command says so: then no target has a way until
// Bazel passes it again. A target that -parts names ran in part: where it passed, it keeps what it had, since its pass shows nothing of the tests
// that it left out.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// target is what of the answer of the command targets is read here.
type target struct {
	Built string `json:"built"`
}

type seen struct {
	Built  string `json:"built,omitempty"`
	Status string `json:"status"`
	At     int64  `json:"at"`
}

// event is the start of Bazel's run, the end of a test target or the end of the run among Bazel's events.
type event struct {
	ID struct {
		Summary *struct {
			Label string `json:"label"`
		} `json:"testSummary"`
		Start *struct{} `json:"started"`
		Last  *struct{} `json:"buildFinished"`
	} `json:"id"`
	Summary struct {
		Status string `json:"overallStatus"`
	} `json:"testSummary"`
	Started struct {
		Time   time.Time `json:"startTime"`
		Millis string    `json:"startTimeMillis"`
	} `json:"started"`
}

// ends reads how each test target ended, and when the run began. Events that stop before the end of Bazel's run say nothing of the targets that they
// do not name.
func ends(from io.Reader) (ended map[string]string, began int64, err error) {
	ended, whole := map[string]string{}, false
	lines := bufio.NewReader(from)
	for {
		line, err := lines.ReadBytes('\n')
		if len(line) > 1 {
			var e event
			if err := json.Unmarshal(line, &e); err != nil {
				return nil, 0, fmt.Errorf("bazel's events: %w", err)
			}
			whole = whole || e.ID.Last != nil
			if e.ID.Start != nil {
				began = e.Started.Time.UnixMilli()
				if e.Started.Time.IsZero() {
					began, _ = strconv.ParseInt(e.Started.Millis, 10, 64)
				}
			}
			if e.ID.Summary != nil {
				if was, twice := ended[e.ID.Summary.Label]; twice && was != e.Summary.Status {
					e.Summary.Status = was + " and " + e.Summary.Status
				}
				ended[e.ID.Summary.Label] = e.Summary.Status
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, 0, err
		}
	}
	if !whole {
		return nil, 0, errors.New("bazel's events have no end")
	}
	if began <= 0 {
		return nil, 0, errors.New("bazel's events do not say when the run began")
	}
	return ended, began, nil
}

func later(a, b seen) seen {
	switch {
	case a.At != b.At:
		if a.At > b.At {
			return a
		}
		return b
	case a == b:
		return a
	}
	return seen{Status: "two runs that began at the same moment disagree", At: a.At}
}

// note gives the new file: each target that this run tested has what the run saw, a way only where it passed, and every other one keeps what it had.
// So does a target that passed in part: its pass shows nothing of the tests that it left out.
func note(was map[string]seen, ended map[string]string, targets map[string]target, inPart map[string]bool, began int64) map[string]seen {
	now := maps.Clone(was)
	if now == nil {
		now = map[string]seen{}
	}
	for label, how := range ended {
		if inPart[label] && how == "PASSED" {
			continue
		}
		s := seen{Status: how, At: began}
		if built := targets[label].Built; how == "PASSED" {
			s.Built = built
		}
		now[label] = later(now[label], s)
	}
	return now
}

func merge(was, other map[string]seen) map[string]seen {
	now := maps.Clone(was)
	if now == nil {
		now = map[string]seen{}
	}
	for label, s := range other {
		now[label] = later(now[label], s)
	}
	return now
}

func readBuilt(name string) (map[string]seen, error) {
	var out map[string]seen
	err := readJSON(name, &out)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]seen{}, nil
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

func unread(name string, err error) map[string]seen {
	fmt.Printf("passed: %s cannot be read, so it counts as empty and no target in it has a way: %v\n", name, err)
	return map[string]seen{}
}

func run(eventsFile string, targetsFiles []string, builtFile string) error {
	return runIn(eventsFile, targetsFiles, builtFile, "")
}

// runIn notes a run in which the targets that the file lists (what leaveout wrote with -parts) ran in part.
func runIn(eventsFile string, targetsFiles []string, builtFile, listsFile string) error {
	events, err := os.Open(eventsFile)
	if err != nil {
		return err
	}
	defer func() { _ = events.Close() }()
	ended, began, err := ends(events)
	if err != nil {
		return err
	}
	targets := map[string]target{}
	for _, name := range targetsFiles {
		if err := readJSON(name, &targets); err != nil {
			return err
		}
	}
	inPart := map[string]bool{}
	if listsFile != "" {
		text, err := os.ReadFile(listsFile)
		if err != nil {
			return err
		}
		for line := range strings.Lines(string(text)) {
			if label, _, ok := strings.Cut(line, "\t"); ok {
				inPart[label] = true
			}
		}
	}
	was, err := readBuilt(builtFile)
	if err != nil {
		was = unread(builtFile, err)
	}
	now := note(was, ended, targets, inPart, began)
	if err := write(builtFile, now); err != nil {
		return err
	}
	passed := 0
	for label := range ended {
		if now[label].Built != "" {
			passed++
		}
	}
	fmt.Printf("passed: of %d targets that Bazel tested %d passed in a way that is known, and %d targets have one now\n", len(ended), passed, ways(now))
	return nil
}

func mergeFiles(otherFile, builtFile string) error {
	was, err := readBuilt(builtFile)
	if err != nil {
		was = unread(builtFile, err)
	}
	other, err := readBuilt(otherFile)
	now := merge(was, other)
	if err != nil {
		now = unread(otherFile, err)
	}
	if err := write(builtFile, now); err != nil {
		return err
	}
	fmt.Printf("passed: %d targets have a way after the merge\n", ways(now))
	return nil
}

func ways(of map[string]seen) (n int) {
	for _, s := range of {
		if s.Built != "" {
			n++
		}
	}
	return n
}

func write(builtFile string, now map[string]seen) error {
	text, err := json.MarshalIndent(now, "", " ")
	if err != nil {
		return err
	}
	beside, err := os.CreateTemp(filepath.Dir(builtFile), filepath.Base(builtFile)+".*")
	if err != nil {
		return err
	}
	_, err = beside.Write(text)
	if err := errors.Join(err, beside.Close()); err != nil {
		return errors.Join(err, os.Remove(beside.Name()))
	}
	return os.Rename(beside.Name(), builtFile)
}

func readJSON(name string, into any) error {
	text, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(text, into); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func main() {
	events := flag.String("events", "", "Bazel's events of the run, as JSON")
	var targets []string
	flag.Func("targets", "what the command targets wrote at the commit of that run; once for each Go module", func(name string) error {
		targets = append(targets, name)
		return nil
	})
	other := flag.String("merge", "", "the file that another run wrote at the same time, to merge into -built instead of noting a run")
	built := flag.String("built", "", "the file to change: for each target what Bazel's last run of it showed")
	parts := flag.String("parts", "", "what leaveout wrote with -parts: the targets that ran in part, which keep what they had where they passed")
	flag.Parse()
	var err error
	switch {
	case *built == "" || flag.NArg() > 0 || (*other == "") == (*events == "") || (*events == "") != (len(targets) == 0) || (*parts != "" && *events == ""):
		flag.Usage()
		os.Exit(2)
	case *other != "":
		err = mergeFiles(*other, *built)
	default:
		err = runIn(*events, targets, *built, *parts)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "passed:", err)
		os.Exit(1)
	}
}
