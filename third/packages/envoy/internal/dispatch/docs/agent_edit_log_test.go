//go:build testhooks

package docs

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog/agentedits"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestACommittedAgentEditLogsItsPathAndTheCausesOfItsWholeRenders(t *testing.T) {
	t.Parallel()
	const marker = "Heliotrope"
	const document = "Alpha paragraph holds the words.\n\nBravo paragraph holds " + marker + ".\n"
	edited := []model.EditOp{{Op: "replace", Find: "holds the words", With: "now holds the words"}}
	for _, row := range []struct {
		name    string
		cold    bool
		ops     []model.EditOp
		refused bool
		want    []agentedits.Line
	}{
		{name: "an edit of a room in memory", ops: edited, want: []agentedits.Line{{Path: "warm"}}},
		{name: "an edit of a document that no room holds", cold: true, ops: edited, want: []agentedits.Line{{Path: "cold", WholeCauses: "load"}}},
		{name: "a refused edit", ops: []model.EditOp{{Op: "replace", Find: "words it does not hold", With: "x"}}, refused: true},
		{name: "an edit that changes nothing", ops: []model.EditOp{{Op: "replace", Find: "holds the words", With: "holds the words"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			logs, logger := testLogger(slog.LevelInfo)
			service, artifactID := newTestServiceTo(t, logger)
			seedSettledDocument(t, service, artifactID, document)
			if row.cold {
				closeDocumentRoom(t, service, artifactID)
			}
			before := logs.Len()
			_, err := joinedApplyOps(service, artifactID, row.ops, reuseAgent, nil)
			if (err != nil) != row.refused {
				t.Fatalf("the edit answered %v, want refused=%t", err, row.refused)
			}
			logged := logs.String()[before:]
			var got []agentedits.Line
			if err := agentedits.Read(strings.NewReader(logged), func(line agentedits.Line) {
				if line.Message == agentedits.AgentEditMessage {
					got = append(got, agentedits.Line{Path: line.Path, WholeCauses: line.WholeCauses})
				}
			}); err != nil {
				t.Fatalf("read the server's log: %v\n%s", err, logged)
			}
			if len(got) != len(row.want) || len(got) == 1 && got[0] != row.want[0] {
				t.Errorf("the edit logged %+v, want %+v:\n%s", got, row.want, logged)
			}
			if strings.Contains(logged, marker) {
				t.Errorf("the log holds the document's own text:\n%s", logged)
			}
		})
	}
}
