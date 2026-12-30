package nativeclient

import (
	"fmt"
	"os"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/runclock"
	"github.com/sjawhar/envoy/internal/sessionmailruns"
)

// The most calls of one kind, and the most turns of the client's loop, in one moment and in one minute of the run's own
// time, and the most processor time and real time that one run may take.
const (
	roundCallsInAMoment = 40
	roundCallsInAMinute = 300
	roundTurnsInAMoment = 3000
	roundTurnsInAMinute = 20000
	roundProcessorTime  = 3 * time.Second
	roundRealTime       = 3 * time.Minute
)

// roundCount counts what one kind of call does in the present moment and in the present minute.
type roundCount struct {
	at, minute         time.Time
	inMoment, inMinute int
}

var (
	// roundWhy says of a run that was cut what went round in it, and roundAt when.
	roundWhy    string
	roundAt     time.Time
	roundCounts map[string]*roundCount
	// roundMost is the most that any run of this process has counted, each kind with its number in a moment and in a minute.
	roundMost = map[string][2]int{}
	// roundPlayed is the run that plays now.
	roundPlayed atomic.Pointer[roundPlay]
)

type roundPlay struct {
	run       sessionmailruns.Run
	began     time.Time
	processor time.Duration
}

func roundBegins() { roundWhy, roundAt, roundCounts = "", time.Time{}, map[string]*roundCount{} }

// goesRound counts one call of this kind, and cuts the run where there are too many: the library does nothing from then on.
func (c *thinClient) goesRound(kind string, inAMoment, inAMinute int) bool {
	now, n := runclock.Now(), roundCounts[kind]
	if n == nil {
		n = &roundCount{}
		roundCounts[kind] = n
	}
	if !n.at.Equal(now) {
		n.at, n.inMoment = now, 0
	}
	if now.Sub(n.minute) >= time.Minute {
		n.minute, n.inMinute = now, 0
	}
	n.inMoment++
	n.inMinute++
	most := roundMost[kind]
	roundMost[kind] = [2]int{max(most[0], n.inMoment), max(most[1], n.inMinute)}
	if n.inMoment <= inAMoment && n.inMinute <= inAMinute {
		return false
	}
	c.over = true
	if roundWhy == "" {
		roundAt, roundWhy = now, fmt.Sprintf("goes round: more than %d times %s in one minute", inAMinute, kind)
		if n.inMoment > inAMoment {
			roundWhy = fmt.Sprintf("goes round: more than %d times %s in one moment", inAMoment, kind)
		}
	}
	return true
}

// roundCuts leaves of a run that was cut what came before.
func roundCuts(out sessionmailruns.Outcome) sessionmailruns.Outcome {
	if roundWhy == "" {
		return out
	}
	at := roundAt.Sub(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)).Seconds()
	log := out.Log
	out.Log, out.Broken = nil, nil
	for _, l := range log {
		var t float64
		if _, err := fmt.Sscan(l, &t); err == nil && t > at+0.005 {
			break
		}
		out.Log = append(out.Log, l)
		if _, said, ok := strings.Cut(l, "!!!! "); ok {
			out.Broken = append(out.Broken, said)
		}
	}
	out.Log = append(out.Log, fmt.Sprintf("%8.2f  !!!! %s", at, roundWhy))
	out.Broken = append(out.Broken, roundWhy)
	return out
}

func roundProcessor() time.Duration {
	var used syscall.Rusage
	syscall.Getrusage(syscall.RUSAGE_SELF, &used)
	return time.Duration(used.Utime.Nano() + used.Stime.Nano())
}

// roundWatches calls ends, once, for a run that does not end by itself, and then ends the process: a loop that never comes
// back to the client can be stopped by nothing else. While ends runs, the run's own goroutine is still in its loop, and so
// nothing else touches what the share has.
func roundWatches(ends func(run sessionmailruns.Run, why string)) {
	go func() {
		for {
			time.Sleep(250 * time.Millisecond)
			p := roundPlayed.Load()
			if p == nil || roundProcessor()-p.processor < roundProcessorTime && time.Since(p.began) < roundRealTime {
				continue
			}
			places := roundPlaces()
			for range 8 {
				time.Sleep(20 * time.Millisecond)
				places = roundCommon(places, roundPlaces())
			}
			if roundPlayed.Load() != p {
				continue
			}
			ends(p.run, "goes round: the library does not come back from "+strings.Join(places[:min(6, len(places))], " < "))
			os.Exit(3)
		}
	}()
}

var roundPlace = regexp.MustCompile(`nativeclient\.\(\*?[a-zA-Z]+\)\.[a-zA-Z]+|nativeclient\.[a-z][a-zA-Z]+|sessionmailruns\.\(\*?[a-zA-Z]+\)\.[a-zA-Z]+`)

// roundPlaces are the functions in which the run is, the innermost first.
func roundPlaces() (places []string) {
	stacks := make([]byte, 1<<20)
	stacks = stacks[:runtime.Stack(stacks, true)]
	for _, s := range strings.Split(string(stacks), "\n\n") {
		inner, _, plays := strings.Cut(s, "nativeclient.playOne")
		if !plays {
			continue
		}
		for _, l := range strings.Split(inner, "\n") {
			if p := roundPlace.FindString(l); p != "" && !strings.HasPrefix(l, "\t") && !strings.HasPrefix(l, "created by") {
				places = append(places, p)
			}
		}
	}
	return places
}

// roundCommon are the outer places that both have: the loop is in the innermost of them.
func roundCommon(a, b []string) []string {
	n := 0
	for n < min(len(a), len(b)) && a[len(a)-1-n] == b[len(b)-1-n] {
		n++
	}
	return a[len(a)-n:]
}
