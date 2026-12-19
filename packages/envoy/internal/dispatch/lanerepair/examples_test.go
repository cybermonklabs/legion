package lanerepair_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/contractshape"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// recorded is GitHub's documented example of name (scripts/fixtures/github/recorded), compact as
// GitHub sends a body, and the same body decoded.
func recorded(t *testing.T, name string) ([]byte, map[string]any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "scripts", "fixtures", "github", "recorded", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		t.Fatal(err)
	}
	body := map[string]any{}
	if err := json.Unmarshal(compact.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return compact.Bytes(), body
}

// Each lane kind this slice produces matches its kind's example (contractshape.Check): a check_run
// envelope as the webhook route builds it (contracts.GithubCIEnvelope), the envelope alone; an
// ordinary repair answer as PublishRead stores it on the stream, against repair.overdue; and the
// intake's replay of a parked delivery (cievents.ReplayEnvelope), against repair.replay; body left
// out of both repairs.
func TestTheLaneKindsThisSliceBuildsMatchTheirExamples(t *testing.T) {
	t.Run("check_run", func(t *testing.T) {
		raw, body := recorded(t, "check_run-completed")
		item := contracts.GithubCIEnvelope(contracts.GithubEnvelopeInput{
			Event: contracts.GithubCheckRun, Delivery: "a1b2c3d4-e5f6-11ef-8a9b-0c1d2e3f4a5b", Body: body,
			EventID: "9f2c4e1a7b3d4f60a1c2e3f405162738", TraceID: "4bf92f3577b34da6a3ce929d0e0e4736",
		}, raw)
		envelope, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		contractshape.Check(t, contracts.GithubCheckRun, envelope, nil)
	})
	t.Run("repair.overdue", func(t *testing.T) {
		client, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, bus.WithReplicas(1))
		if err != nil {
			t.Fatalf("connect the bus: %v", err)
		}
		t.Cleanup(func() { bustest.Close(t, client) })
		for _, store := range topology.Declared() {
			if store.Name() == topology.CIEventsStream {
				config := store.Config()
				config.Replicas, config.MaxBytes = 1, 1<<20
				if _, err := client.JS().AddStream(&config, testnats.MaxWait(t)); err != nil {
					t.Fatalf("make %s: %v", config.Name, err)
				}
			}
		}
		publisher := &lanerepair.Publisher{Bus: client}
		read := lanerepair.Read{
			Object:   lanerepair.Object{Kind: contracts.GithubCheckRun, Repo: "octo-org/octo-repo", HeadSHA: "6dcb09b5b57875f334f61aebed695e2e4193db5e", ID: 1000001},
			Boundary: 98765432, BoundaryEpoch: 1_796_083_200_000_000, ReadAt: time.Date(2026, 12, 19, 3, 41, 7, 500_000_000, time.UTC),
			Answers: []lanerepair.Answer{{Kind: contracts.GithubCheckRun, ID: 1000001, Status: http.StatusOK, Phase: contracts.RepairPhaseObject,
				Body: json.RawMessage(`{"id":1000001,"name":"build","status":"completed","conclusion":"success"}`)}},
		}
		acks, err := publisher.PublishRead(testwait.Context(t), read, lanerepair.Fields{Reason: contracts.RepairOverdue, Need: "1"})
		if err != nil || len(acks) != 1 {
			t.Fatalf("PublishRead = %v, %v; want one acknowledgement", acks, err)
		}
		msg, err := client.JS().GetMsg(topology.CIEventsStream, acks[0].Sequence, testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("read the stored answer: %v", err)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(msg.Data, &item); err != nil {
			t.Fatal(err)
		}
		contractshape.Check(t, "repair.overdue", msg.Data, []byte(item.Payload))
	})
	t.Run("repair.replay", func(t *testing.T) {
		raw, body := recorded(t, "workflow_job-completed")
		subject := contracts.GithubCISubject("octo-org", "octo-repo", contracts.GithubWorkflowJob)
		parked := contracts.GithubCIEnvelope(contracts.GithubEnvelopeInput{
			Event: contracts.GithubWorkflowJob, Delivery: "a1b2c3d4-e5f6-11ef-8a9b-0c1d2e3f4a5b", Body: body,
			EventID: "9f2c4e1a7b3d4f60a1c2e3f405162738", TraceID: "4bf92f3577b34da6a3ce929d0e0e4736",
		}, raw)
		stored, err := json.Marshal(parked)
		if err != nil {
			t.Fatal(err)
		}
		item, err := cievents.ReplayEnvelope(subject, stored, 1_796_083_200_000_000, 98761234, time.Date(2026, 12, 19, 3, 20, 11, 250_000_000, time.UTC))
		if err != nil {
			t.Fatalf("ReplayEnvelope: %v", err)
		}
		envelope, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		contractshape.Check(t, "repair.replay", envelope, []byte(item.Payload))
	})
}
