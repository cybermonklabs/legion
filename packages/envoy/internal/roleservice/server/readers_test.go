package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/internal/testsocks5"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func TestProjectVisibilityReadsLiveAccountFile(t *testing.T) {
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		"PUBLIC":  {Visibility: "public"},
		"PRIVATE": {Visibility: "private"},
		"UNKNOWN": {Visibility: "unknown"},
	}, nil)
	path := filepath.Join(t.TempDir(), "access-token")
	values, err := ReadSettings(settingsEnvironment(
		"ENVOY_ROLE_PROJECT_ACCESS_URL="+dispatch.URL,
		"ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE="+path,
	))
	if err != nil {
		t.Fatal(err)
	}
	public := publicProjectsOn(t.Context(), values, clock.Real())
	if allowed, err := public(t.Context(), "PUBLIC"); err == nil || allowed {
		t.Fatalf("missing credential granted reach: %t, %v", allowed, err)
	}
	if err := os.WriteFile(path, []byte(dispatch.Token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if allowed, err := public(t.Context(), "PUBLIC"); err != nil || !allowed {
		t.Fatalf("live credential and explicit public answer = %t, %v", allowed, err)
	}
	if allowed, err := public(t.Context(), "PRIVATE"); err != nil || allowed {
		t.Fatalf("private project = %t, %v", allowed, err)
	}
	if allowed, err := public(t.Context(), "UNKNOWN"); !errors.Is(err, projectaccess.ErrUnknownVisibility) || allowed {
		t.Fatalf("unknown visibility = %t, %v", allowed, err)
	}
	if allowed, err := public(t.Context(), "MISSING"); err != nil || allowed {
		t.Fatalf("confirmed absent project = %t, %v", allowed, err)
	}
	dispatch.SetRow("PUBLIC", projectaccesstest.Row{Visibility: "private"})
	if allowed, err := public(t.Context(), "PUBLIC"); err != nil || allowed {
		t.Fatalf("changed visibility retained public reach: %t, %v", allowed, err)
	}
	dispatch.SetDown(true)
	if allowed, err := public(t.Context(), "PUBLIC"); err == nil || allowed {
		t.Fatalf("unavailable authority granted reach: %t, %v", allowed, err)
	}
}

func TestProjectVisibilityEndsWithAttemptOrCaller(t *testing.T) {
	for _, transport := range []string{"direct", "socket", "proxy"} {
		for _, which := range []string{"attempt", "caller"} {
			t.Run(transport+"/"+which, func(t *testing.T) {
				arrived := make(chan struct{})
				ended := make(chan struct{})
				handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodGet || r.URL.Path != visibilityRoute || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "Bearer "+visibilityAccount {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					close(arrived)
					<-r.Context().Done()
					close(ended)
				})
				server := httptest.NewServer(handler)
				t.Cleanup(server.Close)
				var extra []string
				switch transport {
				case "socket":
					socket := testtmp.Socket(t, "public.sock")
					serveUnix(t, socket, handler)
					extra = []string{"ENVOY_ROLE_PROJECT_ACCESS_SOCKET=" + socket}
				case "proxy":
					proxy := testsocks5.Start(t, server.Listener.Addr().String())
					extra = []string{"ENVOY_ROLE_PROJECT_ACCESS_PROXY_URL=socks5h://" + proxy.Addr}
				}
				attempt, cancelAttempt := context.WithCancel(t.Context())
				defer cancelAttempt()
				caller, cancelCaller := context.WithCancel(t.Context())
				defer cancelCaller()
				public := publicProjectsOn(attempt, projectAccessValues(t, server.URL, extra...), clock.Real())
				done := make(chan error, 1)
				go func() {
					allowed, err := public(caller, "PUBLIC")
					if allowed {
						err = errors.New("canceled authority granted public reach")
					}
					done <- err
				}()
				testwait.Receive(t, "the authenticated public-visibility request", arrived)
				if which == "attempt" {
					cancelAttempt()
				} else {
					cancelCaller()
				}
				if err := testwait.Receive(t, "the canceled public-visibility read", done); !errors.Is(err, context.Canceled) {
					t.Fatalf("canceled visibility = %v", err)
				}
				testwait.Receive(t, "the HTTP request to end", ended)
			})
		}
	}
}

func TestProjectVisibilityBoundsAuthorityRead(t *testing.T) {
	arrived := make(chan struct{})
	ended := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(arrived)
		<-r.Context().Done()
		close(ended)
	}))
	t.Cleanup(server.Close)
	timer := clocktest.Held()
	public := publicProjectsOn(t.Context(), projectAccessValues(t, server.URL), timer)
	done := make(chan error, 1)
	go func() {
		allowed, err := public(t.Context(), "PUBLIC")
		if allowed {
			err = errors.New("timed-out authority granted public reach")
		}
		done <- err
	}()
	testwait.Receive(t, "the authority request", arrived)
	timer.Advance(projectaccess.RelayedReadBound)
	if err := testwait.Receive(t, "the clock-bounded authority read", done); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("stalled authority = %v", err)
	}
	testwait.Receive(t, "the bounded HTTP request to end", ended)
}

func TestMarkEvidenceFromKeepsStateAndFenceApart(t *testing.T) {
	fenced := jsstore.MarkOrigin{Fence: 1}
	standing := jsstore.MarkEvidence{Record: &native.MarkRecord{}, Origin: fenced}
	ended := jsstore.MarkEvidence{Record: &native.MarkRecord{Ended: &native.MarkEnded{}}, Origin: fenced}
	for _, tc := range []struct {
		name     string
		evidence jsstore.MarkEvidence
		mode     jsstore.MarkReadMode
		want     rolelease.MarkEvidence
	}{
		{"fresh-standing", standing, jsstore.MarkReadFresh, rolelease.MarkEvidence{Session: "ses_holder", State: rolelease.MarkStanding, Basis: rolelease.MarkDecisionFence}},
		{"fresh-ended", ended, jsstore.MarkReadFresh, rolelease.MarkEvidence{Session: "ses_holder", State: rolelease.MarkEnded, Basis: rolelease.MarkDecisionFence}},
		{"cached-absent", jsstore.MarkEvidence{Absent: true, Origin: fenced}, jsstore.MarkReadCached, rolelease.MarkEvidence{Session: "ses_holder", State: rolelease.MarkAbsentConfirmed, Basis: rolelease.MarkFenced}},
		{"withheld-omission", jsstore.MarkEvidence{Origin: fenced}, jsstore.MarkReadWithhold, rolelease.MarkEvidence{Session: "ses_holder", Basis: rolelease.MarkFenced}},
		{"recovery-absent-fresh", jsstore.MarkEvidence{Absent: true}, jsstore.MarkReadFresh, rolelease.MarkEvidence{Session: "ses_holder", Basis: rolelease.MarkUnqualified}},
		{"recovery-absent-cached", jsstore.MarkEvidence{Absent: true}, jsstore.MarkReadCached, rolelease.MarkEvidence{Session: "ses_holder", Basis: rolelease.MarkUnqualified}},
		{"recovery-standing-cached", jsstore.MarkEvidence{Record: &native.MarkRecord{}}, jsstore.MarkReadCached, rolelease.MarkEvidence{Session: "ses_holder", Basis: rolelease.MarkUnqualified}},
		{"recovery-ended-fresh", jsstore.MarkEvidence{Record: &native.MarkRecord{Ended: &native.MarkEnded{}}}, jsstore.MarkReadFresh, rolelease.MarkEvidence{Session: "ses_holder", Basis: rolelease.MarkUnqualified}},
		{"unknown-mode", standing, jsstore.MarkReadWithhold + 1, rolelease.MarkEvidence{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := MarkEvidenceFrom("ses_holder", tc.evidence, tc.mode); got != tc.want {
				t.Fatalf("mark=%+v want=%+v", got, tc.want)
			}
		})
	}
}
