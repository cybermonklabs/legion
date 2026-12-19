package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

type claimRouteTransport func(*http.Request) (*http.Response, error)

func (f claimRouteTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

type releaseMarkerResponse struct {
	nats.JetStreamContext
	missing bool
	reads   atomic.Int64
}

func (r *releaseMarkerResponse) GetLastMsg(stream, subject string, _ ...nats.JSOpt) (*nats.RawStreamMsg, error) {
	r.reads.Add(1)
	if stream != "KV_"+bus.RoleClaimBucket || !strings.HasPrefix(subject, "$KV."+bus.RoleClaimBucket+".refill-early-") {
		return nil, fmt.Errorf("unexpected direct get: %s %s", stream, subject)
	}
	message := &nats.RawStreamMsg{Subject: subject, Sequence: 2, Time: time.Now(), Header: nats.Header{"KV-Operation": []string{"DEL"}}}
	if r.missing {
		message.Sequence = 1
		message.Header = nil
		message.Data = []byte(`{"holder_session_id":"still-held"}`)
	}
	return message, nil
}

func TestMissingReleaseMarkersStopTheBatchAndReachTheJudge(t *testing.T) {
	// Not parallel: runJudge prints to the process's os.Stdout.
	for _, count := range []int{32, 5000} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			var proofs []claimEvidence
			synctest.Test(t, func(t *testing.T) {
				started := time.Now()
				proofs = make([]claimEvidence, count)
				for i := range proofs {
					session, instance := sessionID("early", i), "refill-early"
					proofs[i] = claimEvidence{
						Session: session, Instance: instance, Claimed: started.UnixNano(),
						Claim: roleMessage{Key: fmt.Sprintf("refill-early-%d", i), Sequence: 1, Operation: "PUT", Claim: store.RoleClaim{HolderSessionID: session, ClientInstanceID: instance}},
					}
				}
				var releases atomic.Int64
				client := &http.Client{Transport: claimRouteTransport(func(request *http.Request) (*http.Response, error) {
					defer request.Body.Close()
					var input listenerwire.UnsubscribeRequest
					if err := json.NewDecoder(request.Body).Decode(&input); err != nil {
						return nil, err
					}
					if request.Method != http.MethodPost || request.URL.Path != "/v1/interests/unsubscribe" || len(input.Topics) != 1 || !strings.HasPrefix(input.Topics[0], contracts.RoleTopicPrefix+"refill-early-") {
						return nil, fmt.Errorf("unexpected release request: %s %s %+v", request.Method, request.URL.Path, input)
					}
					releases.Add(1)
					body, err := json.Marshal(listenerwire.UnsubscribeResponse{Removed: input.Topics})
					if err != nil {
						return nil, err
					}
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(body))), Header: make(http.Header)}, nil
				})}
				responses := &releaseMarkerResponse{missing: true}
				releaseClaims(client, "http://listener.example", responses, proofs)
				if got := releases.Load(); got == 0 || got > 9 {
					t.Fatalf("%d releases after a missing marker, want 1..9 independent of the %d-role batch", got, count)
				}
				if got := responses.reads.Load(); got == 0 || got > 10010 {
					t.Fatalf("%d marker requests, want a fixed bound independent of batch size", got)
				}
				if elapsed := time.Since(started); elapsed > 21*time.Second {
					t.Fatalf("missing-marker batch took %s, want at most two in-flight 10-second confirmation windows", elapsed)
				}
				missing := 0
				for _, proof := range proofs {
					if proof.Error != "" {
						t.Fatalf("release setup failed instead of recording missing marker evidence: %s", proof.Error)
					}
					if proof.MarkerError != "" {
						missing++
						if proof.ReleaseStarted == 0 || proof.Released < proof.ReleaseStarted || proof.MarkerReadEnded < proof.Released || proof.MarkerReadEnded-proof.ReleaseStarted >= int64(markerAge) {
							t.Fatalf("missing marker lacks an acknowledged release inside purge age: %+v", proof)
						}
					}
				}
				if missing == 0 {
					t.Fatal("no missing-marker evidence reached the judge")
				}
			})
			dir := t.TempDir()
			writeJudgeJSON(t, dir, "early.json", proofs)
			output, err := os.Create(filepath.Join(dir, "verdict.txt"))
			if err != nil {
				t.Fatal(err)
			}
			saved := os.Stdout
			os.Stdout = output
			err = runJudge([]string{"role-markers", "-dir", dir})
			os.Stdout = saved
			if closeErr := output.Close(); closeErr != nil {
				t.Fatal(closeErr)
			}
			if err != nil {
				t.Fatalf("judge did not consume the stopped batch: %v", err)
			}
			verdict, err := os.ReadFile(output.Name())
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(string(verdict), "FAIL ") || !strings.Contains(string(verdict), "no readable release marker inside its purge-age window") {
				t.Fatalf("judge output %q, want the missing-marker FAIL, not INVALID or timeout", verdict)
			}
		})
	}
}

func TestReleaseClaimsConfirmsEveryMarkerWhenTheBatchSucceeds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		proofs := make([]claimEvidence, 32)
		for i := range proofs {
			proofs[i] = claimEvidence{Session: sessionID("early", i), Instance: "refill-early", Claim: roleMessage{Key: fmt.Sprintf("refill-early-%d", i), Sequence: 1}}
		}
		client := &http.Client{Transport: claimRouteTransport(func(request *http.Request) (*http.Response, error) {
			defer request.Body.Close()
			var input listenerwire.UnsubscribeRequest
			if err := json.NewDecoder(request.Body).Decode(&input); err != nil {
				return nil, err
			}
			body, err := json.Marshal(listenerwire.UnsubscribeResponse{Removed: input.Topics})
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(body)))}, err
		})}
		responses := &releaseMarkerResponse{}
		releaseClaims(client, "http://listener.example", responses, proofs)
		for _, proof := range proofs {
			if proof.Error != "" || proof.MarkerError != "" || proof.ReleaseStarted == 0 || proof.Marker.Sequence != 2 || proof.Marker.Operation != "DEL" || proof.MarkerReadEnded < proof.Released {
				t.Fatalf("release/marker was not confirmed: %+v", proof)
			}
		}
		if got := responses.reads.Load(); got != 32 {
			t.Fatalf("confirmed %d markers, want all 32", got)
		}
	})
}
