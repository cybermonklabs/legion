package refs

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

const (
	backlinkLens         = "11111111-1111-4111-8111-111111111111"
	backlinkDocumentLens = "11111111-1111-4111-8111-111111111112"
	backlinkFindingLens  = "11111111-1111-4111-8111-111111111113"
	backlinkBlockLens    = "11111111-1111-4111-8111-111111111114"
	backlinkGoneLens     = "11111111-1111-4111-8111-111111111115"
	backlinkResultLens   = "11111111-1111-4111-8111-111111111116"
	backlinkPostLens     = "11111111-1111-4111-8111-111111111117"
	backlinkPartLens     = "11111111-1111-4111-8111-111111111118"
	backlinkFinding      = "lens/" + backlinkLens + "#f1"
	backlinkRisk         = "33333333-3333-4333-8333-333333333331"
	backlinkConstraint   = "44444444-4444-4444-8444-444444444441"
	backlinkResult       = "55555555-5555-4555-8555-555555555551"
)

func writeBacklinkReasoning(t *testing.T, tx pgx.Tx, spec, specBlock, commentBlock, message, messageBlock string) {
	t.Helper()
	for _, node := range []struct{ kind, id, supertag, state string }{
		{"lens", backlinkDocumentLens, "lens", "live"},
		{"lens", backlinkFindingLens, "lens", "live"},
		{"lens", backlinkBlockLens, "lens", "live"},
		{"lens", backlinkGoneLens, "lens", "gone"},
		{"lens", backlinkResultLens, "lens", "live"},
		{"lens", backlinkPostLens, "lens", "live"},
		{"lens", backlinkPartLens, "lens", "live"},
		{"block", backlinkFinding, "block", "live"},
		{"risk", backlinkRisk, "risk", "live"},
		{"constraint", backlinkConstraint, "constraint", "live"},
	} {
		execFixture(t, tx, "write the "+node.kind+" "+node.id, `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ($1, $2, $3, 'project', $4, now(), '{"kind":"user","id":"alice"}', 0)
		`, node.kind, node.id, node.supertag, node.state)
	}
	for _, tuple := range []struct {
		fromKind, fromID, kind, toKind, toID string
		asserted                             bool
	}{
		{"lens", backlinkLens, "part_of", "issue", "CORE-1", true},
		{"block", backlinkFinding, "part_of", "lens", backlinkLens, true},
		{"block", backlinkFinding, "authored_by", "person", "person-backlink@example.com", true},
		{"risk", backlinkRisk, "part_of", "lens", backlinkLens, true},
		{"risk", backlinkRisk, "prevented_by", "block", specBlock, true},
		{"lens", backlinkDocumentLens, "part_of", "artifact", spec, true},
		{"lens", backlinkDocumentLens, "triggered_by", "lens", backlinkLens, true},
		{"lens", backlinkFindingLens, "part_of", "lens_block", backlinkFinding, true},
		{"lens", backlinkBlockLens, "part_of", "comment_block", commentBlock, true},
		{"lens", backlinkPostLens, "part_of", "message", message, true},
		{"lens", backlinkPartLens, "part_of", "message_block", messageBlock, true},
		{"constraint", backlinkConstraint, "part_of", "issue", "CORE-1", true},
		{"lens", backlinkResultLens, "part_of", ResultNodeKind, backlinkResult, true},
		{"lens", backlinkGoneLens, "part_of", "issue", "CORE-1", true},
		{"constraint", backlinkConstraint, "part_of", "issue", "CORE-2", true},
		{"constraint", backlinkConstraint, "part_of", "issue", "CORE-2", false},
	} {
		execFixture(t, tx, "write "+tuple.fromKind+" "+tuple.fromID+" -"+tuple.kind+"-> "+tuple.toKind+" "+tuple.toID, `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ($1, $2, $3, $4, $5, now(), '{"kind":"user","id":"alice"}', 0, $6)
		`, tuple.fromKind, tuple.fromID, tuple.kind, tuple.toKind, tuple.toID, tuple.asserted)
	}
}
