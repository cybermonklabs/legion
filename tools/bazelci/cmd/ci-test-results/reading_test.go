package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const trainHead = "0123456789abcdef0123456789abcdef01234567"

func TestScanTrainLinesRefusesEachPlantedKind(t *testing.T) {
	t.Parallel()
	valid := "READY #12 " + trainHead + " 2026-12-08T15:08:03Z\nSTACKED #13 " + trainHead + " 2026-12-08T15:09:00Z\nWITHDRAW #12 2026-12-08T16:00:00Z\n"
	if err := scanTrainLines([]byte(valid)); err != nil {
		t.Fatalf("the allowed forms are refused: %v", err)
	}
	for _, c := range []struct{ line, want string }{
		{"READY #14 " + trainHead + " 2026-12-08T15:10:00Z KEY-7", "an issue key"},
		{"WITHDRAW #14 2026-12-08T15:10:00Z dispatch://", "a Dispatch link"},
		{"STACKED #14 " + trainHead + " 2026-12-08T15:10:00Z reader.example.com", "a hostname"},
		{"READY #14 00000000-0000-4000-8000-000000000000 2026-12-08T15:10:00Z", "a session id"},
		{"READY 14 2026-12-08T15:10:00Z", "is not READY"},
		{"WITHDRAW #14 " + trainHead + " 2026-12-08T15:10:00Z", "is not READY"},
		{"READY #14 " + trainHead + " 2026-12-08 15:10:00", "is not READY"},
	} {
		err := scanTrainLines([]byte(valid + c.line + "\n"))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: %v, want a refusal naming %q", c.line, err, c.want)
		}
	}
	if err := scanTrainLines([]byte(strings.TrimSuffix(valid, "\n"))); err == nil {
		t.Error("a file whose last line has no newline is accepted")
	}
}

func TestReduceTrainCommentsKeepsOnlyTheLineForms(t *testing.T) {
	t.Parallel()
	comments := []map[string]string{
		{"id": "a", "body": "READY #7806 " + trainHead + " KEY-7\n\nThe tests pass.", "created_at": "2026-12-08T15:08:03.473616Z"},
		{"id": "b", "body": "  STACKED 7807 " + trainHead + " on top of #7806", "created_at": "2026-12-08T15:09:00Z"},
		{"id": "c", "body": "WITHDRAWN READY #7806 because KEY-7 changed", "created_at": "2026-12-08T16:00:00Z"},
		{"id": "d", "body": "WITHDRAW 7807 " + trainHead, "created_at": "2026-12-08T16:01:00Z"},
		{"id": "e", "body": "READY #7808 abc123 KEY-7", "created_at": "2026-12-08T16:02:00Z"},
		{"id": "h", "body": "STACKED 7810, the head comes later", "created_at": "2026-12-08T16:02:30Z"},
		{"id": "f", "body": "WITHDRAW the last one", "created_at": "2026-12-08T16:03:00Z"},
		{"id": "i", "body": "READY when CI is green", "created_at": "2026-12-08T16:03:30Z"},
		{"id": "g", "body": "Merged; READY #7809 " + trainHead + " is next.", "created_at": "2026-12-08T16:04:00Z"},
	}
	raw, err := json.Marshal(comments)
	if err != nil {
		t.Fatal(err)
	}
	content, left, err := reduceTrainComments(raw, "KEY-1")
	if err != nil {
		t.Fatal(err)
	}
	want := "READY #7806 " + trainHead + " 2026-12-08T15:08:03Z\nSTACKED #7807 " + trainHead + " 2026-12-08T15:09:00Z\nWITHDRAW #7806 2026-12-08T16:00:00Z\nWITHDRAW #7807 2026-12-08T16:01:00Z\nREADY #7808 2026-12-08T16:02:00Z\nSTACKED #7810 2026-12-08T16:02:30Z\n"
	if string(content) != want {
		t.Errorf("reduced lines:\n%s\nwant:\n%s", content, want)
	}
	wantLeft := []leftOutLine{
		{"dispatch://KEY-1/comment/f", "it names no pull request"},
		{"dispatch://KEY-1/comment/i", "it names no pull request"},
	}
	if !slices.Equal(left, wantLeft) {
		t.Errorf("left out %v, want %v", left, wantLeft)
	}
	cache, err := trainCache(content)
	if err != nil {
		t.Fatal(err)
	}
	var read []struct {
		Body      string `json:"body"`
		CreatedAt string `json:"created_at"`
	}
	if err := json.Unmarshal(cache, &read); err != nil || len(read) != 6 || read[0].Body != "READY #7806 "+trainHead || read[0].CreatedAt != "2026-12-08T15:08:03Z" || read[4].Body != "READY #7808" {
		t.Errorf("the cache version 23 reads is %s (%v)", cache, err)
	}
}

func TestAcmeKeysChangesOnlyTheProjectsStandaloneKeys(t *testing.T) {
	t.Parallel()
	got, back, err := acmeKeys([]byte("KEYA-12 xKEYA-3 KEYA-4x _KEYA-5 LEGION-6 KEYB-7 OTHER-8\n"), []string{"KEYA", "KEYB", "LEGION"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "ACME-12 xKEYA-3 KEYA-4x _ACME-5 LEGION-6 ACME-7 OTHER-8\n"; string(got) != want {
		t.Errorf("transformed %q, want %q", got, want)
	}
	if mapKeysBack(string(got), back) != "KEYA-12 xKEYA-3 KEYA-4x _KEYA-5 LEGION-6 KEYB-7 OTHER-8\n" {
		t.Errorf("mapped back %q", mapKeysBack(string(got), back))
	}
	if _, _, err := acmeKeys([]byte("KEYA-12 KEYB-12"), []string{"KEYA", "KEYB"}); err == nil {
		t.Error("two keys with one number are accepted")
	}
	if _, _, err := acmeKeys([]byte("ACME-1 KEYA-2"), []string{"KEYA"}); err == nil {
		t.Error("a reader that already holds an ACME key is accepted")
	}
	for profile, source := range readingSources {
		if _, err := originalKeys(profile, source, nil); err == nil {
			t.Errorf("%s: the copy is accepted as its own original", profile)
		}
	}
	if path, err := trainCommentsPath(readingSources["ci-reading-v23"]); err != nil || path != "/api/v1/issues/ACME-8297/comments" {
		t.Errorf("version 23's train path is %q (%v)", path, err)
	}
	if _, err := trainCommentsPath(readingSources["ci-reading-v18"]); err == nil {
		t.Error("version 18 names a train issue")
	}
}

func TestSummaryLeakRefusesWhatTheCopyDoesNotSpell(t *testing.T) {
	t.Parallel()
	source := readingSources["ci-reading-v23"]
	for _, c := range []struct{ line, want string }{
		{"lines read from dispatch://ACME-8297's comments", ""},
		{"see https://docs.github.com/ for the budget; ci.yaml and go_legs.py ran", ""},
		{"a title naming KEY-7", "an issue key"},
		{"a runner on reader.internal", "a hostname"},
		{"session 00000000-0000-4000-8000-000000000000", "a session id"},
	} {
		if got := summaryLeak(c.line, source); got != c.want {
			t.Errorf("%q: %q, want %q", c.line, got, c.want)
		}
	}
}

func TestReadingReportChecksEachConcurrentChange(t *testing.T) {
	t.Parallel()
	pin := readingPins["ci-reading-v18"]
	summary := readingSummary{Profile: pin.Profile, Reader: pin, State: "complete", WindowStart: "2026-12-01T00:00:00Z", WindowEnd: "2026-12-08T00:00:00Z",
		Report: []string{"# CI and merge-path reading of cybermonklabs/legion, 2026-12-01T00:00:00Z to 2026-12-08T00:00:00Z"},
		Merges: []windowMerge{{Number: 12, MergedAt: "2026-12-02T00:00:00Z"}}}
	lines, err := readingReport(summary, []byte("#12 KEY-7\n"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(lines, "- #12 dispatch://KEY-7, merged 2026-12-02T00:00:00Z") {
		t.Errorf("report %q names no concurrent change", lines)
	}
	if _, err := readingReport(summary, []byte("#13 KEY-8\n"), nil, nil); err == nil {
		t.Error("a change that did not merge in the window is accepted")
	}
	if _, err := readingReport(summary, []byte("12 KEY-7\n"), nil, nil); err == nil {
		t.Error("a line without #<pull request> <issue key> is accepted")
	}
}

func TestValidateReadingTakesOneMergeRelativeWindow(t *testing.T) {
	t.Parallel()
	manifest := func(profile string, w readingInput) *proofManifest {
		return &proofManifest{Schema: 1, Repository: proofRepository, Profile: profile, Reading: &w,
			Binding: consumerBinding{Consumer: "c", Population: "p"}}
	}
	lines := &boundFile{Path: "train.txt", SHA256: strings.Repeat("a", 64), Bytes: 1}
	for _, c := range []struct {
		name    string
		m       *proofManifest
		refused bool
	}{
		{"end and days", manifest("ci-reading-v18", readingInput{End: "2026-12-04T05:00:00Z", Days: 7}), false},
		{"start and merges", manifest("ci-reading-v18", readingInput{Start: "2026-12-04T05:00:00Z", Merges: 100}), false},
		{"version 23 with train lines", manifest("ci-reading-v23", readingInput{Start: "2026-12-08T15:08:03Z", Merges: 100, TrainLines: lines}), false},
		{"both forms", manifest("ci-reading-v18", readingInput{End: "2026-12-04T05:00:00Z", Days: 7, Merges: 100}), true},
		{"no window", manifest("ci-reading-v18", readingInput{}), true},
		{"a time with fractions", manifest("ci-reading-v18", readingInput{End: "2026-12-04T05:00:00.5Z", Days: 7}), true},
		{"version 18 with train lines", manifest("ci-reading-v18", readingInput{End: "2026-12-04T05:00:00Z", Days: 7, TrainLines: lines}), true},
	} {
		if err := c.m.validate(); (err != nil) != c.refused {
			t.Errorf("%s: %v, refused %v", c.name, err, c.refused)
		}
	}
	m := manifest("ci-reading-v18", readingInput{End: "2026-12-04T05:00:00Z", Days: 7})
	m.Binding.Seeds = []int{1}
	if err := m.validate(); err == nil {
		t.Error("a reading with another binding declaration is accepted")
	}
}

func TestRestoreCacheRefusesAnotherChain(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cache := filepath.Join(dir, "cache")
	if err := os.MkdirAll(filepath.Join(cache, "logs"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"a.json": `{"kept": true}`, "half.json": `{"cut`, "logs/1.log.gz": "not gzip"} {
		if err := os.WriteFile(filepath.Join(cache, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	chain := readingChain{Workflow: "diagnose", Profile: "ci-reading-v23", Copy: readingPins["ci-reading-v23"].SHA256, Arguments: []string{"--start", "2026-12-08T15:08:03Z", "--merges", "100"},
		Links: []readingLink{{Attempt: 1}}}
	archive := filepath.Join(dir, cacheArchive)
	digest, size, err := packCache(cache, archive, chain)
	if err != nil {
		t.Fatal(err)
	}
	link := readingLink{Attempt: 1, CacheSHA256: digest, CacheBytes: size}
	restored := filepath.Join(dir, "restored")
	links, err := restoreCache(archive, link, chain, restored)
	if err != nil || len(links) != 1 || links[0] != link {
		t.Fatalf("restored links %v (%v)", links, err)
	}
	if _, err := os.Stat(filepath.Join(restored, "a.json")); err != nil {
		t.Errorf("the whole file was not kept: %v", err)
	}
	for _, name := range []string{"half.json", "logs/1.log.gz"} {
		if _, err := os.Stat(filepath.Join(restored, name)); err == nil {
			t.Errorf("the half-written %s was kept", name)
		}
	}
	other := func(change func(*readingChain)) readingChain {
		c := chain
		change(&c)
		return c
	}
	for _, c := range []struct {
		name  string
		link  readingLink
		chain readingChain
		want  string
	}{
		{"a wrong digest", readingLink{Attempt: 1, CacheSHA256: strings.Repeat("0", 64), CacheBytes: size}, chain, "not the"},
		{"another window", link, other(func(c *readingChain) { c.Arguments = []string{"--start", "2026-12-05T00:04:25Z", "--merges", "100"} }), "window"},
		{"another copy", link, other(func(c *readingChain) { c.Profile, c.Copy = "ci-reading-v18", readingPins["ci-reading-v18"].SHA256 }), "ci-reading-v23 at"},
		{"another workflow", link, other(func(c *readingChain) { c.Workflow = chainWorkflow("proof") }), "workflow"},
		{"another keeper", readingLink{Attempt: 2, CacheSHA256: digest, CacheBytes: size}, chain, "not kept by"},
	} {
		_, err := restoreCache(archive, c.link, c.chain, filepath.Join(dir, "r-"+strings.ReplaceAll(c.name, " ", "-")))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want a refusal naming %q", c.name, err, c.want)
		}
	}
}
