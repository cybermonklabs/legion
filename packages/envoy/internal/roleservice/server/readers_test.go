package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestProjectVisibilityReadsLiveAccountFile(t *testing.T) {
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		"PUBLIC": {Visibility: "public"},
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
	if allowed, err := public(t.Context(), "MISSING"); !errors.Is(err, projectaccess.ErrProjectNotFound) || allowed {
		t.Fatalf("missing project = %t, %v", allowed, err)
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
	for _, which := range []string{"attempt", "caller"} {
		t.Run(which, func(t *testing.T) {
			arrived := make(chan struct{})
			ended := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/projects/PUBLIC/membership" || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "Bearer visibility-test-account" {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				close(arrived)
				<-r.Context().Done()
				close(ended)
			}))
			t.Cleanup(server.Close)
			path := filepath.Join(t.TempDir(), "access-token")
			if err := os.WriteFile(path, []byte("visibility-test-account\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			attempt, cancelAttempt := context.WithCancel(t.Context())
			defer cancelAttempt()
			caller, cancelCaller := context.WithCancel(t.Context())
			defer cancelCaller()
			public := publicProjectsOn(attempt, Values{ProjectAccessURL: server.URL, ProjectAccessTokenFile: path}, clock.Real())
			done := make(chan error, 1)
			go func() {
				allowed, err := public(caller, "PUBLIC")
				if allowed {
					err = errors.New("canceled authority granted public reach")
				}
				done <- err
			}()
			testwait.Receive(t, "the authenticated project membership request", arrived)
			if which == "attempt" {
				cancelAttempt()
			} else {
				cancelCaller()
			}
			if err := testwait.Receive(t, "the canceled project membership read", done); !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled visibility = %v", err)
			}
			testwait.Receive(t, "the HTTP request to end", ended)
		})
	}
}

func TestProjectVisibilityBoundsAuthorityRead(t *testing.T) {
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{"PUBLIC": {Visibility: "public"}}, nil)
	dispatch.SetStall(time.Minute)
	path := filepath.Join(t.TempDir(), "access-token")
	if err := os.WriteFile(path, []byte(dispatch.Token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	public := publicProjectsOn(t.Context(), Values{ProjectAccessURL: dispatch.URL, ProjectAccessTokenFile: path}, clock.Real())
	started := time.Now()
	if allowed, err := public(t.Context(), "PUBLIC"); !errors.Is(err, context.DeadlineExceeded) || allowed {
		t.Fatalf("stalled authority = %t, %v", allowed, err)
	}
	if elapsed := time.Since(started); elapsed > projectaccess.RelayedReadBound+time.Second {
		t.Fatalf("authority read took %s; bound is %s", elapsed, projectaccess.RelayedReadBound)
	}
}
