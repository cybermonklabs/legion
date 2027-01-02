//go:build testhooks

package legion

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestRetainedReadCarriesTheDaemonsTaskLaunchClaimsAndKeepsAnAbsentListUnknown(t *testing.T) {
	t.Parallel()
	named := []TaskLaunchClaim{
		{Task: "tests/check", Attempt: "209db86a-35ed-4f17-a283-25dc38cccd76", Launch: 2, Session: "native-session-2", Claim: "dsp-dsp-dsp-4-tester"},
		{Task: "tests/check", Attempt: "209db86a-35ed-4f17-a283-25dc38cccd76", Launch: 1, Session: "native-session-1", Claim: "dsp-dsp-dsp-4-implementer"},
	}
	for _, test := range []struct {
		name     string
		status   int
		view     bool
		body     string
		waits    int
		claims   []TaskLaunchClaim
		unknown  bool
		refusing bool
	}{
		{name: "named", status: http.StatusOK, view: true, waits: 1, claims: named, body: `{"key":"DSP-4","waits":[{"id":"retained-17","attempt":3}],"taskLaunchClaims":[
			{"task":"tests/check","attempt":"209db86a-35ed-4f17-a283-25dc38cccd76","launch":2,"session":"native-session-2","claim":"dsp-dsp-dsp-4-tester"},
			{"task":"tests/check","attempt":"209db86a-35ed-4f17-a283-25dc38cccd76","launch":1,"session":"native-session-1","claim":"dsp-dsp-dsp-4-implementer"}]}`},
		{name: "empty", status: http.StatusOK, view: true, claims: []TaskLaunchClaim{}, body: `{"key":"DSP-4","taskLaunchClaims":[]}`},
		{name: "older daemon", status: http.StatusOK, view: true, waits: 1, unknown: true, body: `{"key":"DSP-4","waits":[{"id":"retained-17","attempt":3}]}`},
		{name: "null", status: http.StatusOK, view: true, unknown: true, body: `{"key":"DSP-4","taskLaunchClaims":null}`},
		{name: "no record", status: http.StatusNotFound, view: true, unknown: true, body: `{"code":"RECORD_NOT_FOUND"}`},
		{name: "no view", status: http.StatusOK, unknown: true, refusing: true, body: `{"key":"DSP-4","taskLaunchClaims":[]}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/legion/v1/issues/DSP-4/record" || r.URL.Query().Get("view") != "retained-waits" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
				}
				if test.view {
					w.Header().Set("Legion-State-View", "retained-waits")
				}
				w.WriteHeader(test.status)
				fmt.Fprint(w, test.body)
			}))
			defer daemon.Close()
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "DSP"), []byte("example-reader\n"), 0600); err != nil {
				t.Fatal(err)
			}
			reader := StateReaders{TokenDir: dir, URLs: map[string]string{"DSP": daemon.URL}}
			read, err := reader.RetainedWaits(t.Context(), Settings{Project: "DSP", StateURL: daemon.URL}, "DSP-4")
			if test.refusing {
				if !errors.Is(err, ErrUnavailable) || read.TaskLaunchClaims != nil {
					t.Fatalf("an answer without the view read as %+v, %v; want unavailable and no claims", read, err)
				}
				return
			}
			if err != nil || read.Waits == nil || len(read.Waits) != test.waits {
				t.Fatalf("the read gave %+v, %v; want %d retained waits", read, err, test.waits)
			}
			if test.unknown {
				if read.TaskLaunchClaims != nil {
					t.Fatalf("an answer with no taskLaunchClaims gave the claims %+v, want none: unknown is not empty", *read.TaskLaunchClaims)
				}
				return
			}
			if read.TaskLaunchClaims == nil {
				t.Fatalf("the answer's taskLaunchClaims %s read as unknown, want %+v", test.body, test.claims)
			}
			if got := *read.TaskLaunchClaims; got == nil || !slices.Equal(got, test.claims) {
				t.Fatalf("the claims read %+v, want %+v", got, test.claims)
			}
		})
	}
}
