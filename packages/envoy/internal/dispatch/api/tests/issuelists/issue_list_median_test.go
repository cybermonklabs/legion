//go:build testhooks

package issuelists_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
)

// TestServeForTheMedians serves the database that MEDIAN_DSN names until its standard input closes.
func TestServeForTheMedians(t *testing.T) {
	dsn := os.Getenv("MEDIAN_DSN")
	if dsn == "" {
		t.Skip("MEDIAN_DSN is unset")
	}
	database, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Pool.Close()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database, EnvoyURL: os.Getenv("MEDIAN_LISTENER")})
	server := httptest.NewServer(handler)
	defer server.Close()
	address := os.Getenv("MEDIAN_ADDRESS")
	if err := os.WriteFile(address+".part", []byte(server.URL), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(address+".part", address); err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
}

type medianServer struct{ name, url, log string }

var medianCalls = regexp.MustCompile(`db_calls=(\d+)`)

func startMedianServer(t *testing.T, name, binary, directory, dsn, listener string) medianServer {
	t.Helper()
	address, log := filepath.Join(t.TempDir(), name), filepath.Join(t.TempDir(), name+".log")
	output, err := os.Create(log)
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command(binary, "-test.run", "^TestServeForTheMedians$", "-test.v", "-test.timeout", "60m")
	child.Dir, child.Stdout, child.Stderr = directory, output, output
	child.Env = append(os.Environ(), "MEDIAN_DSN="+dsn, "MEDIAN_ADDRESS="+address, "MEDIAN_LISTENER="+listener)
	stop, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stop.Close(); _ = child.Wait(); _ = output.Close() })
	for range 1200 {
		if url, err := os.ReadFile(address); err == nil {
			return medianServer{name, string(url), log}
		}
		time.Sleep(100 * time.Millisecond)
	}
	told, _ := os.ReadFile(log)
	t.Fatalf("the server of %s did not start:\n%s", name, told)
	return medianServer{}
}

func TestTheMediansOfTheIssueLists(t *testing.T) {
	if os.Getenv("MEDIAN_HEAD") == "" {
		t.Skip("MEDIAN_HEAD is unset")
	}
	database, corpus := openSeededCorpus(t, issuelistseed.ProductionAt(30000))
	roster := &apitest.FakeRoster{}
	const sessions = 1000
	for index := range sessions {
		roster.Set("ses_median_"+strconv.Itoa(index), "median-"+strconv.Itoa(index))
	}
	listener := newFakeListenerServer(t, roster)
	apitest.SeedExec(t, database, "the sessions' places are recorded", `insert into session_projects_filled default values on conflict do nothing`)
	apitest.SeedExec(t, database, "the sessions of the listener", `insert into agent_sessions (id, project_key, target_project_keys)
		select 'ses_median_' || n, $1, array[$1::text] from generate_series(0, $2::int - 1) n`, corpus.LargestProject, sessions)
	apitest.SeedExec(t, database, "where the sessions worked", `insert into session_projects (session_id, project_key)
		select 'ses_median_' || n, $1 from generate_series(0, $2::int - 1) n`, corpus.LargestProject, sessions)
	dsn := database.Pool.Config().ConnString()
	servers := []medianServer{
		startMedianServer(t, "base", os.Getenv("MEDIAN_BASE"), os.Getenv("MEDIAN_BASE_DIR"), dsn, listener),
		startMedianServer(t, "head", os.Getenv("MEDIAN_HEAD"), os.Getenv("MEDIAN_HEAD_DIR"), dsn, listener),
	}
	client := &http.Client{}
	send := func(server medianServer, target string) (*httptest.ResponseRecorder, time.Duration) {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.url+target, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header = apitest.NewDispatchRequest(t, http.MethodGet, target, nil, issuelistseed.Login(1)).Header
		began := time.Now()
		answer, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(answer.Body)
		took := time.Since(began)
		_ = answer.Body.Close()
		if err != nil || answer.StatusCode != http.StatusOK {
			t.Fatalf("%s: GET %s: %d %v %.300s", server.name, target, answer.StatusCode, err, body)
		}
		recorded := httptest.NewRecorder()
		recorded.Code = answer.StatusCode
		_, _ = recorded.Body.Write(body)
		return recorded, took
	}
	type page struct {
		name    string
		targets [2]string
	}
	lists := []struct{ name, path string }{
		{"all projects", "/api/v2/issues"}, {"one project", "/api/v2/projects/" + corpus.LargestProject + "/issues"},
	}
	const repetitions = 50
	measure := func(page page) {
		t.Helper()
		for range 5 {
			for at, server := range servers {
				send(server, page.targets[at])
			}
		}
		var took [2][]float64
		var bodies [2]string
		var apart []float64
		for index := range repetitions {
			var pair [2]float64
			for _, at := range [2]int{index % 2, 1 - index%2} {
				answer, duration := send(servers[at], page.targets[at])
				pair[at], bodies[at] = float64(duration.Microseconds())/1000, answer.Body.String()
				took[at] = append(took[at], pair[at])
			}
			apart = append(apart, pair[1]-pair[0])
		}
		part := func(values []float64, share float64) float64 {
			sorted := slices.Sorted(slices.Values(values))
			return sorted[int(share*float64(len(sorted)-1)+0.5)]
		}
		for at, server := range servers {
			send(server, page.targets[at])
			time.Sleep(50 * time.Millisecond)
			told, err := os.ReadFile(server.log)
			if err != nil {
				t.Fatal(err)
			}
			calls := "?"
			if found := medianCalls.FindAllStringSubmatch(string(told), -1); len(found) > 0 {
				calls = found[len(found)-1][1]
			}
			v := took[at]
			t.Logf("MEDIAN|%s|%s|n=%d|min %.2f|p25 %.2f|median %.2f|p75 %.2f|p90 %.2f|db_calls %s", page.name, server.name, len(v),
				part(v, 0), part(v, .25), part(v, .5), part(v, .75), part(v, .9), calls)
		}
		same := "same body"
		if bodies[0] != bodies[1] || page.targets[0] != page.targets[1] {
			same = "TWO BODIES"
			t.Errorf("%s: the two heads answer two bodies or name two next pages:\n%.600s\n%.600s", page.name, bodies[0], bodies[1])
		}
		t.Logf("APART|%s|head less base|p25 %.2f|median %.2f|p75 %.2f|%s|%s", page.name, part(apart, .25), part(apart, .5), part(apart, .75), same,
			strings.ReplaceAll(page.targets[1], "|", ""))
	}
	for _, stage := range []struct {
		name    string
		prepare func()
	}{
		{"no route and no claim, every project public", func() {
			apitest.SeedExec(t, database, "no route and no claim", `update issues set route = null, claimed_by = null, claimed_at = null where route is not null or claimed_by is not null`)
			apitest.SeedExec(t, database, "every project public", `update projects set visibility = 'public' where visibility <> 'public'`)
		}},
		{"no route and no claim, one project private", func() {
			apitest.SeedExec(t, database, "one project private", `update projects set visibility = 'private'
				where key = (select project_key from issues group by 1 order by count(*), 1 limit 1)`)
		}},
		{"each issue routed, one project private", func() {
			apitest.SeedExec(t, database, "a route on each issue", `update issues set route = 'role:median-' || (number % 1000)`)
		}},
	} {
		stage.prepare()
		vacuumV2PageCorpus(t, database)
		for round := range 2 {
			for _, list := range lists {
				target := list.path + "?limit=50"
				measure(page{stage.name + ", " + list.name + ", round " + strconv.Itoa(round+1), [2]string{target, target}})
			}
		}
	}
}
