package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
)

func eventMessage(t *testing.T, id int64) *nats.Msg {
	t.Helper()
	payload, err := json.Marshal(map[string]any{"id": id, "type": "comment.created"})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(contracts.Envelope{Payload: string(payload)})
	if err != nil {
		t.Fatal(err)
	}
	return &nats.Msg{Data: data}
}

func TestASessionCountsEachEventOnceOnItsTopicsAndOnceInItsMail(t *testing.T) {
	t.Parallel()
	ns := newNATSSessions()
	topic, mail := ns.receive(0, false, 1), ns.receive(0, true, 1)
	topic(eventMessage(t, 10))
	topic(eventMessage(t, 10))
	mail(eventMessage(t, 10))
	ns.receive(1, false, 1)(eventMessage(t, 10))
	topic(&nats.Msg{Data: []byte("no envelope")})

	var got []string
	for _, r := range ns.receipts.snapshot() {
		got = append(got, fmt.Sprintf("%d %t", r.EventID, r.Agent))
	}
	if want := []string{"10 false", "10 true", "10 false"}; !slices.Equal(got, want) {
		t.Errorf("receipts %q, want %q", got, want)
	}
	if ns.duplicates.Load() != 1 || ns.undecodable.Load() != 1 {
		t.Errorf("duplicates %d, undecodable %d, want 1 and 1", ns.duplicates.Load(), ns.undecodable.Load())
	}
}

func TestTablesShowSessionDelivery(t *testing.T) {
	t.Parallel()
	consumers := 3.0
	measured := stepData{name: "after", sum: summary{
		Config:   summaryConfig{Step: "after"},
		Events:   eventsSummary{DeliveryMsFromArrival: stat{N: 10, P50: 900, P99: 4000}},
		Sessions: sessionsSummary{Registered: 1000, Duplicates: 7},
		Resources: &resourcesSummary{JSConsumersMax: &consumers, RSSMiBMax: map[string]float64{"listener": 90},
			Trends: map[string]trend{"listener": {CoresFirstThird: 0.1, CoresLastThird: 0.12, RSSMiBFirstThird: 80, RSSMiBLastThird: 85}}},
	}}
	unmeasured := stepData{name: "before", sum: summary{Config: summaryConfig{Step: "before"}}}
	rows := sessionDeliveryRows(t, renderTables([]stepData{measured, unmeasured}))
	for _, col := range []struct {
		name, format string
		want         []float64
	}{
		{"sessions registered", "%f", []float64{1000}},
		{"delivery ms from arrival p50 / p99", "%f / %f", []float64{900, 4000}},
		{"events received twice", "%f", []float64{7}},
		{"listener cores first / last third", "%f / %f", []float64{0.1, 0.12}},
		{"listener RSS MiB first / last third (max)", "%f / %f (%f)", []float64{80, 85, 90}},
		{"JetStream consumers max (server-wide)", "%f", []float64{3}},
	} {
		cell := rows["after"][col.name]
		got := make([]float64, len(col.want))
		args := make([]any, len(got))
		for i := range got {
			args[i] = &got[i]
		}
		if n, err := fmt.Sscanf(strings.ReplaceAll(cell, ",", ""), col.format, args...); n != len(got) || err != nil || !slices.Equal(got, col.want) {
			t.Errorf("column %q = %q, want values %v", col.name, cell, col.want)
		}
	}
	if got := rows["before"]["JetStream consumers max (server-wide)"]; got != "-" {
		t.Errorf("the consumers of a step without samples = %q, want -", got)
	}
}

func sessionDeliveryRows(t *testing.T, md string) map[string]map[string]string {
	t.Helper()
	_, table, found := strings.Cut(md, "\n## Session delivery, listener and NATS\n")
	if !found {
		t.Fatal("the tables hold no session delivery table")
	}
	table, _, _ = strings.Cut(table, "\n## ")
	rows := map[string]map[string]string{}
	var header []string
	for line := range strings.SplitSeq(table, "\n") {
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cells := runEvidenceCells(line)
		switch {
		case header == nil:
			header = cells
		case strings.Trim(cells[0], "-:") == "":
		case len(cells) != len(header):
			t.Fatalf("row %q has %d cells for %d columns", cells[0], len(cells), len(header))
		default:
			row := make(map[string]string, len(cells))
			for i, cell := range cells {
				row[header[i]] = cell
			}
			rows[cells[0]] = row
		}
	}
	return rows
}

func runEvidenceCells(line string) []string {
	cells := strings.Split(strings.Trim(line, "|"), "|")
	for i := range cells {
		cells[i] = strings.TrimSpace(cells[i])
	}
	return cells
}
