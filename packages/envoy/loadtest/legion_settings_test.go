package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	dispatchidentity "github.com/sjawhar/envoy/internal/dispatch/identity"
)

// TestLegionSettingsNamesTheStandInInEachProjectAsAPerson: legion-settings sets each project's
// Legion daemon to the stand-in through Dispatch's own route as the person it names, makes a
// project Dispatch lacks before setting it, and stops on any other answer, naming the project and
// Dispatch's answer; a flag that names no project key is refused before any call.
func TestLegionSettingsNamesTheStandInInEachProjectAsAPerson(t *testing.T) {
	t.Parallel()
	const stateURL, person = "http://stub-legion.loadtest.svc:8782", "loadgen-legion"
	type call struct{ method, path, person, body string }
	var mu sync.Mutex
	var calls []call
	made := map[string]bool{"LGA": true}
	refuse := map[string]int{"LGC": http.StatusForbidden}
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, call{r.Method, r.URL.Path, r.Header.Get(dispatchidentity.UserHeader), string(body)})
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/projects":
			var project struct{ Key string }
			_ = json.Unmarshal(body, &project)
			made[project.Key] = true
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/legion/daemon"):
			key := strings.Split(r.URL.Path, "/")[4]
			switch {
			case refuse[key] != 0:
				w.WriteHeader(refuse[key])
				_, _ = io.WriteString(w, `{"code":"FORBIDDEN"}`)
			case !made[key]:
				w.WriteHeader(http.StatusNotFound)
			default:
				w.WriteHeader(http.StatusOK)
			}
		default:
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	defer dispatch.Close()

	opts, err := legionSettingsArgs([]string{"-dispatch-url", dispatch.URL, "-state-url", stateURL, "-person", person, "-projects", "LGA, LGB"})
	if err != nil {
		t.Fatal(err)
	}
	if err := setLegionDaemons(t.Context(), newAPI(opts.dispatchURL, "", 1), opts); err != nil {
		t.Fatalf("legion-settings over LGA and a project the copy lacks: %v", err)
	}
	setting := `{"state_url":"` + stateURL + `"}`
	want := []call{
		{http.MethodPut, "/api/v2/projects/LGA/legion/daemon", person, setting},
		{http.MethodPut, "/api/v2/projects/LGB/legion/daemon", person, setting},
		{http.MethodPost, "/api/v1/projects", person, `{"key":"LGB","name":"Legion stand-in LGB"}`},
		{http.MethodPut, "/api/v2/projects/LGB/legion/daemon", person, setting},
	}
	if !slices.Equal(calls, want) {
		t.Errorf("legion-settings called %+v; want %+v", calls, want)
	}

	opts.projects = []string{"LGC"}
	if err := setLegionDaemons(t.Context(), newAPI(opts.dispatchURL, "", 1), opts); err == nil ||
		!strings.Contains(err.Error(), "LGC's Legion setting answered 403") {
		t.Errorf("a setting Dispatch refused was taken, or refused otherwise than by its project and answer: %v", err)
	}
	for _, bad := range [][]string{
		{"-dispatch-url", dispatch.URL, "-state-url", stateURL, "-person", person, "-projects", "lga"},
		{"-dispatch-url", dispatch.URL, "-state-url", stateURL, "-person", person},
		{"-dispatch-url", "dispatch", "-state-url", stateURL, "-person", person, "-projects", "LGA"},
	} {
		if _, err := legionSettingsArgs(bad); err == nil {
			t.Errorf("legion-settings took %q", bad)
		}
	}
}
