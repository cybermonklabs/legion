package listenerwire_test

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

// decodeListenerFixture reads one complete real listener answer, rejecting fields the wire type
// would otherwise silently ignore.
func decodeListenerFixture[T any](t *testing.T, name string) T {
	t.Helper()
	file, err := os.Open(filepath.Join("..", "internal", "dispatch", "envoy", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := file.Close(); err != nil {
			t.Errorf("close %s: %v", name, err)
		}
	}()
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	var answer T
	if err := decoder.Decode(&answer); err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		t.Fatalf("after the JSON value in %s: got %v, want EOF", name, err)
	}
	return answer
}

// TestTheListenerFixturesDecodeIntoTheWireTypes checks that clients can read the real listener's
// answers and that the fixtures still demonstrate filtering, a timed keep and its refusal.
func TestTheListenerFixturesDecodeIntoTheWireTypes(t *testing.T) {
	t.Parallel()
	const (
		a      = "ses_fixture_a"
		b      = "ses_fixture_b"
		aTopic = "notifications.dispatch.issue.T-1.>"
		bTopic = "notifications.dispatch.issue.*.marker"
	)

	sessions := decodeListenerFixture[[]listenerwire.SessionInfo](t, "sessions-by-ids.json")
	if len(sessions) != 2 || sessions[0].SessionID != a || sessions[1].SessionID != b {
		t.Errorf("sessions by ids = %+v, want only %s and %s", sessions, a, b)
	}

	interests := decodeListenerFixture[[]listenerwire.InterestRow](t, "interests-by-subject.json")
	if len(interests) != 2 || interests[0].SessionID != a || interests[1].SessionID != b ||
		!slices.Equal(interests[0].Topics, []string{aTopic}) || !slices.Equal(interests[1].Topics, []string{bTopic}) {
		t.Errorf("interests by subject = %+v, want only %s with %s and %s with %s", interests, a, aTopic, b, bTopic)
	}

	interest := decodeListenerFixture[listenerwire.InterestRow](t, "interest-of-session-by-subject.json")
	if interest.SessionID != a || !slices.Equal(interest.Topics, []string{aTopic}) {
		t.Errorf("interest by session and subject = %+v, want only %s with %s", interest, a, aTopic)
	}

	kept := decodeListenerFixture[listenerwire.PublishResponse](t, "publish-kept-for.json")
	if !kept.Kept || kept.KeptUntil <= 0 || kept.DedupeKey != "publish.fixture-keep" {
		t.Errorf("kept publish = %+v, want kept with a deadline and dedupe key publish.fixture-keep", kept)
	}

	refusal := decodeListenerFixture[listenerwire.APIError](t, "publish-kept-for-refused.json")
	if refusal.Error == "" || !slices.Contains(refusal.Expected, "keep_for") {
		t.Errorf("refused publish = %+v, want an error expecting keep_for", refusal)
	}
}
