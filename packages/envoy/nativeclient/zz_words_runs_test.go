package nativeclient_test

import (
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/rolemailruns"
)

func TestZZWords(t *testing.T) {
	raw, err := os.ReadFile("../../contracts/fixtures/envoy-native/role-mail-runs.json")
	if err != nil {
		t.Fatal(err)
	}
	runs, err := rolemailruns.Read(raw)
	if err != nil {
		t.Fatal(err)
	}
	base := func(s rolemailruns.Script) rolemailruns.Outcome {
		return rolemailruns.Play(t, runs, rolemailruns.Run{Script: s}, 10*time.Second, startRunsClient)
	}
	begun := time.Now()
	plays := runs.Words.Plays
	if i, err := strconv.Atoi(os.Getenv("ZZEVERY")); err == nil {
		plays = runs.Words.Every[i : i+1]
	}
	list := runs.WordsRuns(plays, base)
	t.Logf("%d runs, listed in %s", len(list), time.Since(begun))
	for _, run := range list {
		t.Run(run.String(), func(t *testing.T) {
			t.Parallel()
			out := rolemailruns.Play(t, runs, run, 10*time.Second, startRunsClient)
			for tries := 1; out.Missed && tries < 20; tries++ {
				out = rolemailruns.Play(t, runs, run, 10*time.Second, startRunsClient)
			}
			if out.Missed && len(out.Broken) == 1 {
				t.Skip("the call that the fault is for did not go out in 20 plays")
			}
			if len(out.Broken) > 0 {
				t.Errorf("%s\n%s", strings.Join(out.Broken, "\n"), strings.Join(out.Log, "\n"))
			}
		})
	}
}
