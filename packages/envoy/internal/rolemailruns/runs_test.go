package rolemailruns_test

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/rolemailruns"
)

const file = "../../../contracts/fixtures/envoy-native/role-mail-runs.json"

func read(t *testing.T) rolemailruns.Runs {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	runs, err := rolemailruns.Read(raw)
	if err != nil {
		t.Fatal(err)
	}
	return runs
}

func TestEachScriptAsItStands(t *testing.T) {
	runs := read(t)
	for _, s := range runs.Scripts {
		t.Run(s.Name, func(t *testing.T) {
			out := rolemailruns.Play(t, runs, rolemailruns.Run{Script: s}, bound(), client(os.Getenv("BREAKS")))
			if len(out.Broken) > 0 || os.Getenv("LOG") != "" {
				t.Log("\n" + strings.Join(out.Log, "\n"))
			}
			for _, b := range out.Broken {
				t.Error(b)
			}
		})
	}
}

func TestTheFaultRuns(t *testing.T) {
	runs := read(t)
	list := runs.Single()
	switch os.Getenv("MIXED") {
	case "stuck":
		list = runs.StuckRuns()
	case "1":
		list = runs.MixedRuns()
	}
	only, broken := os.Getenv("ONLY"), os.Getenv("BREAKS")
	for i, r := range list {
		if only != "" && r.String() != only {
			continue
		}
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			out := rolemailruns.Play(t, runs, r, bound(), client(broken))
			if os.Getenv("LOG") != "" {
				t.Log("\n" + strings.Join(out.Log, "\n"))
			}
			for _, b := range out.Broken {
				t.Errorf("%s: %s", r, b)
			}
		})
	}
	t.Logf("%d runs", len(list))
}

// realClient starts the real library, where this tree has it.
var realClient rolemailruns.Start

func client(broken string) rolemailruns.Start {
	if os.Getenv("CLIENT") == "library" {
		return realClient
	}
	return start(broken)
}

func bound() time.Duration {
	if os.Getenv("CLIENT") == "library" {
		return 10 * time.Second
	}
	return 20 * time.Second
}
