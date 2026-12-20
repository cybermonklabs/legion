package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"time"
)

type surfaceFrame struct {
	Sessions  observation `json:"sessions"`
	Interests observation `json:"interests"`
}

func surfaceSets(phase string, count int) []recordSet {
	if phase == "restore-before" || phase == "restore-after" {
		return []recordSet{{"restored", 2, 1}, {"surplus", 2, 2}, {"catchup", count, 1}}
	}
	return []recordSet{{"base", 20000, 1}, {"put", 1, 1}, {"gap", 2, 1}}
}

func decodeObservation(o *observation) error {
	o.decoded = make(map[string][]byte, len(o.Sets))
	for name, runs := range o.Sets {
		chars, err := decodeRuns(runs)
		if err != nil {
			return err
		}
		o.decoded[name] = chars
	}
	return nil
}

// surfaceProblem checks exact values and absences, not just lengths. A role change is judged
// from the session rows' claims, independently of the interest topics that a claim also changes.
func surfaceProblem(frame surfaceFrame, phase string, count int) string {
	sets := surfaceSets(phase, count)
	for _, list := range []struct {
		name string
		o    observation
	}{{"sessions", frame.Sessions}, {"interests", frame.Interests}} {
		o := list.o
		if err := decodeObservation(&o); err != nil {
			return err.Error()
		}
		if o.Status != http.StatusOK || o.Transport != "" {
			return list.name + ": " + answer(o)
		}
		if o.Unknowns != 0 {
			return fmt.Sprintf("%s has %d unknown rows", list.name, o.Unknowns)
		}
		total := 0
		for _, set := range sets {
			for index := range set.count {
				want := byte('.')
				switch phase {
				case "resume-before":
					if set.name == "base" {
						want = '1'
					}
				case "resume-after", "gap":
					if phase == "gap" && list.name == "sessions" {
						if set.name == "gap" && index == 1 {
							want = '1'
						}
					} else {
						if set.name == "base" && index != 19999 {
							want = '1'
							if index == 19998 {
								want = '2'
							}
						}
						if set.name == "put" {
							want = '1'
						}
					}
				case "restore-before":
					if set.name == "restored" || set.name == "surplus" {
						want = '2'
					}
				case "restore-after":
					if set.name == "restored" || set.name == "catchup" {
						want = '1'
					}
				default:
					return "unknown surface phase " + phase
				}
				got := byte('.')
				if index < len(o.decoded[set.name]) {
					got = o.decoded[set.name][index]
				}
				if got != want {
					return fmt.Sprintf("%s %s is %c, want %c", list.name, sessionID(set.name, index), got, want)
				}
				if want != '.' {
					total++
				}
			}
		}
		if o.Rows != total {
			return fmt.Sprintf("%s has %d rows, want %d", list.name, o.Rows, total)
		}
	}
	if phase == "resume-before" || phase == "resume-after" {
		wantCount := 1000
		for index := range 1001 {
			var want []string
			if index < 1000 && !(phase == "resume-after" && index == 4) {
				want = []string{fmt.Sprintf("refill-base-%d", index)}
			}
			if phase == "resume-after" && index == 1000 {
				want = []string{"refill-new"}
			}
			if !slices.Equal(frame.Sessions.Roles[sessionID("base", index)], want) {
				return fmt.Sprintf("session %d roles %v, want %v", index, frame.Sessions.Roles[sessionID("base", index)], want)
			}
		}
		if len(frame.Sessions.Roles) != wantCount {
			return fmt.Sprintf("roles shown on %d sessions, want %d", len(frame.Sessions.Roles), wantCount)
		}
	}
	return ""
}

func runSurface(args []string) error {
	flags := flag.NewFlagSet("surface", flag.ContinueOnError)
	url := flags.String("url", "", "listener URL")
	phase := flags.String("phase", "", "resume-before, resume-after, gap, restore-before or restore-after")
	count := flags.Int("count", 0, "restored catch-up records")
	out := flags.String("out", "", "all observations as JSON lines")
	wait := flags.Duration("wait", 30*time.Second, "wait for exact state; zero captures one answer even when stale")
	if err := flags.Parse(args); err != nil {
		return err
	}
	file, err := os.Create(*out)
	if err != nil {
		return err
	}
	defer file.Close()
	encoder := json.NewEncoder(file)
	client := &http.Client{Timeout: 10 * time.Second}
	deadline := time.Now().Add(*wait)
	for {
		frame := surfaceFrame{
			Sessions:  observeList(context.Background(), client, *url, "sessions", surfaceSets(*phase, *count), true),
			Interests: observe(context.Background(), client, *url, "interests", surfaceSets(*phase, *count)),
		}
		if err := encoder.Encode(frame); err != nil {
			return err
		}
		problem := surfaceProblem(frame, *phase, *count)
		if problem == "" || *wait == 0 {
			return nil
		}
		// Keep the last answer for the judge. Wrong data is a behavioral FAIL, not a setup error.
		if time.Now().After(deadline) {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func readSurface(path string) (surfaceFrame, error) {
	file, err := os.Open(path)
	if err != nil {
		return surfaceFrame{}, err
	}
	defer file.Close()
	var last surfaceFrame
	decoder := json.NewDecoder(file)
	for {
		var frame surfaceFrame
		if err := decoder.Decode(&frame); err == io.EOF {
			break
		} else if err != nil {
			return last, err
		}
		last = frame
	}
	if last.Sessions.Start == 0 || last.Interests.Start == 0 {
		return last, fmt.Errorf("%s has no HTTP evidence", path)
	}
	return last, nil
}
