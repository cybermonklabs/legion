package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const refusedOutboxLine = "dispatch outbox: the server refused the outbox's inbox"

// A whole Dispatch whose outbox inbox was refused from its start never answers ready, also once the
// refused connection is gone, until the row comes and the inbox is confirmed.
func TestAWholeDispatchRefusedAtItsStartStaysNotReadyWithoutItsConnection(t *testing.T) {
	t.Parallel()
	const machine = "whole-refused-start"
	server, seed, regrant := outboxInboxServer(t, machine, false)
	_, provision := streamCheckBus(t, server.AdminURL)
	if err := bustest.ProvisionPrivateProjects(provision, 1); err != nil {
		t.Fatal(err)
	}
	if err := bustest.ProvisionCIEvidence(provision, 1); err != nil {
		t.Fatal(err)
	}
	database, broker := storetest.Open(t), events.NewBroker()
	seedIssues(t, database,
		`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('T-1', 'TT', 1, 'Test issue', '{"kind":"user","id":"alice"}', 'U')`,
	)
	proxy := testnats.StartProxy(t, server.URL())
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL: proxy.URL(), SkipProvision: true, Env: map[string]string{bus.NkeySeedEnvVar: seed, machineIDSetting: machine},
	})
	probe := func(path string) (int, string) {
		response, err := http.Get(process.url(path))
		if err != nil {
			return 0, err.Error()
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return response.StatusCode, string(body)
	}
	testwait.Until(t, "the body naming the refusal", func() (string, bool) {
		if process.listeningLine() == "" {
			return "not listening", false
		}
		_, body := probe("/healthz")
		return body, strings.Contains(body, `"outbox_inbox_refused":"`)
	})
	waiting := laneEvents("T-1", "refused-start", 5)
	appendEvents(t, database, broker, waiting)
	sample := func(when string, during time.Duration) {
		seen := map[string]int{}
		for end := time.Now().Add(during); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			health, body := probe("/healthz")
			ready, missing := probe("/readyz")
			var read map[string]any
			_ = json.Unmarshal([]byte(body), &read)
			seen[fmt.Sprintf("healthz=%d inbox=%v up=%v refusal named=%t readyz=%d %s", health, read["outbox_inbox"], read["outbox_nats"], read["outbox_inbox_refused"] != nil, ready, strings.TrimSpace(missing))]++
			if health == http.StatusOK || ready == http.StatusOK {
				t.Errorf("%s: /healthz %d, /readyz %d, want 503 on both", when, health, ready)
				break
			}
		}
		for row, times := range seen {
			t.Logf("%s, %d times: %s", when, times, row)
		}
	}
	sample("refused", 3*time.Second)
	proxy.Cut()
	sample("the refused connection gone", 5*time.Second)
	proxy.Restore()
	sample("connected again without the row", 5*time.Second)
	if left := unsentEvents(t, database); left != len(waiting) {
		t.Errorf("%d events unsent while refused, want all %d", left, len(waiting))
	}
	regrant(true)
	testwait.Until(t, "the waiting events sent once the row is there", func() (int, bool) { left := unsentEvents(t, database); return left, left == 0 })
	requireStoredOnceInOrder(t, server.AdminURL, "T-1", waiting)
	health, body := probe("/healthz")
	if ready, _ := probe("/readyz"); health != http.StatusOK || ready != http.StatusOK {
		t.Errorf("once confirmed: /healthz %d %s, /readyz %d, want 200 on both", health, body, ready)
	}
	t.Logf("%d Error lines of the refusal", len(process.logLines("level=ERROR", refusedOutboxLine)))
}

// A whole Dispatch whose outbox inbox was confirmed once, then lost its row on the server, and got
// it back: the probes, the refusal's name, the Error lines, what is sent meanwhile and after.
func TestAWholeDispatchKeepsServingWhenItsConfirmedRowIsWithdrawn(t *testing.T) {
	t.Parallel()
	const machine = "whole-withdrawn"
	server, seed, regrant := outboxInboxServer(t, machine, true)
	_, provision := streamCheckBus(t, server.AdminURL)
	if err := bustest.ProvisionPrivateProjects(provision, 1); err != nil {
		t.Fatal(err)
	}
	if err := bustest.ProvisionCIEvidence(provision, 1); err != nil {
		t.Fatal(err)
	}
	database, broker := storetest.Open(t), events.NewBroker()
	seedIssues(t, database,
		`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('T-1', 'TT', 1, 'Test issue', '{"kind":"user","id":"alice"}', 'U')`,
	)
	proxy := testnats.StartProxy(t, server.URL())
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL: proxy.URL(), SkipProvision: true, Env: map[string]string{bus.NkeySeedEnvVar: seed, machineIDSetting: machine},
	})
	process.waitHealthy(t)
	get := func(path string) (int, map[string]any) {
		t.Helper()
		response, err := http.Get(process.url(path))
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		var read map[string]any
		if err := json.Unmarshal(body, &read); err != nil {
			t.Fatalf("%s: %v: %s", path, err, body)
		}
		return response.StatusCode, read
	}
	drained := func(what string) {
		t.Helper()
		testwait.Until(t, what, func() (int, bool) { left := unsentEvents(t, database); return left, left == 0 })
	}
	first := laneEvents("T-1", "first", 1)
	appendEvents(t, database, broker, first)
	drained("the first event sent")
	code, health := get("/healthz")
	t.Logf("confirmed: /healthz %d inbox=%v refused=%v", code, health["outbox_inbox"], health["outbox_inbox_refused"])
	confirmedOn := newestOutboxConnection(t, server)

	regrant(false)
	testwait.Until(t, "the body naming the refusal", func() (any, bool) {
		_, health := get("/healthz")
		return health["outbox_inbox_refused"], health["outbox_inbox_refused"] != nil
	})
	waiting := laneEvents("T-1", "while-withdrawn", 20)
	appendEvents(t, database, broker, waiting)
	seen, connections := map[string]int{}, map[uint64]bool{}
	cut, restored := time.Now().Add(10*time.Second), false
	for end := time.Now().Add(25 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		if now := time.Now(); !restored && now.After(cut) {
			proxy.Cut()
			time.Sleep(time.Second)
			proxy.Restore()
			restored = true
		}
		code, health := get("/healthz")
		ready, missing := get("/readyz")
		livez, err := http.Get(process.url("/livez"))
		if err != nil {
			t.Fatal(err)
		}
		_ = livez.Body.Close()
		seen[fmt.Sprintf("healthz=%d ok=%v inbox=%v refusal named=%t readyz=%d missing=%v livez=%d", code, health["ok"], health["outbox_inbox"], health["outbox_inbox_refused"] != nil, ready, missing["missing"], livez.StatusCode)]++
		for _, conn := range server.Connections(t) {
			if conn.Name == "dispatch-outbox" {
				connections[conn.Cid] = true
			}
		}
		if code != http.StatusOK || ready != http.StatusOK {
			t.Errorf("a withdrawn row after a confirmation: /healthz %d, /readyz %d, want 200 on both", code, ready)
			break
		}
	}
	for row, times := range seen {
		t.Logf("withdrawn, %d times: %s", times, row)
	}
	t.Logf("the outbox's connections seen while withdrawn: %d, the confirmed one was %d", len(connections), confirmedOn)
	if left := unsentEvents(t, database); left != len(waiting) {
		t.Errorf("%d events unsent while withdrawn, want all %d", left, len(waiting))
	}
	if stored := streamBySubject(t, server.AdminURL); slices.ContainsFunc(issueSubjectsOf("T-1"), func(subject string) bool { return len(stored[subject]) != 1 }) {
		t.Errorf("the stream holds %v while withdrawn, want the first event alone", stored)
	}
	lines := process.logLines("level=ERROR")
	refusals := 0
	for _, line := range lines {
		if strings.Contains(line, refusedOutboxLine) {
			refusals++
			t.Logf("Error line: %.300s", line)
		}
	}
	if refusals == 0 {
		t.Errorf("no Error line says %q, of %d Error lines", refusedOutboxLine, len(lines))
	}
	t.Logf("%d Error lines of the refusal, of %d Error lines", refusals, len(lines))

	regrant(true)
	given := time.Now()
	drained("the waiting events sent once the row is back")
	t.Logf("all sent %s after the row came back", time.Since(given).Round(time.Millisecond))
	requireStoredOnceInOrder(t, server.AdminURL, "T-1", append(first, waiting...))
	testwait.Until(t, "the refusal gone from the body", func() (any, bool) {
		code, health := get("/healthz")
		return health["outbox_inbox_refused"], code == http.StatusOK && health["outbox_inbox_refused"] == nil
	})
}
