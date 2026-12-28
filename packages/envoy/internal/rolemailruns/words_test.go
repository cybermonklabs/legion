package rolemailruns_test

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/rolemailruns"
)

func playUntilMet(t *testing.T, runs rolemailruns.Runs, run rolemailruns.Run, how string) (out rolemailruns.Outcome) {
	for tries := 0; tries == 0 || out.Missed && tries < 20; tries++ {
		out = rolemailruns.Play(t, runs, run, sampleWaits, start(how))
	}
	return out
}

func TestTheWordsComeInEveryOrder(t *testing.T) {
	runs := read(t)
	for _, p := range []struct{ words, events, want int }{{1, 0, 4}, {2, 0, 16}, {0, 1, 3}, {1, 1, 24}, {4, 0, 256}, {2, 2, 864}} {
		play := runs.Words.Plays[0]
		play.Words, play.Events, play.Calls = p.words, p.events, 0
		names := map[string]bool{}
		for _, run := range runs.WordsRuns([]rolemailruns.WordsPlay{play}, func(rolemailruns.Script) rolemailruns.Outcome { return rolemailruns.Outcome{} }) {
			names[run.String()] = true
		}
		if want := p.want * len(runs.Words.Starts) * len(play.Apart); len(names) != want {
			t.Errorf("%d words with %d events come in %d orders from all starts, want %d", p.words, p.events, len(names), want)
		}
	}
}

func TestWordsThatMeanNothingAreRefused(t *testing.T) {
	raw := readFile(t)
	at := bytes.LastIndex(raw, []byte(`"words": {`))
	for _, change := range [][2]string{
		{`"role": "b",`, `"role": "c",`},
		{`{ "do": "host_claim" }`, `{ "do": "host_asks" }`},
		{`"rights": "narrow"`, `"rights": "small"`},
		{`"request_lost"`, `"request_gone"`},
	} {
		wrong := slices.Concat(raw[:at], bytes.Replace(raw[at:], []byte(change[0]), []byte(change[1]), 1))
		if bytes.Equal(wrong, raw) {
			t.Fatalf("the words do not have %s", change[0])
		}
		if _, err := rolemailruns.Read(wrong); err == nil {
			t.Errorf("a file with %s in its words is read", change[1])
		}
	}
}

func TestTheRightClientsHoldInTheWords(t *testing.T) {
	runs := read(t)
	for first, how := range []string{sound, quick, slow} {
		plays, share := runs.Words.Plays, 12
		if *every {
			share = 1
		}
		if *every && how == sound {
			plays = slices.Concat(plays, runs.Words.Every)
		}
		t.Run(how, func(t *testing.T) {
			for i, run := range runs.WordsRuns(plays, base(t, runs, how)) {
				if i%share != first%share {
					continue
				}
				t.Run(run.String(), func(t *testing.T) {
					t.Parallel()
					out := playUntilMet(t, runs, run, how)
					if out.Missed && len(out.Broken) == 1 {
						t.Skip("the call that the fault is for did not go out in 20 plays")
					}
					if len(out.Broken) > 0 {
						t.Errorf("%s\n%s", strings.Join(out.Broken, "\n"), strings.Join(out.Log, "\n"))
					}
				})
			}
		})
	}
}

func TestEachBrokenClientIsFoundInTheWords(t *testing.T) {
	runs := read(t)
	byName := map[string]rolemailruns.Run{}
	for _, run := range runs.WordsRuns(runs.Words.Plays, base(t, runs, "")) {
		byName[run.String()] = run
	}
	for _, c := range []struct{ how, run, text string }{
		{"repeats a claim by force after a softer word", "nobody has the role: claim by force, claim, 1s apart/claim b 2, answer_unavailable", "epoch: a claim of * goes out by force, and the host has not asked for that"},
		{"claims by force what it has just got", "nobody has the role: claim by force, claim by force, 1s apart/claim b 2, request_lost", "epoch: a claim of * goes out by force, and the host has not asked for that"},
		{"asks for the holder again after not_allowed", "nobody has the role: claim by force, rights narrow, 1s apart/read b 1, answer_unreadable", "no spin: the same * goes again after *, and nothing had moved"},
		{"keeps the wish by force after not_allowed", "this session has it: claim by force, rights narrow, 1s apart/read b 1, answer_unreadable", "only what it may get: a claim of * goes out after a not_allowed for the present rights"},
		{"says held after the host gave the role up", "this session has it: release, 0s apart/release b 1, answer_lost", "epoch: 5 seconds after a superseded, the host still takes role * for held"},
	} {
		t.Run(c.how, func(t *testing.T) {
			t.Parallel()
			run, ok := byName[c.run]
			if !ok {
				t.Fatalf("the words have no run %q", c.run)
			}
			out := playUntilMet(t, runs, run, c.how)
			if !slices.ContainsFunc(out.Broken, func(b string) bool { return fits(b, c.text) }) {
				t.Errorf("%s does not find it by %q: %q", c.run, c.text, out.Broken)
			}
		})
	}
}
