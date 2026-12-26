package envoyload

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestProfileStateSourceCommitsWholeSnapshotsWithTheirEnvelope(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	source, err := newProfileStateSource(ctx, "http://dispatch.example.invalid")
	if err != nil {
		t.Fatal(err)
	}
	read := func() map[string]any {
		t.Helper()
		response, err := http.Get(source.URL() + "/legion/v1/state?view=observed")
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var body map[string]any
		if response.StatusCode != http.StatusOK {
			t.Fatalf("state status = %d", response.StatusCode)
		}
		if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		return body
	}
	initial := read()
	daemon := initial["daemon"].(map[string]any)
	if daemon["stateSeq"] != float64(1) || daemon["project"] != "PROFILE1" {
		t.Fatalf("initial committed daemon = %v", daemon)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	bootstrap, err := source.Commit(1, at)
	if err != nil {
		t.Fatal(err)
	}
	second, err := source.Commit(2, at.Add(time.Microsecond))
	if err != nil {
		t.Fatal(err)
	}
	if err := second.Validate(); err != nil {
		t.Fatalf("state envelope is inadmissible: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(second.Payload), &payload); err != nil {
		t.Fatal(err)
	}
	if err := validateProfileState(payload); err != nil {
		t.Fatal(err)
	}
	if _, exists := payload["more"]; exists {
		t.Fatal("complete state message carries more")
	}
	current := read()
	currentDaemon := current["daemon"].(map[string]any)
	issue := current["issues"].(map[string]any)["PROFILE1-1"].(map[string]any)
	if currentDaemon["stateSeq"] != float64(2) || issue["generation"] != float64(2) ||
		payload["stateId"] != daemon["stateId"] || payload["run"] != daemon["stateRun"] ||
		currentDaemon["stateId"] != daemon["stateId"] || bootstrap.EventID == second.EventID {
		t.Fatalf("snapshot/envelope diverged: initial=%v current=%v payload=%v", initial, current, payload)
	}
	for _, sequence := range []int64{2, 4, 0} {
		if _, err := source.Commit(sequence, at.Add(2*time.Microsecond)); err == nil {
			t.Errorf("out-of-order commit %d succeeded", sequence)
		}
	}
	if after := read()["daemon"].(map[string]any)["stateSeq"]; after != float64(2) {
		t.Fatalf("refused commit changed whole state to %v", after)
	}
}

func TestProfileStateSourceKeepsAnInflightReadOnItsCommittedSnapshot(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	source, err := newProfileStateSource(ctx, "http://dispatch.example.invalid")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := source.Commit(1, at); err != nil {
		t.Fatal(err)
	}
	captured, release := make(chan struct{}), make(chan struct{})
	writer := &profileStateHeldWriter{ResponseRecorder: httptest.NewRecorder(), captured: captured, release: release}
	done := make(chan struct{})
	go func() {
		defer close(done)
		source.ServeHTTP(writer, httptest.NewRequest(http.MethodGet, "/legion/v1/state?view=observed", nil))
	}()
	select {
	case <-captured:
	case <-t.Context().Done():
		t.Fatal("state read did not capture its response")
	}
	if _, err := source.Commit(2, at.Add(time.Microsecond)); err != nil {
		t.Fatal(err)
	}
	close(release)
	<-done
	var body struct {
		Daemon struct {
			Seq int64 `json:"stateSeq"`
		} `json:"daemon"`
		Issues map[string]struct {
			Generation int64 `json:"generation"`
		} `json:"issues"`
	}
	if err := json.Unmarshal(writer.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Daemon.Seq != 1 || body.Issues["PROFILE1-1"].Generation != 1 {
		t.Fatalf("in-flight read mixed committed snapshots: %+v", body)
	}
}

type profileStateHeldWriter struct {
	*httptest.ResponseRecorder
	captured, release chan struct{}
	once              sync.Once
}

func (w *profileStateHeldWriter) Write(body []byte) (int, error) {
	w.once.Do(func() { close(w.captured); <-w.release })
	return w.ResponseRecorder.Write(body)
}

func TestProfileStatePayloadRejectsIncompleteOrForeignChanges(t *testing.T) {
	t.Parallel()
	at := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, change := range []func(map[string]any){
		func(body map[string]any) { body["more"] = false },
		func(body map[string]any) { body["project"] = "PROFILE2" },
		func(body map[string]any) { body["firstSeq"] = float64(1) },
		func(body map[string]any) { body["events"].([]any)[0].(map[string]any)["issue"] = "PROFILE2-1" },
		func(body map[string]any) {
			body["events"].([]any)[0].(map[string]any)["changes"].([]any)[0].(map[string]any)["new"] = float64(3)
		},
	} {
		raw, err := json.Marshal(profileStateBody("state-id", "run-id", 2, at))
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		if err := validateProfileState(body); err != nil {
			t.Fatal(err)
		}
		change(body)
		if err := validateProfileState(body); err == nil {
			t.Fatalf("invalid state payload accepted: %v", body)
		}
	}
}
