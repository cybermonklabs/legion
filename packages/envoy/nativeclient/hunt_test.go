package nativeclient

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/sessionmailruns"
)

var huntNumbers = regexp.MustCompile(`[0-9]+(\.[0-9]+)?(e-?[0-9]+)?(ms|µs|h|m|s)*|[0-9a-f]{32}`)

func huntKey(broken []string) string {
	if len(broken) == 0 {
		return ""
	}
	at := max(0, slices.IndexFunc(broken, func(b string) bool { return strings.HasPrefix(b, "unsafe:") }))
	return huntNumbers.ReplaceAllString(broken[at], "#")
}

type huntFind struct {
	Key    string
	N      int
	Seeds  []uint64
	Script sessionmailruns.Script
	Faults []sessionmailruns.At
	Broken []string
	Log    []string
}

// playable says whether the steps still make a run: each moment is there before it is asked for, each message too, and
// no rights are given twice.
func playable(run sessionmailruns.Run) bool {
	known, rights, messages := map[string]bool{"none": true}, "full", 0
	for _, s := range run.Script.Steps {
		if s.Do == "rights" && s.Rights == rights || s.Do == "restore" && !known[s.To] {
			return false
		}
		if s.Do == "rights" {
			rights = s.Rights
		}
		if s.Do == "moment" {
			known[s.Name] = true
		}
		if s.Do == "store" {
			messages += len(s.Kinds) * max(1, s.Count)
		}
		if s.Message != "" {
			n := 0
			fmt.Sscanf(s.Message, "m%d", &n)
			if n > messages {
				return false
			}
		}
	}
	return true
}

func mends(run sessionmailruns.Run) sessionmailruns.Run {
	rights := "full"
	run.Script.Steps = slices.DeleteFunc(slices.Clone(run.Script.Steps), func(s sessionmailruns.Step) bool {
		if s.Do != "rights" {
			return false
		}
		same := s.Rights == rights
		rights = s.Rights
		return same
	})
	return run
}

// plays says false where the model of the service has no answer for a drawn run, and panics. A panic of the core is a
// complaint like any other.
func plays(t *testing.T, all *sessionmailruns.Runs, run sessionmailruns.Run) (out sessionmailruns.Outcome, ok bool) {
	defer func() {
		if x := recover(); x != nil {
			why := fmt.Sprint(x)
			huntPanics[why]++
			if ok = os.Getenv("PANICS") != "" || !strings.HasPrefix(why, "native: a copy that could not be read") && !strings.HasPrefix(why, "no message is called"); ok {
				if os.Getenv("PANICS") != "" {
					fmt.Printf("%s\n%s\n", why, debug.Stack())
				}
				place := regexp.MustCompile(`nativeclient\.\(\*?[a-zA-Z]+\)\.[a-zA-Z]+|nativeclient\.[a-z][a-zA-Z]+`).FindAllString(string(debug.Stack()), -1)
				if i := slices.Index(place, "nativeclient.playOne"); i >= 0 {
					place = place[:i]
				}
				place = place[:min(8, len(place))]
				out = sessionmailruns.Outcome{Broken: []string{"panic: " + why + " in " + strings.Join(place, " < ")}}
			}
		}
	}()
	return playOne(t, all, run), true
}

var huntPanics = map[string]int{}

// hunt plays the drawn runs of SEEDS, with MORE=1 those of RandomMore, and writes to FINDS one line for each kind of
// complaint: how often it came first, and the shortest run that shows it, shortened as far as it goes.
func hunt(t *testing.T, all *sessionmailruns.Runs) {
	var from, to uint64
	if _, err := fmt.Sscanf(os.Getenv("SEEDS"), "%d-%d", &from, &to); err != nil {
		t.Fatal(err)
	}
	draw := all.Random
	if os.Getenv("MORE") != "" {
		draw = all.RandomMore
	}
	begun, found, broken, unplayable := time.Now(), map[string]*huntFind{}, 0, 0
	for seed := from; seed < to; seed++ {
		run := mends(draw(seed))
		if !playable(run) {
			continue
		}
		out, ok := plays(t, all, run)
		if !ok {
			unplayable++
			continue
		}
		key := huntKey(out.Broken)
		if key == "" {
			continue
		}
		broken++
		f := found[key]
		if f == nil {
			f = &huntFind{Key: key, Script: run.Script, Faults: run.Faults}
			found[key] = f
		}
		f.N++
		if len(f.Seeds) < 12 {
			f.Seeds = append(f.Seeds, seed)
		}
		if len(run.Script.Steps)+len(run.Faults) < len(f.Script.Steps)+len(f.Faults) {
			f.Script, f.Faults = run.Script, run.Faults
		}
	}
	played := time.Since(begun)
	to_, err := os.Create(os.Getenv("FINDS"))
	if err != nil {
		t.Fatal(err)
	}
	defer to_.Close()
	line := json.NewEncoder(to_)
	for key, f := range found {
		run := sessionmailruns.Run{Script: f.Script, Faults: f.Faults}
		shows := func(less sessionmailruns.Run) bool {
			if !playable(less) {
				return false
			}
			out, ok := plays(t, all, less)
			return ok && huntKey(out.Broken) == key
		}
		for again := true; again; {
			again = false
			for i := len(run.Script.Steps) - 1; i >= 0; i-- {
				if s := run.Script.Steps[i]; s.Do == "start" && s.At == 0 {
					continue
				}
				less := run
				less.Script.Steps = slices.Delete(slices.Clone(run.Script.Steps), i, i+1)
				if shows(less) {
					run, again = less, true
				}
			}
			for i := len(run.Faults) - 1; i >= 0; i-- {
				less := run
				less.Faults = slices.Delete(slices.Clone(run.Faults), i, i+1)
				if shows(less) {
					run, again = less, true
				}
			}
		}
		out, _ := plays(t, all, run)
		f.Script, f.Faults, f.Broken, f.Log = run.Script, run.Faults, out.Broken, out.Log
		if err := line.Encode(f); err != nil {
			t.Fatal(err)
		}
	}
	for why, n := range huntPanics {
		fmt.Printf("unplayable %d times: %.200s\n", n, why)
	}
	fmt.Printf("seeds %d to %d: %d broken, %d kinds, played in %s, shortened by %s\n", from, to, broken, len(found), played.Round(time.Second), time.Since(begun).Round(time.Second))
}
