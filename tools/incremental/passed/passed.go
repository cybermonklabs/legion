// Command passed notes how Bazel built and started each target that it saw pass.
//
//	passed -events <file> -targets <file> [-targets <file>] -built <file>
//
// The record of a test says what the test used, and not that the way passes in which Bazel builds and starts its target: the run that made the record
// was none of Bazel's. Only Bazel's own run shows that. So the file -built, which the command leaveout reads, changes for a target only where Bazel
// says in its events (--build_event_json_file) that it passed.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// target is what of the answer of the command targets is read here.
type target struct {
	Built string `json:"built"`
}

// event is the end of a test target among Bazel's events.
type event struct {
	ID struct {
		Summary *struct {
			Label string `json:"label"`
		} `json:"testSummary"`
		Last *struct{} `json:"buildFinished"`
	} `json:"id"`
	Summary struct {
		Status string `json:"overallStatus"`
	} `json:"testSummary"`
}

// ends reads how each test target ended. Events that stop before the end of Bazel's run say nothing of the targets that they do not name.
func ends(from io.Reader) (map[string]string, error) {
	out, whole := map[string]string{}, false
	lines := bufio.NewReader(from)
	for {
		line, err := lines.ReadBytes('\n')
		if len(line) > 1 {
			var e event
			if err := json.Unmarshal(line, &e); err != nil {
				return nil, fmt.Errorf("bazel's events: %w", err)
			}
			whole = whole || e.ID.Last != nil
			if e.ID.Summary != nil {
				if was, twice := out[e.ID.Summary.Label]; twice && was != e.Summary.Status {
					e.Summary.Status = was + " and " + e.Summary.Status
				}
				out[e.ID.Summary.Label] = e.Summary.Status
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	if !whole {
		return nil, errors.New("bazel's events have no end")
	}
	return out, nil
}

// note gives the new file: a target that passed has the way of this run, one that did not pass has none any more, and every other one keeps what it
// had.
func note(was map[string]string, ended map[string]string, targets map[string]target) (now map[string]string, passed int) {
	now = map[string]string{}
	for label, built := range was {
		if _, ran := ended[label]; !ran {
			now[label] = built
		}
	}
	for label, how := range ended {
		if built := targets[label].Built; how == "PASSED" && built != "" {
			now[label] = built
			passed++
		}
	}
	return now, passed
}

func run(eventsFile string, targetsFiles []string, builtFile string) error {
	events, err := os.Open(eventsFile)
	if err != nil {
		return err
	}
	defer func() { _ = events.Close() }()
	ended, err := ends(events)
	if err != nil {
		return err
	}
	targets := map[string]target{}
	for _, name := range targetsFiles {
		if err := readJSON(name, &targets); err != nil {
			return err
		}
	}
	was := map[string]string{}
	if err := readJSON(builtFile, &was); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	now, passed := note(was, ended, targets)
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
	if err := os.Rename(beside.Name(), builtFile); err != nil {
		return err
	}
	fmt.Printf("passed: of %d targets that Bazel tested %d passed in a way that is known, and %d targets have one now\n", len(ended), passed, len(now))
	return nil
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
	built := flag.String("built", "", "the file to change: for each target how Bazel built and started it when it last passed")
	flag.Parse()
	if *events == "" || len(targets) == 0 || *built == "" || flag.NArg() > 0 {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(*events, targets, *built); err != nil {
		fmt.Fprintln(os.Stderr, "passed:", err)
		os.Exit(1)
	}
}
