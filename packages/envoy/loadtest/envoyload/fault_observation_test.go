package envoyload

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
)

// TestTheCountAtSendFaultHasIndependentEvidence reads the evaluator's captures
// (testdata/captured/evaluator-capture-manifest.json): the raw /metrics answers of a listener
// built at the head with tags [envoyharnessfault] and of one built without, each taken before and
// after one delivery of 30 messages to 10 sessions with a tenth of them absent, and the sessions'
// transcripts of it. The tagged build counts 57 delivered against 27 distinct receipts; the normal
// build counts the 27 receipts. Missing evidence, and the 9c715778 build's answer with no
// delivered series, is refused rather than read as no excess.
func TestTheCountAtSendFaultHasIndependentEvidence(t *testing.T) {
	t.Parallel()
	// The files of each capture, which the last subtest checks the manifest names.
	type captureFiles struct{ before, after, transcript string }
	normal := captureFiles{"evaluator-head-normal-before.metrics", "evaluator-head.metrics", "evaluator-head-normal-transcript.json"}
	countAtSend := captureFiles{"evaluator-head-count-at-send-before.metrics", "evaluator-head-count-at-send.metrics", "evaluator-head-count-at-send-transcript.json"}
	const baseline = "evaluator-baseline-9c715778.metrics"

	t.Run("tagged count-at-send build has positive excess", func(t *testing.T) {
		t.Parallel()
		before, after := capturedBytes(t, countAtSend.before), capturedBytes(t, countAtSend.after)
		transcripts, recorded := capturedFrameTranscripts(t, countAtSend.transcript)
		o, err := ObserveCountAtSend(before, after, transcripts)
		if err != nil {
			t.Fatal(err)
		}
		if o.BeforeDelivered != 0 || o.AfterDelivered != 57 || o.DeliveredDelta != 57 || o.DistinctReceipts != 27 || o.Excess != 30 || !o.PositiveExcess {
			t.Fatalf("the tagged build reads %s; want delivered 0 then 57, a delta of 57, 27 distinct receipts and a positive excess of 30", countAtSendJSON(t, o))
		}
		if o.DistinctReceipts != recorded {
			t.Errorf("%d distinct receipts in the transcripts; the capture recorded %d", o.DistinctReceipts, recorded)
		}
		requireRawMetricsKept(t, o, before, after)

		// The record's JSON holds the numbers and the digests, never the raw bodies.
		var decoded map[string]any
		if err := json.Unmarshal([]byte(countAtSendJSON(t, o)), &decoded); err != nil {
			t.Fatal(err)
		}
		wantKeys := []string{"after_delivered", "after_metrics_sha256", "before_delivered", "before_metrics_sha256", "delivered_delta", "distinct_receipts", "excess", "positive_excess"}
		if keys := slices.Sorted(maps.Keys(decoded)); !slices.Equal(keys, wantKeys) {
			t.Errorf("the observation's JSON has keys %v; want %v", keys, wantKeys)
		}
		if decoded["excess"] != 30.0 || decoded["positive_excess"] != true || decoded["after_metrics_sha256"] != o.AfterMetricsSHA256 {
			t.Errorf("the observation's JSON reads %v", decoded)
		}
	})

	t.Run("normal build has zero excess", func(t *testing.T) {
		t.Parallel()
		before, after := capturedBytes(t, normal.before), capturedBytes(t, normal.after)
		transcripts, recorded := capturedFrameTranscripts(t, normal.transcript)
		o, err := ObserveCountAtSend(before, after, transcripts)
		if err != nil {
			t.Fatal(err)
		}
		if o.BeforeDelivered != 0 || o.AfterDelivered != 27 || o.DeliveredDelta != 27 || o.DistinctReceipts != 27 || o.Excess != 0 || o.PositiveExcess {
			t.Fatalf("the normal build reads %s; want delivered 0 then 27, a delta of 27, 27 distinct receipts and no excess", countAtSendJSON(t, o))
		}
		if o.DistinctReceipts != recorded {
			t.Errorf("%d distinct receipts in the transcripts; the capture recorded %d", o.DistinctReceipts, recorded)
		}
		requireRawMetricsKept(t, o, before, after)
	})

	// The listener counts a message's receipt at its first received or done that went out
	// (cmd/listener/delivery_identity.go, replyCountedLocked), so the normal build's 27 receipts
	// read as no excess whether its sessions answered received or done, and however many answers
	// each message got. A progress, a nak, a silent frame and an answer that did not go out are no
	// receipt, so messages answered only so add none.
	t.Run("normal build has zero excess whichever receipt its sessions answer", func(t *testing.T) {
		t.Parallel()
		before, after := capturedBytes(t, normal.before), capturedBytes(t, normal.after)
		captured, _ := capturedFrameTranscripts(t, normal.transcript)
		// answered is the captured frames, each answered word with answerErr, their stream
		// sequences moved up by shift.
		answered := func(word, answerErr string, shift uint64) []FrameTranscript {
			frames := slices.Clone(captured)
			for i := range frames {
				frames[i].AnswerWord, frames[i].AnswerErr = word, answerErr
				frames[i].StreamSeq += shift
			}
			return frames
		}
		for _, c := range []struct {
			name        string
			transcripts []FrameTranscript
		}{
			{"each message answered done alone", answered(bus.RelayReplyDone, "", 0)},
			{"each message answered received, then done", slices.Concat(captured, answered(bus.RelayReplyDone, "", 0))},
			{"other messages answered progress, nak, nothing or with an answer that did not go out", slices.Concat(captured,
				answered(bus.RelayReplyProgress, "", 1000), answered(bus.RelayReplyNak, "", 2000), answered("", "", 3000),
				answered(bus.RelayReplyReceived, "nats: connection closed", 4000))},
		} {
			o, err := ObserveCountAtSend(before, after, c.transcripts)
			if err != nil || o.DeliveredDelta != 27 || o.DistinctReceipts != 27 || o.Excess != 0 || o.PositiveExcess {
				t.Errorf("%s: the normal build reads %s, err %v; want a delta of 27, 27 distinct receipts and no excess", c.name, countAtSendJSON(t, o), err)
			}
		}
	})

	t.Run("missing raw evidence fails", func(t *testing.T) {
		t.Parallel()
		before, after := capturedBytes(t, countAtSend.before), capturedBytes(t, countAtSend.after)
		transcripts, _ := capturedFrameTranscripts(t, countAtSend.transcript)
		base := capturedBytes(t, baseline)
		// The 9c715778 answer is a readable exposition without the series, not a malformed one.
		if n, found, err := ParseDeliveredCounter(base); err != nil || found {
			t.Fatalf("the 9c715778 answer reads %d, found=%t, err=%v; want no delivered series and no error", n, found, err)
		}
		for _, c := range []struct {
			name, want    string
			before, after []byte
			transcripts   []FrameTranscript
		}{
			{"an empty answer before", "before the deliveries is empty", nil, after, transcripts},
			{"an empty answer after", "after the deliveries is empty", before, []byte{}, transcripts},
			{"no transcripts", "no session transcripts", before, after, nil},
			{"an empty list of transcripts", "no session transcripts", before, after, []FrameTranscript{}},
			{"the 9c715778 answer before", "before the deliveries has no " + deliveredSeries, base, after, transcripts},
			{"the 9c715778 answer after", "after the deliveries has no " + deliveredSeries, before, base, transcripts},
			{"a count that went back", "went back from 57 to 0", after, before, transcripts},
		} {
			o, err := ObserveCountAtSend(c.before, c.after, c.transcripts)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s: got %s, err %v; want an error naming %q", c.name, countAtSendJSON(t, o), err, c.want)
			}
		}
	})

	t.Run("capture manifest records exact port, command, build identity and durable object", func(t *testing.T) {
		t.Parallel()
		var manifest struct {
			Captures map[string]struct {
				File           string `json:"file"`
				BeforeFile     string `json:"before_file"`
				TranscriptFile string `json:"transcript_file"`
				Port           int    `json:"port"`
				Command        string `json:"command"`
				Build          struct {
					Program      string   `json:"program"`
					Tags         []string `json:"tags"`
					BinarySHA256 string   `json:"binary_sha256"`
				} `json:"build"`
				DurableObject string `json:"durable_object"`
			} `json:"captures"`
		}
		if err := json.Unmarshal(capturedBytes(t, "evaluator-capture-manifest.json"), &manifest); err != nil {
			t.Fatal(err)
		}
		binaries := map[string]string{}
		for name, files := range map[string]captureFiles{"baseline": {after: baseline}, "head_normal": normal, "head_count_at_send": countAtSend} {
			c, ok := manifest.Captures[name]
			if !ok {
				t.Errorf("the manifest records no %s capture", name)
				continue
			}
			if c.File != files.after || c.BeforeFile != files.before || c.TranscriptFile != files.transcript {
				t.Errorf("%s names the files %q, %q and %q; want %q, %q and %q", name, c.File, c.BeforeFile, c.TranscriptFile, files.after, files.before, files.transcript)
			}
			if c.Port <= 0 || c.Port > 65535 {
				t.Errorf("%s records the port %d", name, c.Port)
			}
			if !strings.Contains(c.Command, fmt.Sprintf(":%d/metrics", c.Port)) {
				t.Errorf("%s records the command %q, which reads no /metrics on its port %d", name, c.Command, c.Port)
			}
			if c.Build.Program != programListener {
				t.Errorf("%s records the program %q; want %q", name, c.Build.Program, programListener)
			}
			if sum, err := hex.DecodeString(c.Build.BinarySHA256); err != nil || len(sum) != sha256.Size {
				t.Errorf("%s records the binary SHA-256 %q", name, c.Build.BinarySHA256)
			}
			if other, seen := binaries[c.Build.BinarySHA256]; seen {
				t.Errorf("%s and %s record the same binary %s", name, other, c.Build.BinarySHA256)
			}
			binaries[c.Build.BinarySHA256] = name
			if c.DurableObject == "" || !strings.HasSuffix(c.DurableObject, "/"+c.File) {
				t.Errorf("%s records the durable object %q, not one of its file %q", name, c.DurableObject, c.File)
			}
			for _, f := range []string{c.File, c.BeforeFile, c.TranscriptFile} {
				if f == "" {
					continue
				}
				if _, err := os.Stat(filepath.Join("testdata", "captured", f)); err != nil {
					t.Errorf("%s names %s: %v", name, f, err)
				}
			}
		}
		if tags := manifest.Captures["head_count_at_send"].Build.Tags; !slices.Contains(tags, faultBuildTag) {
			t.Errorf("the count-at-send build records the tags %v; want %s among them", tags, faultBuildTag)
		}
		if tags := manifest.Captures["head_normal"].Build.Tags; slices.Contains(tags, faultBuildTag) {
			t.Errorf("the normal build records the tags %v, with %s", tags, faultBuildTag)
		}
	})
}

// TestTheDeliveredCounterReadsAWholeCountFromARawExposition reads the delivered series among
// comments, blank lines and other series, with its labels in any order; reads found=false where
// the series is absent; and refuses a body it cannot read, or a count that is not a whole number
// at or above 0.
func TestTheDeliveredCounterReadsAWholeCountFromARawExposition(t *testing.T) {
	t.Parallel()
	const typeLine = "# TYPE " + deliveredMetric + " counter\n"
	sample := func(labels, value string) string { return deliveredMetric + "{" + labels + "} " + value + "\n" }
	for _, c := range []struct {
		name, body string
		want       int64
		found      bool
		err        string
	}{
		{"among comments, blank lines and other series", "# HELP " + deliveredMetric + " Outcomes.\n" + typeLine + "\n \t\n# a comment\n" +
			sample(`outcome="sent"`, "9") + sample(`outcome="received",relay="a"`, "5") + sample(`outcome="received",`, "7 1796893861000") +
			"other_total 3\n", 7, true, ""},
		{"a whole count written with an exponent", typeLine + sample(`outcome="received"`, "1.234567e+06"), 1234567, true, ""},
		{"no delivered series", typeLine + sample(`outcome="sent"`, "9"), 0, false, ""},
		{"a fraction", typeLine + sample(`outcome="received"`, "2.5"), 0, false, "not a whole count"},
		{"a negative count", typeLine + sample(`outcome="received"`, "-1"), 0, false, "not a whole count"},
		{"NaN", typeLine + sample(`outcome="received"`, "NaN"), 0, false, "not a whole count"},
		{"the series twice", typeLine + sample(`outcome="received"`, "1") + sample(`outcome="received"`, "2"), 0, false, "twice"},
		{"a gauge", "# TYPE " + deliveredMetric + " gauge\n" + sample(`outcome="received"`, "1"), 0, false, "not a counter"},
		{"no # TYPE line", sample(`outcome="received"`, "1"), 0, false, "no # TYPE line"},
		{"a label value not closed", typeLine + sample(`outcome="received`, "1"), 0, false, "not closed"},
		{"no value", typeLine + deliveredMetric + `{outcome="received"}` + "\n", 0, false, "want a value"},
		{"an unquoted label value on another line", typeLine + sample(`outcome="received"`, "1") + "other_total{a=b} 1\n", 0, false, "line 3: other_total: the label a: the value is not quoted"},
	} {
		got, found, err := ParseDeliveredCounter([]byte(c.body))
		switch {
		case c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)):
			t.Errorf("%s: got %d, found=%t, err %v; want an error naming %q", c.name, got, found, err, c.err)
		case c.err == "" && (err != nil || got != c.want || found != c.found):
			t.Errorf("%s: got %d, found=%t, err %v; want %d, found=%t", c.name, got, found, err, c.want, c.found)
		}
	}

	// The labels match as a set, in any order, and only when they are exactly the labels asked.
	body := []byte("# TYPE m counter\n" + `m{b="2",a="1"} 3` + "\n" + `m{a="1"} 4` + "\n")
	if got, found, err := expositionCounter(body, "m", map[string]string{"a": "1", "b": "2"}); err != nil || !found || got != 3 {
		t.Errorf(`m{a="1",b="2"} reads %d, found=%t, err %v; want 3`, got, found, err)
	}
	if got, found, err := expositionCounter(body, "m", map[string]string{"a": "1", "b": "2", "c": "3"}); err != nil || found {
		t.Errorf(`m{a="1",b="2",c="3"} reads %d, found=%t, err %v; want no such series`, got, found, err)
	}
}

// capturedFrameTranscripts reads the sessions' frame transcripts of one evaluator capture, and the
// distinct receipts the capture recorded of them.
func capturedFrameTranscripts(t *testing.T, name string) ([]FrameTranscript, int64) {
	t.Helper()
	var capture struct {
		DistinctReceipts int64             `json:"distinct_receipts"`
		Transcripts      []FrameTranscript `json:"transcripts"`
	}
	if err := json.Unmarshal(capturedBytes(t, name), &capture); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if len(capture.Transcripts) == 0 {
		t.Fatalf("%s holds no transcripts", name)
	}
	return capture.Transcripts, capture.DistinctReceipts
}

// countAtSendJSON is o as a run's record holds it, without the raw bodies.
func countAtSendJSON(t *testing.T, o CountAtSendObservation) string {
	t.Helper()
	raw, err := json.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// requireRawMetricsKept checks o keeps both raw /metrics bodies and holds the SHA-256 of each.
func requireRawMetricsKept(t *testing.T, o CountAtSendObservation, before, after []byte) {
	t.Helper()
	for _, d := range []struct {
		when, digest string
		kept, body   []byte
	}{{"before", o.BeforeMetricsSHA256, o.BeforeMetrics, before}, {"after", o.AfterMetricsSHA256, o.AfterMetrics, after}} {
		sum := sha256.Sum256(d.body)
		if want := hex.EncodeToString(sum[:]); d.digest != want {
			t.Errorf("the /metrics answer %s has the digest %q; want %q", d.when, d.digest, want)
		}
		if !bytes.Equal(d.kept, d.body) {
			t.Errorf("the observation does not keep the raw /metrics answer %s", d.when)
		}
	}
	if o.BeforeMetricsSHA256 == o.AfterMetricsSHA256 {
		t.Errorf("both /metrics answers have the digest %s", o.BeforeMetricsSHA256)
	}
}
