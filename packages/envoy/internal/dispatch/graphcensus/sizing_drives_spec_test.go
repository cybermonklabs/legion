package graphcensus

import (
	"context"
	"maps"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specchange"
	"github.com/sjawhar/envoy/internal/dispatch/specstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The project and the repository whose approved spec the drives of the writers of the approved
// spec of a spec source (specstore) write, and the drive of an approval of a change request.
const (
	specProject       = "SPEC"
	specRepo          = "drive/spec"
	specApprovalDrive = "specstore/apply.go#Apply"
)

// specAuthor is the person whose approvals the drives of the approved spec write.
var specAuthor = model.Actor{Kind: "user", ID: "alice"}

// specTx runs write in a transaction of its own over database and commits it, failing the test
// on what names.
func specTx(t *testing.T, database *store.Store, what string, write func(pgx.Tx) error) {
	t.Helper()
	if err := pgx.BeginFunc(context.Background(), database.Pool, write); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// specNodeCounted is what a statement's or a check's first version appends of its spec_node,
// which the term spec_node counts: its visibility, its state and its project. Each version beside
// it is a value the term spec_version counts.
var specNodeCounted = map[StoredKind][]string{
	{specstore.KindNode, graphstore.AttributeVisibility}: {"spec_node"},
	{specstore.KindNode, graphstore.AttributeState}:      {"spec_node"},
	{specstore.KindNode, graphstore.AttributeProject}:    {"spec_node"},
	{specstore.KindNode, specstore.AttributeVersion}:     {"spec_version"},
}

// specCounted is counted, a drive's first versions, with the kinds it appends beyond them.
func specCounted(counted, beyond map[StoredKind][]string) map[StoredKind][]string {
	merged := maps.Clone(counted)
	maps.Copy(merged, beyond)
	return merged
}

// specRequestBlock is the requirement block id of a change request of issue, a behavior with
// attributes beside its kind, holding text, as an issue's spec holds it: a markdown directive.
func specRequestBlock(issue, id, attributes, text string) specchange.Block {
	return specchange.Block{
		Address: issue + "/spec#" + id,
		Text:    ":::requirement{#" + id + " kind=\"behavior\"" + attributes + "}\n" + text + "\n:::\n",
	}
}

// specApprove approves the change request of issue holding blocks, in a transaction of its own
// that runs its write at once, as an approval's write phase runs what it queued
// (specstore.RunNow), and answers what it wrote.
func specApprove(t *testing.T, database *store.Store, issue string, blocks ...specchange.Block) specstore.Applied {
	t.Helper()
	ctx := context.Background()
	var applied specstore.Applied
	specTx(t, database, "approve the change request "+issue+" of "+specRepo, func(tx pgx.Tx) error {
		var err error
		applied, err = specstore.Apply(ctx, tx, specstore.Input{
			Project: specProject, Repo: specRepo, Issue: issue, Request: specchange.FromBlocks(issue, blocks),
			ChecksIncluded: true, Who: specAuthor,
			Provenance: specstore.Provenance{Act: specstore.ActApproval, Issue: issue, Person: specAuthor},
		}, specstore.RunNow(ctx, tx))
		return err
	})
	return applied
}

// specApprovalDrives is the drive of an approval of a change request (specstore.Apply) of
// drive/spec in SPEC, over a database of its own. Its Ready approves a first request, which writes
// a-bill-is-sent and a-bill-is-kept, each as its node's first version; its drive approves a second,
// which writes a second version of a-bill-is-sent, removes a-bill-is-kept, and writes
// a-bill-is-owned as its node's first version.
func specApprovalDrives(t *testing.T) []StoreDrive {
	t.Helper()
	database := storetest.Open(t)
	return []StoreDrive{{
		// a-bill-is-owned's first version, which the terms spec_node and spec_version count,
		// a-bill-is-sent's second, which spec_version counts, and a-bill-is-kept's removed value,
		// which spec_removal counts.
		Name: specApprovalDrive, Database: database, Sites: []string{specApprovalDrive},
		Ready: func(t *testing.T) {
			const issue = "<first request>"
			if applied := specApprove(t, database, issue,
				specRequestBlock(issue, "a-bill-is-sent", "", "A bill is sent."),
				specRequestBlock(issue, "a-bill-is-kept", "", "A bill is kept."),
			); len(applied.Written) != 2 {
				t.Fatalf("the first approval wrote %+v, want a-bill-is-sent and a-bill-is-kept", applied.Written)
			}
		},
		Drive: func(t *testing.T) {
			const issue = "<request>"
			if applied := specApprove(t, database, issue,
				specRequestBlock(issue, "a-bill-is-sent", ` base="1"`, "A bill is sent once."),
				specRequestBlock(issue, "a-bill-is-kept", ` base="1" removes="true"`, "A bill is kept."),
				specRequestBlock(issue, "a-bill-is-owned", "", "A bill is owned."),
			); len(applied.Written) != 3 {
				t.Fatalf("the approval wrote %+v, want a-bill-is-sent, a-bill-is-kept's removal and a-bill-is-owned", applied.Written)
			}
		},
		Counts: specCounted(specNodeCounted, map[StoredKind][]string{
			{specstore.KindNode, specstore.AttributeRemoved}: {"spec_removal"},
		}),
	}}
}
