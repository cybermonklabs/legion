package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAWholeDispatchWithoutItsMachineIDStartsUnderAGrantWithoutTheRow(t *testing.T) {
	t.Parallel()
	server, seed, _ := outboxInboxServer(t, "whole-start", false)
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
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL: server.URL(), SkipProvision: true, Without: []string{machineIDSetting}, Env: map[string]string{bus.NkeySeedEnvVar: seed},
	})
	process.waitHealthy(t)
	get := func(path string) (int, string) {
		response, err := http.Get(process.url(path))
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, string(body)
	}
	drained := func(what string) {
		testwait.Until(t, what, func() (int, bool) { left := unsentEvents(t, database); return left, left == 0 })
	}
	first := laneEvents("T-1", "first", 1)
	appendEvents(t, database, broker, first)
	drained("the first event sent, so the take is over")
	code, body := get("/healthz")
	var health map[string]any
	if err := json.Unmarshal([]byte(body), &health); err != nil || code != http.StatusOK || health["ok"] != true || health["outbox_one_at_a_time"] != true {
		t.Errorf("/healthz = %d %s (%v), want 200, ok and outbox_one_at_a_time true", code, body, err)
	}
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	sends, err := admin.SubscribeSync(bus.NotificationTopicPrefix + ">")
	if err != nil {
		t.Fatal(err)
	}
	if err := admin.Flush(); err != nil {
		t.Fatal(err)
	}
	lane := laneEvents("T-1", "lane", 20)
	appendEvents(t, database, broker, lane)
	drained("the lane of 20 events sent")
	requireStoredOnceInOrder(t, server.AdminURL, "T-1", append(first, lane...))
	replies := repliesOf(t, admin, sends, lane)
	batched, elsewhere := 0, 0
	for _, reply := range replies {
		if strings.HasSuffix(reply, fastBatchReplySuffix) {
			batched++
		}
		if !strings.HasPrefix(reply, "_INBOX.") {
			elsewhere++
		}
	}
	t.Logf("%d sends of the lane, %d in a fast batch, %d answered outside _INBOX.", len(replies), batched, elsewhere)
	if len(replies) != 40 || batched != 0 || elsewhere != 0 {
		t.Errorf("want 40 single publishes answered under _INBOX.")
	}
	if _, metrics := get("/metrics"); strings.Contains(metrics, "envoy_dispatch_outbox_windows_total{") {
		t.Errorf("/metrics counts a run handed to a fast batch")
	}
	if !process.logged("level=WARN", "ENVOY_MACHINE_ID is unset") {
		t.Errorf("no Warn line names ENVOY_MACHINE_ID")
	}
}
