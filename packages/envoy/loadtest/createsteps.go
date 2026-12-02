package main

import (
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

// loadgen create-steps: from Dispatch's access log, how long its issue creates waited on their two
// searches of the project, the near-copy gate before the write and the related-item check after
// it, which each create's line names (accesslog.NoteCreateSteps: near_copy_step, near_copy_ms,
// related_check_step, related_check_ms), beside the whole create's time (README.md, The create's
// steps). The write family's figures for the same run are the load test's judge report's.

// accessLineMarker is what every access-log line carries, before the line is split.
const accessLineMarker = `msg="` + accesslog.Message + `"`

// createRoutes are the routes of an issue create, whose lines name the two steps.
var createRoutes = map[string]bool{"/api/v1/issues": true, "/api/v2/issues": true}

// The access line's members of the create's two steps (accesslog.NoteCreateSteps).
const (
	nearCopyStepMember     = "near_copy_step"
	nearCopyMSMember       = "near_copy_ms"
	relatedCheckStepMember = "related_check_step"
	relatedCheckMSMember   = "related_check_ms"
)

// createStepTimes is one step over the creates: how many named each word, and, sorted, the time of
// each create that ran it (one whose line names the step's _ms).
type createStepTimes struct {
	words map[string]int
	ms    []float64
}

// createSteps is what create-steps prints of one access log.
type createSteps struct {
	creates                int
	nearCopy, relatedCheck createStepTimes
	// bothMS is, sorted, the gate's time plus the check's of each create that ran both, and
	// createMS each create's elapsed_ms.
	bothMS, createMS []float64
}

// readCreateSteps reads every access-log line of the log files at paths.
func readCreateSteps(paths []string) (createSteps, error) {
	steps := createSteps{
		nearCopy:     createStepTimes{words: map[string]int{}},
		relatedCheck: createStepTimes{words: map[string]int{}},
	}
	err := readServerLog(paths, accessLineMarker, func(fields map[string]string) error {
		if fields["msg"] != accesslog.Message || fields["method"] != http.MethodPost || !createRoutes[fields["route"]] {
			return nil
		}
		elapsed, err := accessLineMS(fields, "elapsed_ms")
		if err != nil || elapsed == nil {
			return fmt.Errorf("an access-log line's elapsed_ms: %v (%v)", err, fields)
		}
		steps.creates++
		steps.createMS = append(steps.createMS, *elapsed)
		gate, err := steps.nearCopy.add(fields, nearCopyStepMember, nearCopyMSMember)
		if err != nil {
			return err
		}
		check, err := steps.relatedCheck.add(fields, relatedCheckStepMember, relatedCheckMSMember)
		if err != nil {
			return err
		}
		if gate != nil && check != nil {
			steps.bothMS = append(steps.bothMS, *gate+*check)
		}
		return nil
	})
	for _, sorted := range [][]float64{steps.nearCopy.ms, steps.relatedCheck.ms, steps.bothMS, steps.createMS} {
		slices.Sort(sorted)
	}
	return steps, err
}

// add counts one create's step, named by its line's step and ms members, and answers its time,
// nil for a step that did not run.
func (s *createStepTimes) add(fields map[string]string, stepMember, msMember string) (*float64, error) {
	if word, ok := fields[stepMember]; ok {
		s.words[word]++
	}
	ms, err := accessLineMS(fields, msMember)
	if err != nil {
		return nil, err
	}
	if ms != nil {
		s.ms = append(s.ms, *ms)
	}
	return ms, nil
}

// accessLineMS is an access-log line's member in milliseconds, nil where the line names none.
func accessLineMS(fields map[string]string, member string) (*float64, error) {
	text, ok := fields[member]
	if !ok {
		return nil, nil
	}
	ms, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return nil, fmt.Errorf("%s=%q: %w", member, text, err)
	}
	return &ms, nil
}

// print writes the steps as create-steps prints them.
func (steps createSteps) print(w io.Writer) {
	fmt.Fprintf(w, "creates: %d (POST /api/v1/issues and POST /api/v2/issues)\n", steps.creates)
	for _, step := range []struct {
		name, member string
		times        createStepTimes
	}{
		{"near-copy gate", nearCopyStepMember, steps.nearCopy},
		{"related-item check", relatedCheckStepMember, steps.relatedCheck},
	} {
		fmt.Fprintf(w, "%s: %d creates ran it (%s: %s); ms p95 %s, p99 %s\n", step.name, len(step.times.ms), step.member,
			wordCounts(step.times.words), percentileMS(step.times.ms, 95), percentileMS(step.times.ms, 99))
	}
	fmt.Fprintf(w, "both steps, summed: %d creates ran both; ms p95 %s, p99 %s\n", len(steps.bothMS), percentileMS(steps.bothMS, 95), percentileMS(steps.bothMS, 99))
	fmt.Fprintf(w, "the whole create: ms p95 %s, p99 %s\n", percentileMS(steps.createMS, 95), percentileMS(steps.createMS, 99))
}

// wordCounts is each step word and how many creates named it, in the words' order.
func wordCounts(words map[string]int) string {
	names := make([]string, 0, len(words))
	for word := range words {
		names = append(names, word)
	}
	slices.Sort(names)
	counts := make([]string, 0, len(names))
	for _, word := range names {
		counts = append(counts, word+" "+strconv.Itoa(words[word]))
	}
	if len(counts) == 0 {
		return "no step named"
	}
	return strings.Join(counts, ", ")
}

func runCreateSteps(args []string) error {
	fs := flag.NewFlagSet("create-steps", flag.ExitOnError)
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: loadgen create-steps <access log>...")
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	if fs.NArg() == 0 {
		fs.Usage()
		return fmt.Errorf("name the log files of the run's Dispatch processes")
	}
	steps, err := readCreateSteps(fs.Args())
	if err != nil {
		return err
	}
	if steps.creates == 0 {
		return fmt.Errorf("the logs hold no access-log line of POST /api/v1/issues or POST /api/v2/issues")
	}
	steps.print(os.Stdout)
	return nil
}
