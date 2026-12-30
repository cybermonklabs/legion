package nativeclient

import (
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/sessionmailruns"
)

// The plays are set by the environment. RUNS is the file of the scripts. PLAY is "scripts", for each script as it stands,
// "faults", for every SHARE-th single fault too, "seeds", for the drawn runs of SEEDS=from-to, or the name of one run.
// VERDICTS gets a line for each run, and LOGS, if it is set, the log of each run as gzip.
func TestPlay(t *testing.T) {
	raw, err := os.ReadFile(os.Getenv("RUNS"))
	if err != nil {
		t.Fatal(err)
	}
	all, err := sessionmailruns.Read(raw)
	if err != nil {
		t.Fatal(err)
	}
	all.Form = libraryForm()
	file, err := os.Create(os.Getenv("VERDICTS"))
	if err != nil {
		t.Fatal(err)
	}
	verdicts, logs := bufio.NewWriter(file), io.Discard
	if name := os.Getenv("LOGS"); name != "" {
		to, err := os.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		zip, _ := gzip.NewWriterLevel(to, gzip.BestSpeed)
		logs = zip
		defer func() { zip.Close(); to.Close() }()
	}
	defer func() { verdicts.Flush(); file.Close() }()
	n, broken, begun := 0, 0, time.Now()
	play := func(run sessionmailruns.Run) sessionmailruns.Outcome {
		out, ok := plays(t, &all, run)
		if !ok {
			return out
		}
		n++
		what := "held"
		if len(out.Broken) > 0 {
			broken++
			what = "broken"
		}
		if out.Missed {
			what += " missed"
		}
		name := strings.ReplaceAll(run.String(), " ", "_")
		words, _ := json.Marshal(out.Broken)
		fmt.Fprintf(verdicts, "%s\t%s\t%s\n", name, what, words)
		fmt.Fprintf(logs, "=== RUN T/%s %s\n%s\n", name, what, strings.Join(out.Log, "\n"))
		return out
	}
	what := os.Getenv("PLAY")
	switch what {
	case "scripts":
		for _, s := range all.Scripts {
			play(sessionmailruns.Run{Script: s})
		}
	case "faults":
		share := 1
		fmt.Sscan(os.Getenv("SHARE"), &share)
		for i, run := range all.Single(func(s sessionmailruns.Script) sessionmailruns.Outcome { return play(sessionmailruns.Run{Script: s}) }) {
			if i%share == 0 {
				play(run)
			}
		}
	case "seeds":
		var from, to uint64
		if _, err := fmt.Sscanf(os.Getenv("SEEDS"), "%d-%d", &from, &to); err != nil {
			t.Fatal(err)
		}
		draw := all.Random
		if os.Getenv("MORE") != "" {
			draw = all.RandomMore
		}
		for seed := from; seed < to; seed++ {
			if run := mends(draw(seed)); playable(run) {
				play(run)
			}
		}
	case "near":
		near(t, func(run sessionmailruns.Run) sessionmailruns.Outcome { return playOne(t, &all, run) })
		return
	case "hunt":
		hunt(t, &all)
		return
	default:
		name, at, _ := strings.Cut(what, "/")
		for _, s := range all.Scripts {
			if s.Name != name {
				continue
			}
			run := sessionmailruns.Run{Script: s}
			for _, one := range strings.Split(at, " + ") {
				if call, fault, ok := strings.Cut(one, ", "); ok {
					run.Faults = append(run.Faults, sessionmailruns.At{Call: call, Fault: sessionmailruns.Fault{Name: fault}})
				}
			}
			out := play(run)
			fmt.Println(strings.Join(out.Log, "\n"))
		}
	}
	took := time.Since(begun)
	for why, times := range huntPanics {
		fmt.Printf("panicked %d times: %.200s\n", times, why)
	}
	fmt.Printf("%s: %d runs, %d broken, in %s, %.2f ms each\n", what, n, broken, took.Round(time.Millisecond), took.Seconds()*1000/float64(max(n, 1)))
}

var thinFixed = os.Getenv("FIXED") != ""

func playOne(t *testing.T, all *sessionmailruns.Runs, run sessionmailruns.Run) sessionmailruns.Outcome {
	digest := sha256.Sum256([]byte(run.String()))
	thinRandom = rand.New(rand.NewPCG(binary.BigEndian.Uint64(digest[:8]), binary.BigEndian.Uint64(digest[8:16])))
	times := DefaultTimes()
	thinUnsafe = 0
	roundBegins()
	roundPlayed.Store(&roundPlay{run, time.Now(), roundProcessor()})
	defer roundPlayed.Store(nil)
	out := sessionmailruns.Play(t, all, run, times.End+times.Farewell, startThinClient)
	if thinUnsafe > 0 {
		out.Broken = append(out.Broken, fmt.Sprintf("unsafe: the core's check before a receipt fails %d times", thinUnsafe))
	}
	return roundCuts(out)
}
