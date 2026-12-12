package main

import (
	"encoding/json"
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
		{"READY #14 2026-12-08T15:10:00Z", "is not READY"},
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
		{"id": "f", "body": "WITHDRAW the last one", "created_at": "2026-12-08T16:03:00Z"},
		{"id": "g", "body": "Merged; READY #7809 " + trainHead + " is next.", "created_at": "2026-12-08T16:04:00Z"},
	}
	raw, err := json.Marshal(comments)
	if err != nil {
		t.Fatal(err)
	}
	content, left, err := reduceTrainComments(raw)
	if err != nil {
		t.Fatal(err)
	}
	want := "READY #7806 " + trainHead + " 2026-12-08T15:08:03Z\nSTACKED #7807 " + trainHead + " 2026-12-08T15:09:00Z\nWITHDRAW #7806 2026-12-08T16:00:00Z\nWITHDRAW #7807 2026-12-08T16:01:00Z\n"
	if string(content) != want {
		t.Errorf("reduced lines:\n%s\nwant:\n%s", content, want)
	}
	wantLeft := []leftOutLine{
		{"dispatch://INFRA-8297/comment/e", "it names a pull request but no full head SHA"},
		{"dispatch://INFRA-8297/comment/f", "it names no pull request"},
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
	if err := json.Unmarshal(cache, &read); err != nil || len(read) != 4 || read[0].Body != "READY #7806 "+trainHead || read[0].CreatedAt != "2026-12-08T15:08:03Z" {
		t.Errorf("the cache version 23 reads is %s (%v)", cache, err)
	}
}

func TestMaskOutputRestoresOnlyTheReadersOwnCitations(t *testing.T) {
	t.Parallel()
	for profile, source := range readingSources {
		masks := readingMasks(source)
		if len(masks) == 0 {
			t.Fatalf("%s: the reader's source holds no citation", profile)
		}
		line := "a row citing " + masks[0] + " and " + masks[len(masks)-1]
		got, err := maskOutput("report", line+"\n", masks)
		if err != nil {
			t.Fatalf("%s: %v", profile, err)
		}
		if strings.Contains(got[0], masks[0]) || unmaskLine(got[0], masks) != line {
			t.Errorf("%s: masked %q, restored %q", profile, got[0], unmaskLine(got[0], masks))
		}
		if _, err := maskOutput("report", "a title naming KEY-7\n", masks); err == nil {
			t.Errorf("%s: an issue key the reader does not cite is published", profile)
		}
	}
}

func TestReadingReportChecksEachConcurrentChange(t *testing.T) {
	t.Parallel()
	pin := readingPins["ci-reading-v18"]
	summary := readingSummary{Profile: pin.Profile, Reader: pin, State: "complete", WindowStart: "2026-12-01T00:00:00Z", WindowEnd: "2026-12-08T00:00:00Z",
		Report: []string{"# CI and merge-path reading of cybermonklabs/legion, 2026-12-01T00:00:00Z to 2026-12-08T00:00:00Z"},
		Merges: []windowMerge{{Number: 12, MergedAt: "2026-12-02T00:00:00Z"}}}
	lines, err := readingReport(summary, []byte("#12 KEY-7\n"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(lines, "- #12 dispatch://KEY-7, merged 2026-12-02T00:00:00Z") {
		t.Errorf("report %q names no concurrent change", lines)
	}
	if _, err := readingReport(summary, []byte("#13 KEY-8\n"), nil); err == nil {
		t.Error("a change that did not merge in the window is accepted")
	}
	if _, err := readingReport(summary, []byte("12 KEY-7\n"), nil); err == nil {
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
