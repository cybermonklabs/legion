package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type offlineTools struct {
	*fakeCampaignTools
}

func (o offlineTools) refuse(read string) error {
	o.cluster.t.Errorf("the campaign with a file of facts read %s itself", read)
	return errors.New("no " + read + " on this pod")
}

func (o offlineTools) MergeBase(context.Context, string, string) (string, error) {
	return "", o.refuse("git's merge base")
}

func (o offlineTools) ImageDigest(context.Context, string, string) (string, error) {
	return "", o.refuse("the image registry")
}

func (o offlineTools) StoreMigrations(context.Context, string, string) (map[string]string, error) {
	return nil, o.refuse("git's migrations")
}

func (o offlineTools) UnruledTables(context.Context, string, string, string) ([]string, error) {
	return nil, o.refuse("the rules database")
}

func (o offlineTools) MeaningBounds(context.Context, string, string, string, string, []string) (string, error) {
	return "", o.refuse("the exact-read bounds")
}

func writeTestFacts(t *testing.T, tc *testCampaign, more ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "facts.json")
	args := []string{"-out", path, "-server-commit", testFullServerCommit, "-base-commit", testBaseCommit}
	for _, flag := range []string{"-repo", "-rules-seed-dsn-file", "-named-changes", "-harness-loadgen"} {
		args = append(args, flag, argAfter(tc.start, flag))
	}
	for _, constant := range checkArgs(tc.start, "-depth-constant") {
		args = append(args, "-depth-constant", constant)
	}
	if err := campaignFactsCommand(t.Context(), append(args, more...), tc.tools); err != nil {
		t.Fatalf("campaign-facts ended with %v", err)
	}
	return path
}

func TestCampaignHasTheSameStateFromAFileOfFactsAsFromItsOwnReads(t *testing.T) {
	t.Parallel()
	online := newTestCampaign(t, nil)
	facts := writeTestFacts(t, online)
	start := append(testDryRunStart(online.start), "-campaign", "c9502")
	if err := online.run(start...); err != nil {
		t.Fatalf("the campaign with its own reads ended with %v; it printed:\n%s", err, &online.out)
	}
	want, err := os.ReadFile(filepath.Join(online.state, campaignStateFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{argAfter(start, "-repo"), argAfter(start, "-rules-seed-dsn-file")} {
		if err := os.RemoveAll(gone); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Rename(online.state, online.state+"-online"); err != nil {
		t.Fatal(err)
	}
	offline := newTestCampaign(t, nil)
	offline.state, offline.cluster.state, offline.start = online.state, online.state, online.start
	if err := offline.runOn(offline.cluster, offlineTools{offline.tools}, append(start, "-facts", facts)...); err != nil {
		t.Fatalf("the campaign with a file of facts ended with %v; it printed:\n%s", err, &offline.out)
	}
	got, err := os.ReadFile(filepath.Join(offline.state, campaignStateFile))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		at := 0
		for at < min(len(got), len(want)) && got[at] == want[at] {
			at++
		}
		t.Errorf("the two states differ from byte %d on:\n%s\nwith the file, and with the campaign's own reads:\n%s", at, got[max(0, at-200):min(len(got), at+200)], want[max(0, at-200):min(len(want), at+200)])
	}
}

func TestCampaignRefusesFactsOfAnotherServerBaseProgramOrConstants(t *testing.T) {
	t.Parallel()
	const other = "abcdefabcdefabcdefabcdefabcdefabcdefabcd"
	for _, test := range []struct {
		name  string
		start func(t *testing.T, tc *testCampaign, args []string) []string
		words []string
	}{
		{"another server commit", func(_ *testing.T, _ *testCampaign, args []string) []string {
			return append(args, "-server-commit", other)
		},
			[]string{"server commit", testFullServerCommit, other}},
		{"another base commit", func(_ *testing.T, _ *testCampaign, args []string) []string {
			return append(args, "-base-commit", other)
		},
			[]string{"base commit", testBaseCommit, other}},
		{"another program", func(t *testing.T, tc *testCampaign, args []string) []string {
			if err := os.WriteFile(argAfter(tc.start, "-harness-loadgen"), []byte("another program\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			return args
		}, []string{"program", sha256Hex([]byte("another program\n"))}},
		{"another list of constants", func(_ *testing.T, tc *testCampaign, args []string) []string {
			return append(args, "-depth-constant", testCheckNames[0]+"=api.another")
		}, []string{"depth constants", "api.another"}},
		{"a file of another kind", func(_ *testing.T, tc *testCampaign, args []string) []string {
			return append(args, "-facts", argAfter(tc.start, "-named-changes"))
		}, []string{"-facts"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, nil)
			facts := writeTestFacts(t, tc)
			refusesStart(t, tc, test.start(t, tc, append(slices.Clone(tc.start), "-facts", facts)), append(test.words, "campaign-facts")...)
		})
	}
}

func TestCampaignTakenUpOnAnotherPodHasItsFacts(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	start := append(dropFlags(testDryRunStart(tc.start), "-repo", "-rules-seed-dsn-file", "-recall-command", "-recall-input", "-recall-goarch",
		"-recall-build-lock", "-recall-root-issue", "-recall-source", "-recall-commit", "-recall-time"), "-no-recall-check", "-facts", writeTestFacts(t, tc))
	start = slices.DeleteFunc(start, func(a string) bool { return a == "-recall-launcher" })
	tools := offlineTools{tc.tools}
	tc.cluster.loseAt = func(j *campaignJob, before bool) bool { return j.Role == campaignRolePrepare && before }
	if err := tc.runOn(tc.cluster, tools, start...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the start ended with %v, want the pod lost before the first copy; it printed:\n%s", err, &tc.out)
	}
	c := campaign{dir: tc.state, st: tc.stateNow()}
	held := factsTools{campaignTools: tools, c: &c}
	for name, read := range map[string]func() error{
		"merge base":     func() error { _, err := held.MergeBase(t.Context(), "", testOlderMainCommit); return err },
		"migrations":     func() error { _, err := held.StoreMigrations(t.Context(), "", testOlderMainCommit); return err },
		"unruled tables": func() error { _, err := held.UnruledTables(t.Context(), "", "", testOlderMainCommit); return err },
		"bounds": func() error {
			_, err := held.MeaningBounds(t.Context(), "", "", testOlderMainCommit, "", nil)
			return err
		},
	} {
		if err := read(); err == nil || !strings.Contains(err.Error(), "campaign-facts") || !strings.Contains(err.Error(), testOlderMainCommit) {
			t.Errorf("the %s of a server commit of no facts ended with %v, want it to name the commit and campaign-facts", name, err)
		}
	}
	tc.losePod()
	for _, gone := range []string{"repository", "seed.dsn"} {
		if err := os.RemoveAll(filepath.Join(filepath.Dir(tc.state), gone)); err != nil {
			t.Fatal(err)
		}
	}
	program := argAfter(tc.start, "-harness-loadgen")
	was, err := os.ReadFile(program)
	if err == nil {
		err = os.WriteFile(program, []byte("another program\n"), 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := tc.runOn(tc.cluster, tools, tc.resume()...); err == nil || !strings.Contains(err.Error(), "campaign-facts") || !strings.Contains(err.Error(), "program") || len(tc.cluster.creates) != 0 {
		t.Errorf("taken up by another program the campaign ended with %v and made %v, want its facts' program named and no Job", err, tc.cluster.creates)
	}
	if err := os.WriteFile(program, was, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := tc.runOn(tc.cluster, tools, tc.resume()...); err != nil {
		t.Fatalf("taken up on another pod the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	if len(tc.cluster.creates) == 0 {
		t.Error("the campaign that was taken up made no Job")
	}
}

func TestCampaignFactsAreOfTheBaseThatTheServerCommitMerged(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	out := filepath.Join(t.TempDir(), "facts.json")
	args := []string{"-out", out, "-server-commit", testFullServerCommit, "-base-commit", testOlderMainCommit}
	for _, flag := range []string{"-repo", "-rules-seed-dsn-file", "-named-changes", "-harness-loadgen"} {
		args = append(args, flag, argAfter(tc.start, flag))
	}
	if err := campaignFactsCommand(t.Context(), args, tc.tools); err == nil || !strings.Contains(err.Error(), testOlderMainCommit) || !strings.Contains(err.Error(), testBaseCommit) {
		t.Errorf("facts of a base that the server commit did not merge ended with %v, want both commits named", err)
	}
	for _, flag := range []string{"-out", "-server-commit", "-base-commit", "-repo", "-rules-seed-dsn-file", "-named-changes"} {
		if err := campaignFactsCommand(t.Context(), dropFlags(args, flag), tc.tools); err == nil || !strings.Contains(err.Error(), flag+" is required") {
			t.Errorf("campaign-facts without %s ended with %v, want it named as required", flag, err)
		}
	}
	if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused campaign-facts left a file (%v)", err)
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (neighbourTestRepository).
func TestNeighbourSchemaWritesTheSameFileFromFactsAsFromTheRepository(t *testing.T) {
	repo, first, second := neighbourTestRepository(t)
	tc := newTestCampaign(t, nil)
	dir := t.TempDir()
	profile, schemaArgs := filepath.Join(dir, "profile.json"), filepath.Join(dir, "schema-args.json")
	args := []string{"-schema-at", second, "-release", neighbourSchemaBroker + "=" + first, "-accept-short", "public.requests"}
	if err := writeCompactJSON(profile, neighbourTestProfile(func(name string) string { return name })); err != nil {
		t.Fatal(err)
	}
	if err := writeCompactJSON(schemaArgs, args); err != nil {
		t.Fatal(err)
	}
	facts := writeTestFacts(t, tc, "-repo", repo, "-neighbour-profile", profile, "-neighbour-schema-args", schemaArgs)
	read := func(from ...string) []byte {
		t.Helper()
		out := filepath.Join(t.TempDir(), "schema.json.gz")
		if err := runNeighbourSchema(slices.Concat([]string{"-profile", profile, "-out", out}, from, args)); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	if fromFacts, fromRepo := read("-facts", facts), read("-repo", repo); !bytes.Equal(fromFacts, fromRepo) {
		t.Errorf("neighbour-schema wrote %d bytes from the facts and %d others from the repository", len(fromFacts), len(fromRepo))
	}
	err := runNeighbourSchema([]string{"-profile", profile, "-out", filepath.Join(dir, "none.json.gz"), "-facts", facts, "-schema-at", first})
	if err == nil || !strings.Contains(err.Error(), "campaign-facts") || !strings.Contains(err.Error(), first) {
		t.Errorf("neighbour-schema at a commit that the facts hold no migrations of ended with %v, want the commit and campaign-facts named", err)
	}
}
