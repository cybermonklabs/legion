package envoyload

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

const queriesTestCommit = "bbff7b91b0905f120b388960ed3dbe06fca76966"

// queriesTestAbsentQuery stands for the repository path of the query file that answers the absent
// sessions of each minute.
const queriesTestAbsentQuery = "packages/envoy/docs/queries/absent_minutes.sql"

// queriesTestAnswers are one day's answers of the four query files, as `duckdb -jsonlines` prints
// them, and the measurement's day flags: agent, github, other and team, stored 43,200, 86,400,
// 21,600 and 21,600 times, so 0.5, 1, 0.25 and 0.25 a second; recipients.sql with its histogram
// part of session recipients, its recipients part and a left-out consumer; fanout_bytes.sql's bytes
// times session recipients, 250, 30,000, 0 and 500 bytes a second; the absent sessions of each of
// the day's 1,440 minutes, the minute's index modulo 30 but 37 at 10:00, the most; and the day
// before flagged native, the day itself not.
func queriesTestAnswers() map[string]string {
	var absent strings.Builder
	day := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	for i := range 1440 {
		n := i % 30
		if i == 600 {
			n = 37
		}
		fmt.Fprintf(&absent, `{"minute":"%s","absent":%d}`+"\n", day.Add(time.Duration(i)*time.Minute).Format(time.RFC3339), n)
	}
	return map[string]string{
		"stored": `{"family":"agent","messages":43200,"data_bytes":21600000}
{"family":"github","messages":86400,"data_bytes":864000000}
{"family":"other","messages":21600,"data_bytes":2160000}
{"family":"team","messages":21600,"data_bytes":10800000}
`,
		"recipients": `{"part":"histogram","family":"agent","recipient_kind":null,"messages":43200,"recipients":1,"consumer":null,"reason":null}
{"part":"histogram","family":"github","recipient_kind":null,"messages":43200,"recipients":2,"consumer":null,"reason":null}
{"part":"histogram","family":"github","recipient_kind":null,"messages":43200,"recipients":4,"consumer":null,"reason":null}
{"part":"histogram","family":"other","recipient_kind":null,"messages":21600,"recipients":0,"consumer":null,"reason":null}
{"part":"histogram","family":"team","recipient_kind":null,"messages":10800,"recipients":0,"consumer":null,"reason":null}
{"part":"histogram","family":"team","recipient_kind":null,"messages":10800,"recipients":6,"consumer":null,"reason":null}
{"part":"left_out","family":null,"recipient_kind":null,"messages":120,"recipients":null,"consumer":"keep-to-max-age-g3","reason":"retention_durable"}
{"part":"recipients","family":"agent","recipient_kind":"session","messages":43200,"recipients":43200,"consumer":null,"reason":null}
{"part":"recipients","family":"github","recipient_kind":"session","messages":86400,"recipients":259200,"consumer":null,"reason":null}
{"part":"recipients","family":"team","recipient_kind":"durable","messages":21600,"recipients":21600,"consumer":null,"reason":null}
{"part":"recipients","family":"team","recipient_kind":"session","messages":21600,"recipients":64800,"consumer":null,"reason":null}
`,
		"fanout": `{"family":"agent","messages":43200,"data_bytes":21600000,"session_recipients":43200,"bytes_times_recipients":21600000}
{"family":"github","messages":86400,"data_bytes":864000000,"session_recipients":259200,"bytes_times_recipients":2592000000}
{"family":"other","messages":21600,"data_bytes":2160000,"session_recipients":0,"bytes_times_recipients":0}
{"family":"team","messages":21600,"data_bytes":10800000,"session_recipients":64800,"bytes_times_recipients":43200000}
`,
		"absent": absent.String(),
		"flags": `{"day":"2026-12-21","native":true}
{"day":"2026-12-22","native":false}
`,
	}
}

// queriesTestRun writes answers to files of a temporary directory and runs envoy-profiles
// from-queries on them for 2026-12-22, with -absent and -absent-query where answers holds the
// absent sessions, then extra, answering what it printed, the document it wrote, each answer's
// path and its error.
func queriesTestRun(t *testing.T, answers map[string]string, extra ...string) (string, []byte, map[string]string, error) {
	t.Helper()
	dir := t.TempDir()
	paths := map[string]string{}
	for name, content := range answers {
		paths[name] = filepath.Join(dir, name+".jsonl")
		if err := os.WriteFile(paths[name], []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(dir, "axes.yaml")
	args := []string{"from-queries", "-day", "2026-12-22", "-query-commit", queriesTestCommit,
		"-stored", paths["stored"], "-recipients", paths["recipients"], "-fanout-bytes", paths["fanout"], "-day-flags", paths["flags"], "-out", out}
	if path, ok := paths["absent"]; ok {
		args = append(args, "-absent", path, "-absent-query", queriesTestAbsentQuery)
	}
	var output bytes.Buffer
	err := runProfilesCommand(append(args, extra...), &output)
	written, readErr := os.ReadFile(out)
	if readErr != nil && !os.IsNotExist(readErr) {
		t.Fatal(readErr)
	}
	return output.String(), written, paths, err
}

// queriesTestCapture is the capture an answer file's axis names: its path and its SHA-256.
func queriesTestCapture(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return path + " sha256:" + hex.EncodeToString(sum[:])
}

// requireQuerySource holds an axis's source to the query file it names, the branch and commit the
// files were run at, and the measured day.
func requireQuerySource(t *testing.T, axis, source, file string) {
	t.Helper()
	for _, part := range []string{file, "legion/INFRA-8286", queriesTestCommit, "2026-12-22"} {
		if !strings.Contains(source, part) {
			t.Errorf("%s's source %q does not name %s", axis, source, part)
		}
	}
}

// from-queries turns one day's answers into four axes in the profiles file's form: stored messages
// a second by family over the day's 86,400 seconds; each family's histogram of session recipients,
// each bucket's share its messages over the family's; each family's bytes times session recipients
// a second; and the absent sessions, the most of any minute. Each axis names its query file, the
// branch, the commit and the day as its source, and its answer file with that file's SHA-256 as its
// capture, and none is assumed.
func TestFromQueriesBuildsEachAxisWithItsSourceAndCapture(t *testing.T) {
	t.Parallel()
	printed, written, paths, err := queriesTestRun(t, queriesTestAnswers())
	if err != nil {
		t.Fatalf("from-queries: %v\n%s", err, printed)
	}
	var axes ProfileAxes
	if err := yaml.Unmarshal(written, &axes); err != nil {
		t.Fatalf("the document is not in the profiles file's form: %v\n%s", err, written)
	}
	if want := map[string]float64{"agent": 0.5, "github": 1, "other": 0.25, "team": 0.25}; !reflect.DeepEqual(axes.StoredPerSByFamily.Value, want) {
		t.Errorf("stored_per_s_by_family is %v, want %v", axes.StoredPerSByFamily.Value, want)
	}
	requireQuerySource(t, "stored_per_s_by_family", axes.StoredPerSByFamily.Source, "packages/envoy/docs/queries/stored_messages.sql")
	if got, want := axes.StoredPerSByFamily.Capture, queriesTestCapture(t, paths["stored"]); got != want {
		t.Errorf("stored_per_s_by_family's capture is %q, want %q", got, want)
	}
	histograms := axes.RecipientsPerMessageByFamily
	if histograms == nil {
		t.Fatalf("the document holds no recipients_per_message_by_family:\n%s", written)
	}
	wantHistograms := map[string][]RecipientBucket{
		"agent":  {{Recipients: 1, Share: 1}},
		"github": {{Recipients: 2, Share: 0.5}, {Recipients: 4, Share: 0.5}},
		"other":  {{Recipients: 0, Share: 1}},
		"team":   {{Recipients: 0, Share: 0.5}, {Recipients: 6, Share: 0.5}},
	}
	if !reflect.DeepEqual(histograms.Value, wantHistograms) {
		t.Errorf("recipients_per_message_by_family is %v, want %v", histograms.Value, wantHistograms)
	}
	requireQuerySource(t, "recipients_per_message_by_family", histograms.Source, "packages/envoy/docs/queries/recipients.sql")
	if got, want := histograms.Capture, queriesTestCapture(t, paths["recipients"]); got != want {
		t.Errorf("recipients_per_message_by_family's capture is %q, want %q", got, want)
	}
	copied := axes.CopiedBodyBytesPerSByFamily
	if copied == nil {
		t.Fatalf("the document holds no copied_body_bytes_per_s_by_family:\n%s", written)
	}
	if want := map[string]float64{"agent": 250, "github": 30000, "other": 0, "team": 500}; !reflect.DeepEqual(copied.Value, want) {
		t.Errorf("copied_body_bytes_per_s_by_family is %v, want %v", copied.Value, want)
	}
	requireQuerySource(t, "copied_body_bytes_per_s_by_family", copied.Source, "packages/envoy/docs/queries/fanout_bytes.sql")
	if got, want := copied.Capture, queriesTestCapture(t, paths["fanout"]); got != want {
		t.Errorf("copied_body_bytes_per_s_by_family's capture is %q, want %q", got, want)
	}
	absent := axes.AbsentSessions
	if absent == nil {
		t.Fatalf("the document holds no absent_sessions:\n%s", written)
	}
	if absent.Value != 37 {
		t.Errorf("absent_sessions is %v, want the most absent sessions of a minute, 37", absent.Value)
	}
	requireQuerySource(t, "absent_sessions", absent.Source, queriesTestAbsentQuery)
	if got, want := absent.Capture, queriesTestCapture(t, paths["absent"]); got != want {
		t.Errorf("absent_sessions' capture is %q, want %q", got, want)
	}
	for _, word := range []string{"assumed", "loose"} {
		if strings.Contains(string(written), word) {
			t.Errorf("the document writes %q:\n%s", word, written)
		}
	}
	if printed != "" {
		t.Errorf("a run with every answer prints %q, want nothing", printed)
	}
}

// An axis from-queries has no answer for is left out, built from nothing else, and the command
// prints one line naming it missing, and writes the axes it can build: recipients.sql's answer with
// no histogram part leaves out recipients_per_message_by_family, which no mean stands in for, and a
// run with no -absent leaves out absent_sessions.
func TestFromQueriesLeavesOutEachAxisItHasNoAnswerFor(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, axis string
		change     func(answers map[string]string)
		// from names the answer the printed line names, "" for none.
		from string
	}{
		{"no histogram part", axisRecipientsByFamily, func(answers map[string]string) {
			var kept []string
			for line := range strings.Lines(answers["recipients"]) {
				if !strings.Contains(line, `"part":"histogram"`) {
					kept = append(kept, line)
				}
			}
			answers["recipients"] = strings.Join(kept, "")
		}, "recipients"},
		{"no absent answer", axisAbsentSessions, func(answers map[string]string) { delete(answers, "absent") }, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			answers := queriesTestAnswers()
			c.change(answers)
			printed, written, paths, err := queriesTestRun(t, answers)
			if err != nil {
				t.Fatalf("from-queries: %v", err)
			}
			var axes ProfileAxes
			if err := yaml.Unmarshal(written, &axes); err != nil {
				t.Fatalf("the document is not in the profiles file's form: %v\n%s", err, written)
			}
			if strings.Contains(string(written), c.axis) {
				t.Errorf("the document holds %s:\n%s", c.axis, written)
			}
			held := map[string]bool{
				axisRecipientsByFamily:   axes.RecipientsPerMessageByFamily != nil,
				axisAbsentSessions:       axes.AbsentSessions != nil,
				axisCopiedBodyBytes:      axes.CopiedBodyBytesPerSByFamily != nil,
				"stored_per_s_by_family": len(axes.StoredPerSByFamily.Value) == 4,
			}
			for axis, ok := range held {
				if ok == (axis == c.axis) {
					t.Errorf("the document holds %s: %t, want %t:\n%s", axis, ok, axis != c.axis, written)
				}
			}
			lines := strings.Split(strings.TrimSpace(printed), "\n")
			if len(lines) != 1 || !strings.Contains(lines[0], c.axis) || !strings.Contains(lines[0], "missing") || (c.from != "" && !strings.Contains(lines[0], paths[c.from])) {
				t.Errorf("the command printed %q, want one line naming %s missing", printed, c.axis)
			}
		})
	}
}

// The histogram counts no dead letter, so it may count fewer of a family's messages than
// stored_messages.sql and fanout_bytes.sql, which count every stored message, and may name no row
// of a family whose every message is one: each bucket's share is its messages over the messages
// the histogram counts of the family, and a family it holds no row of is left out of the axis. Here
// team's histogram counts 20,000 of its 21,600 stored messages, half with no recipient and half
// with 6, and holds no row of other.
func TestFromQueriesTakesAHistogramThatCountsNoDeadLetter(t *testing.T) {
	t.Parallel()
	answers := queriesTestAnswers()
	for _, e := range []struct{ old, replacement string }{
		{`"family":"team","recipient_kind":null,"messages":10800,"recipients":0`, `"family":"team","recipient_kind":null,"messages":10000,"recipients":0`},
		{`"family":"team","recipient_kind":null,"messages":10800,"recipients":6`, `"family":"team","recipient_kind":null,"messages":10000,"recipients":6`},
		{`{"part":"histogram","family":"other","recipient_kind":null,"messages":21600,"recipients":0,"consumer":null,"reason":null}` + "\n", ""},
	} {
		next := strings.Replace(answers["recipients"], e.old, e.replacement, 1)
		if next == answers["recipients"] {
			t.Fatalf("the recipients answer holds no %q", e.old)
		}
		answers["recipients"] = next
	}
	printed, written, _, err := queriesTestRun(t, answers)
	if err != nil {
		t.Fatalf("from-queries: %v\n%s", err, printed)
	}
	var axes ProfileAxes
	if err := yaml.Unmarshal(written, &axes); err != nil {
		t.Fatalf("the document is not in the profiles file's form: %v\n%s", err, written)
	}
	want := map[string][]RecipientBucket{
		"agent":  {{Recipients: 1, Share: 1}},
		"github": {{Recipients: 2, Share: 0.5}, {Recipients: 4, Share: 0.5}},
		"team":   {{Recipients: 0, Share: 0.5}, {Recipients: 6, Share: 0.5}},
	}
	if axes.RecipientsPerMessageByFamily == nil || !reflect.DeepEqual(axes.RecipientsPerMessageByFamily.Value, want) {
		t.Errorf("recipients_per_message_by_family is %+v, want %v", axes.RecipientsPerMessageByFamily, want)
	}
	if got := axes.StoredPerSByFamily.Value["team"]; got != 0.25 {
		t.Errorf("team's stored rate is %v, want every stored message's, 0.25 a second", got)
	}
}

// from-queries refuses, writing nothing, each answer it cannot read as one day's: a family
// bus.SubjectFamily does not name; a family one answer holds and another lacks; a family whose
// stored messages differ between stored_messages.sql and fanout_bytes.sql, or that the histogram
// counts more of than they store; a count below 0 or not a whole number; a histogram bucket
// repeated; a line that is no JSON object; an absent answer with a minute outside the day, a
// minute repeated or a day it does not hold every minute of; and a day the day flags name no row
// of or flag native. Each refusal names the file, the family, minute or day and the value. It
// refuses a flag it cannot read, naming it.
func TestFromQueriesRefusesEachAnswerItCannotRead(t *testing.T) {
	t.Parallel()
	type edit struct{ answer, old, replacement string }
	for _, c := range []struct {
		name  string
		edits []edit
		// want names the answer whose path the refusal names, beside the words it names.
		file string
		want []string
	}{
		{"a family bus.SubjectFamily does not name", []edit{{"stored", `{"family":"other",`, `{"family":"nosuch","messages":5,"data_bytes":5}` + "\n" + `{"family":"other",`}},
			"stored", []string{`"nosuch"`, "bus.SubjectFamily"}},
		{"a family fanout_bytes.sql lacks", []edit{{"fanout", `{"family":"github","messages":86400,"data_bytes":864000000,"session_recipients":259200,"bytes_times_recipients":2592000000}` + "\n", ""}},
			"fanout", []string{`"github"`, "86400", "holds no row"}},
		{"a family the histogram alone holds", []edit{{"recipients", `{"part":"histogram","family":"other",`, `{"part":"histogram","family":"slack","recipient_kind":null,"messages":3,"recipients":1,"consumer":null,"reason":null}` + "\n" + `{"part":"histogram","family":"other",`}},
			"recipients", []string{`"slack"`, "3", "holds no row"}},
		{"a family fanout_bytes.sql alone holds", []edit{{"fanout", `{"family":"team",`, `{"family":"slack","messages":7,"data_bytes":7,"session_recipients":0,"bytes_times_recipients":0}` + "\n" + `{"family":"team",`}},
			"fanout", []string{`"slack"`, "7", "holds no row"}},
		{"stored messages that differ in fanout_bytes.sql", []edit{{"fanout", `{"family":"team","messages":21600,`, `{"family":"team","messages":21601,`}},
			"fanout", []string{`"team"`, "21601", "21600"}},
		{"a histogram that counts more messages than are stored", []edit{{"recipients", `"family":"team","recipient_kind":null,"messages":10800,"recipients":6`, `"family":"team","recipient_kind":null,"messages":10801,"recipients":6`}},
			"recipients", []string{`"team"`, "21601", "21600"}},
		{"a count below 0", []edit{{"stored", `{"family":"agent","messages":43200,`, `{"family":"agent","messages":-1,`}},
			"stored", []string{`"agent"`, "-1", "whole number"}},
		{"a count that is no whole number", []edit{{"fanout", `"bytes_times_recipients":2592000000}`, `"bytes_times_recipients":2592000000.5}`}},
			"fanout", []string{`"github"`, "2592000000.5", "whole number"}},
		{"a count written as a string", []edit{{"recipients", `"family":"agent","recipient_kind":null,"messages":43200,"recipients":1`, `"family":"agent","recipient_kind":null,"messages":43200,"recipients":"1"`}},
			"recipients", []string{`"agent"`, `"1"`, "whole number"}},
		{"a histogram bucket repeated", []edit{{"recipients", `"family":"github","recipient_kind":null,"messages":43200,"recipients":2,"consumer":null,"reason":null}`,
			`"family":"github","recipient_kind":null,"messages":21600,"recipients":2,"consumer":null,"reason":null}` + "\n" +
				`{"part":"histogram","family":"github","recipient_kind":null,"messages":21600,"recipients":2,"consumer":null,"reason":null}`}},
			"recipients", []string{`"github"`, "2 recipients", "repeated"}},
		{"a line that is a JSON array", []edit{{"fanout", `{"family":"other",`, `[1,2]` + "\n" + `{"family":"other",`}},
			"fanout", []string{"line 3", "[1,2]", "JSON object"}},
		{"a line that is no JSON", []edit{{"stored", `{"family":"team",`, `family team` + "\n" + `{"family":"team",`}},
			"stored", []string{"line 4", "family team", "JSON object"}},
		{"a minute outside the day", []edit{{"absent", `{"minute":"2026-12-22T23:59:00Z",`, `{"minute":"2026-12-23T00:00:00Z",`}},
			"absent", []string{"2026-12-23T00:00:00Z", "outside", "2026-12-22"}},
		{"a minute repeated", []edit{{"absent", `{"minute":"2026-12-22T00:01:00Z",`, `{"minute":"2026-12-22T00:00:00Z",`}},
			"absent", []string{"2026-12-22T00:00:00Z", "repeated"}},
		{"absent sessions below 0", []edit{{"absent", `{"minute":"2026-12-22T10:01:00Z","absent":1}`, `{"minute":"2026-12-22T10:01:00Z","absent":-1}`}},
			"absent", []string{"2026-12-22T10:01:00Z", "-1", "whole number"}},
		{"absent sessions that are no whole number", []edit{{"absent", `{"minute":"2026-12-22T10:02:00Z","absent":2}`, `{"minute":"2026-12-22T10:02:00Z","absent":2.5}`}},
			"absent", []string{"2026-12-22T10:02:00Z", "2.5", "whole number"}},
		{"a day the absent answer lacks a minute of", []edit{{"absent", `{"minute":"2026-12-22T15:00:00Z","absent":0}` + "\n", ""}},
			"absent", []string{"1439", "1440", "2026-12-22T15:00:00Z"}},
		{"a day flagged native", []edit{{"flags", `{"day":"2026-12-22","native":false}`, `{"day":"2026-12-22","native":true}`}},
			"flags", []string{"2026-12-22", "native"}},
		{"a day the day flags name no row of", []edit{{"flags", `{"day":"2026-12-22","native":false}` + "\n", ""}},
			"flags", []string{"2026-12-22", "names no row"}},
		{"a direct family's histogram bucket above one session", []edit{{"recipients", `"family":"agent","recipient_kind":null,"messages":43200,"recipients":1,`, `"family":"agent","recipient_kind":null,"messages":43200,"recipients":2,`}},
			"recipients", []string{`"agent"`, "2 recipient sessions"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			answers := queriesTestAnswers()
			for _, e := range c.edits {
				next := strings.Replace(answers[e.answer], e.old, e.replacement, 1)
				if next == answers[e.answer] {
					t.Fatalf("the %s answer holds no %q", e.answer, e.old)
				}
				answers[e.answer] = next
			}
			_, written, paths, err := queriesTestRun(t, answers)
			if err == nil {
				t.Fatalf("from-queries took the answers and wrote:\n%s", written)
			}
			for _, part := range append([]string{paths[c.file]}, c.want...) {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("the refusal %q does not name %s", err, part)
				}
			}
			if written != nil {
				t.Errorf("a refused run wrote:\n%s", written)
			}
		})
	}
	for _, c := range []struct {
		name string
		args []string
		want string
	}{
		{"a day that is no date", []string{"-day", "2026-13-01"}, "-day"},
		{"a commit that is no full hex id", []string{"-query-commit", "bbff7b91"}, "-query-commit"},
		{"no output file", []string{"-out", ""}, "-out"},
		{"no stored answer", []string{"-stored", ""}, "-stored"},
		{"an absent answer with no query path", []string{"-absent-query", ""}, "-absent-query"},
		{"no day flags", []string{"-day-flags", ""}, "-day-flags"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, _, _, err := queriesTestRun(t, queriesTestAnswers(), c.args...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("from-queries with %v answers %v, want a refusal naming %s", c.args, err, c.want)
			}
		})
	}
}
