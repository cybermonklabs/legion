package docs

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheDecisionsStepsWritersTakeTheStoreLockOrder drives the decisions step's sites of the node
// and tuple store along the passes that reach them, with the machinery of
// TestEveryDocsStoreWriterTakesTheStoreLockOrder: each path lists its steps in the order it takes
// them, the list is checked against the order written on api/inbox_read.go's
// markInboxReadThreads (requireTheDocsOrderAdmits), and each step is held in turn while the
// path's backend is read at the statement it waits at and at the table locks it holds
// (requireEachDocsStepIsWaitedAtInTurn). The paths are:
//
//   - the third phase's conversion of an issue whose decisions document holds one section, which a
//     person kept (restoreIssueDecisions): under the issue's owner lock, the decisions document's
//     version without the section (writeVersion: its fence row, its block index, its
//     artifact.version and what the index stated under it), the spec's version holding the
//     section as a decision (writeVersion again, under the spec's own fence row), then the
//     section's move and the Keep carried onto the decision's node, with the keeper's node, under
//     the spec's event, and the decision_keeps row that projects the Keep (writeFacts), and last
//     the decisions document's retirement (RetireDocument, writeRetiredNode): its artifact node
//     stated gone, its artifact_retirements row and artifacts role clear, the document.retired
//     and the node's facts under it;
//   - the catch-up of a follow a process of the release before recorded (asks.CatchUpFollower,
//     run by catchUpAsk): the issue's owner lock, the ask's row, the follower row marked, and the
//     session's node and the ask node's followed_by under that build's ask.follower_added, an event
//     the log held before the pass began, so no event of this path orders them.
//
// Each path takes its issue's owner lock first, the transaction advisory lock every writer of the
// issue takes (lockArtifactOwner, store.LockOwner), which locks no table and no row; the issue's
// row is the event append's, in its write phase.
//
// Each document the conversion versions is under its own revision fence, which orders that
// document's block statement alone, as a version write's does (api's documentEdit): the version's
// insert takes the row, and its block index writes the document's block nodes, rows and tuples
// after it. A step whose table the path wrote at an earlier step is held by a gate
// (gatedDocsWrites).
func TestTheDecisionsStepsWritersTakeTheStoreLockOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, path := range []func(t *testing.T) (*docsWriterRig, docsWriter){conversionPath, followCatchUpPath} {
		rig, writer := path(t)
		t.Run(writer.name, func(t *testing.T) {
			requireTheDocsOrderAdmits(t, writer)
			requireEachDocsStepIsWaitedAtInTurn(t, ctx, rig, writer)
		})
	}
}

func issueOwnerStep(issue *string) docsStep {
	return docsStep{
		name: "the owner lock", order: docsOwnerStep,
		hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, _ docsRun) {
			t.Helper()
			if err := store.LockOwner(ctx, holder, store.IssueOwner(*issue)); err != nil {
				t.Fatalf("hold issue %s's owner lock: %v", *issue, err)
			}
		},
		at: docsOwnerStatement,
	}
}

func decisionStepRig(t *testing.T) *docsWriterRig {
	t.Helper()
	database := storetest.Open(t)
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	return &docsWriterRig{database: database, service: service}
}

func conversionPath(t *testing.T) (*docsWriterRig, docsWriter) {
	r := decisionStepRig(t)
	var issue, project, spec, decisions, specRefKey, decisionsRefKey string
	const decisionsFence, specFence, specEvent, retirement = "the decisions document's fence", "the spec's fence",
		"the spec's version event", "the retirement's event"
	fenceRow := func(document *string) func(t *testing.T, ctx context.Context, holder pgx.Tx, _ docsRun) {
		return func(t *testing.T, ctx context.Context, holder pgx.Tx, _ docsRun) {
			holdDocsRow(t, ctx, holder, `select 1 from document_block_versions where artifact_id = $1::uuid for no key update`, *document)
		}
	}
	versionFence := func(name string, document *string) docsStep {
		return docsStep{
			name: name, order: docsFenceStep, hold: fenceRow(document), at: "with head as (select ",
			takes: []docsTableLock{
				{"document_block_versions", docsRowExclusiveMode},
				{"document_search", docsRowExclusiveMode}, {"refs_grammar_owed", docsRowExclusiveMode},
				{"artifact_version_pass_owed", docsRowExclusiveMode}, {"artifact_version_counts", docsRowExclusiveMode},
				{"question_document_revisions", docsRowExclusiveMode}, {"question_version_revisions", docsRowExclusiveMode},
			},
		}
	}
	fenced := func(step docsStep, fence string) docsStep {
		step.fenced, step.fence = true, fence
		return step
	}
	caused := func(step docsStep, cause string) docsStep {
		step.caused, step.cause = true, cause
		return step
	}
	return r, docsWriter{
		name: "restoreIssueDecisions converting and retiring",
		steps: []docsStep{
			issueOwnerStep(&issue),
			versionFence(decisionsFence, &decisions),
			fenced(docsStep{
				name: "the decisions document's block nodes", order: docsNodeStep,
				hold: holdDocsTableWrites("graph_nodes"), at: docsNodeStatement,
				takes: []docsTableLock{{"graph_nodes", docsRowExclusiveMode}},
			}, decisionsFence),
			fenced(docsStep{
				name: "the decisions document's block rows", order: docsProjectionStep, names: "the decisions document's block nodes",
				hold: holdDocsTableWrites("document_blocks"), at: "delete from document_blocks",
				takes: []docsTableLock{{"document_blocks", docsRowExclusiveMode}},
			}, decisionsFence),
			fenced(docsStep{
				name: "the decisions document's tie rows", order: docsProjectionStep, names: "the decisions document's block nodes",
				hold: holdDocsTableWrites("block_refs"), at: "delete from block_refs",
				takes: []docsTableLock{{"block_refs", docsRowExclusiveMode}},
			}, decisionsFence),
			fenced(docsStep{
				name: "the decisions document's excerpt freshness", order: docsProjectionStep,
				hold: gatedDocsWrites(r, "insert", "reference_excerpt_freshness", func() string {
					return "new.artifact_id = " + docsLiteral(decisions) + "::uuid"
				}),
				at:    excerptRecordStatement,
				takes: []docsTableLock{{"reference_excerpt_freshness", docsRowExclusiveMode}},
			}, decisionsFence),
			{
				name: "the decisions document's version event", order: docsEventStep,
				hold: holdDocsTableWrites("events"), at: docsEventStatement,
				takes: []docsTableLock{{"events", docsRowExclusiveMode}, {"issues", docsRowExclusiveMode}},
			},
			fenced(caused(docsStep{
				name: "the decisions document's block tuples", order: docsTupleStep,
				hold: holdDocsTableWrites("graph_tuples"), at: docsTupleStatement,
				takes: []docsTableLock{{"graph_tuples", docsRowExclusiveMode}},
			}, "the decisions document's version event"), decisionsFence),
			versionFence(specFence, &spec),
			fenced(docsStep{
				name: "the spec's decision node", order: docsNodeStep,
				hold: holdDocsBlockNode, at: docsNodeStatement,
				takes: []docsTableLock{{"graph_nodes", docsRowExclusiveMode}},
			}, specFence),
			fenced(docsStep{
				name: "the spec's block rows", order: docsProjectionStep, names: "the spec's decision node",
				hold:  gatedDocsWrites(r, "insert", "document_blocks", func() string { return "new.artifact_id = " + docsLiteral(spec) + "::uuid" }),
				at:    "insert into document_blocks (",
				takes: []docsTableLock{{"document_blocks", docsRowExclusiveMode}},
			}, specFence),
			fenced(docsStep{
				name: "the spec's tie rows", order: docsProjectionStep, names: "the spec's decision node",
				hold:  gatedDocsWrites(r, "insert", "block_refs", func() string { return "new.artifact_id = " + docsLiteral(spec) + "::uuid" }),
				at:    "insert into block_refs (",
				takes: []docsTableLock{{"block_refs", docsRowExclusiveMode}},
			}, specFence),
			fenced(docsStep{
				name: "the spec's excerpt freshness", order: docsProjectionStep,
				hold: gatedDocsWrites(r, "insert", "reference_excerpt_freshness", func() string {
					return "new.artifact_id = " + docsLiteral(spec) + "::uuid"
				}),
				at:    excerptRecordStatement,
				takes: []docsTableLock{{"reference_excerpt_freshness", docsRowExclusiveMode}},
			}, specFence),
			{
				name: specEvent, order: docsEventStep,
				hold: gatedDocsWrites(r, "insert", "events", func() string {
					return "new.type = 'artifact.version' and new.payload->>'artifact_id' = " + docsLiteral(spec)
				}),
				at:    docsEventStatement,
				takes: []docsTableLock{{"events", docsRowExclusiveMode}},
			},
			fenced(caused(docsStep{
				name: "the spec's block tuples", order: docsTupleStep,
				hold: gatedDocsWrites(r, "insert", "graph_tuples", func() string {
					return "new.from_kind = " + docsLiteral(refs.BlockNodeKind) + " and starts_with(new.from_id, " + docsLiteral(specRefKey+"#") + ")"
				}),
				at:    docsTupleStatement,
				takes: []docsTableLock{{"graph_tuples", docsRowExclusiveMode}},
			}, specEvent), specFence),
			caused(docsStep{
				name: "the keeper's node, the move and the Keep", order: docsNodeStep,
				hold: holdDocsNewNode, at: "with graph_nodes_written as (",
				takes: []docsTableLock{{"graph_nodes", docsRowExclusiveMode}, {"graph_tuples", docsRowExclusiveMode}},
			}, specEvent),
			{
				name: "the Keep's row", order: docsProjectionStep, names: "the keeper's node, the move and the Keep",
				hold: holdDocsTableWrites("decision_keeps"), at: "insert into decision_keeps (",
				takes: []docsTableLock{{"decision_keeps", docsRowExclusiveMode}},
			},
			{
				name: "the retired document's node", order: docsNodeStep,
				hold: gatedDocsWrites(r, "insert", "graph_nodes", func() string {
					return "new.kind = " + docsLiteral(graphstore.KindArtifact) + " and new.id = " + docsLiteral(decisionsRefKey)
				}),
				at:    docsNodeStatement,
				takes: []docsTableLock{{"graph_nodes", docsRowExclusiveMode}},
			},
			{
				name: "the retired document's retirement row", order: docsProjectionStep, names: "the retired document's node",
				hold:  holdDocsTableWrites("artifact_retirements"),
				at:    "insert into artifact_retirements",
				takes: []docsTableLock{{"artifact_retirements", docsRowExclusiveMode}},
			},
			{
				name: "the retired document's role cleared", order: docsProjectionStep, names: "the retired document's node",
				hold: gatedDocsWrites(r, "update", "artifacts", func() string {
					return "new.id = " + docsLiteral(decisions) + "::uuid and new.role is null"
				}),
				at:    "update artifacts set role = null",
				takes: []docsTableLock{{"artifacts", docsRowExclusiveMode}},
			},
			docsGatedEventStep(r, retirement, model.DocumentRetiredEventType),
			caused(docsStep{
				name: "the retirement's facts", order: docsTupleStep,
				hold: gatedDocsWrites(r, "insert", "graph_tuples", func() string {
					return "new.from_kind = " + docsLiteral(graphstore.KindArtifact) + " and new.from_id = " + docsLiteral(decisionsRefKey)
				}),
				at:    docsTupleStatement,
				takes: []docsTableLock{{"graph_tuples", docsRowExclusiveMode}},
			}, retirement),
		},
		ready: func(t *testing.T, ctx context.Context) docsRun {
			r.named++
			project = fmt.Sprintf("CONV%d", r.named)
			issue = project + "-1"
			for _, statement := range []string{
				`insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`,
				`insert into issues (key, project_key, number, title, created_by, rank)
				 values ($1 || '-1', $1, 1, 'Converted', '{"kind":"user","id":"alice"}', 'U')`,
			} {
				if _, err := r.database.Pool.Exec(ctx, statement, project); err != nil {
					t.Fatalf("create issue %s: %v", issue, err)
				}
			}
			spec = r.issueDocument(t, ctx, issue, project, "spec", "spec.md", true, "", model.Actor{Kind: "user", ID: "alice"}, "# Spec\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n")
			decisions = r.issueDocument(t, ctx, issue, project, "decisions-md", "decisions.md", false, "decisions", agentOfTheReleaseBefore,
				"# Decisions\n\n## Files stay out of the corpus\n\nWe write no file beside the database.\n")
			for document, refKey := range map[string]*string{spec: &specRefKey, decisions: &decisionsRefKey} {
				if err := r.database.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1`, document).Scan(refKey); err != nil {
					t.Fatalf("read the ref_key of %s: %v", document, err)
				}
			}
			sections := decisionSectionsOf(liveTree(t, r.service, decisions))
			if len(sections) != 1 {
				t.Fatalf("the decisions document of %s holds %d sections, want one", issue, len(sections))
			}
			heading := sections[0].headingID()
			section, found, err := r.service.DecisionHeading(ctx, r.database.Pool, decisions, heading)
			if err != nil || !found {
				t.Fatalf("the heading %s reads no section (%t, %v)", heading, found, err)
			}
			keeper := r.fresh("lock-keeper")
			if _, err := r.database.Pool.Exec(ctx, `
				insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by)
				values ($1::uuid, $2, $3, 1, $4)
			`, decisions, heading, section.TextSHA256, keeper); err != nil {
				t.Fatalf("write %s's Keep of %s: %v", keeper, heading, err)
			}
			at := time.Now().UTC()
			converted, retired := issue, decisions
			return docsRun{
				document: spec,
				made:     graphstore.PersonNode(keeper, DecisionStepActor, at, graphstore.NoEvent),
				block: graphstore.Node{
					Kind: refs.BlockNodeKind, ID: specRefKey + "#" + heading, Supertag: refs.DecisionSupertag,
					Visibility: graphstore.VisibilityProject, State: graphstore.StateLive, Project: project,
					MadeAt: at, MadeBy: DecisionStepActor, SourceEvent: graphstore.NoEvent,
				},
				write: func() error {
					step := NewDecisionStep(r.database, "", nil)
					step.UseDocuments(r.service)
					pass, err := step.RestoreAndConvert(ctx, project, true, false)
					done, failed := pass.Done, pass.Failed
					if err != nil || len(failed) > 0 {
						return fmt.Errorf("the third phase answered %v with failures %+v", err, failed)
					}
					if len(done) != 1 || done[0].Issue != converted || done[0].Decisions != 1 || !done[0].Retired {
						return fmt.Errorf("the third phase did %+v, want %s's section a decision and its decisions document retired", done, converted)
					}
					var gone bool
					if err := r.database.Pool.QueryRow(ctx, `select exists (select 1 from artifact_retirements where artifact_id = $1)`, retired).Scan(&gone); err != nil || !gone {
						return fmt.Errorf("the decisions document of %s reads retired %v (%v), want it retired", converted, gone, err)
					}
					return nil
				},
			}
		},
	}
}

const excerptRecordStatement = "with e(kind, id, block_id, text) as (select * from unnest("

func (r *docsWriterRig) issueDocument(t *testing.T, ctx context.Context, issue, project, slug, name string, primary bool, role string, author model.Actor, markdown string) string {
	t.Helper()
	var id string
	var rolePointer *string
	if role != "" {
		rolePointer = &role
	}
	if err := r.database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, role, created_by)
		values ($1, $2, $3, $4, 'doc', $5, $6, '{"kind":"user","id":"alice"}')
		returning id::text
	`, issue, project, slug, name, primary, rolePointer).Scan(&id); err != nil {
		t.Fatalf("create document %s of %s: %v", slug, issue, err)
	}
	if err := joinedWrite(r.service, func(ctx context.Context) error {
		written, err := r.service.SeedText(ctx, id, markdown, author)
		if err != nil {
			return err
		}
		tx, _ := txFromContext(ctx)
		if _, err := tx.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			values ($1, 1, $2, jsonb_build_array(jsonb_build_object('kind', $3::text, 'id', $4::text)))
		`, id, written.Markdown, author.Kind, author.ID); err != nil {
			return err
		}
		_, write, err := r.service.IndexDocumentReferences(ctx, id, 1, written.Markdown)
		if err != nil {
			return err
		}
		return causeInWritePhase(ctx, tx, write, graphstore.NoEvent)
	}); err != nil {
		t.Fatalf("write document %s of %s: %v", slug, issue, err)
	}
	settleCurrentGeneration(t, r.service, id)
	return id
}

func followCatchUpPath(t *testing.T) (*docsWriterRig, docsWriter) {
	r := decisionStepRig(t)
	var issue, ask string
	return r, docsWriter{
		name: "CatchUpFollower",
		steps: []docsStep{
			issueOwnerStep(&issue),
			{
				name: "the ask's row", order: docsProjectionStep,
				hold: func(t *testing.T, ctx context.Context, holder pgx.Tx, _ docsRun) {
					holdDocsRow(t, ctx, holder, `select 1 from asks where id = $1::uuid for update`, ask)
				},
				at:    "select node_kind is not null, coalesce(issue_key, ''), coalesce(artifact_id::text, '') from asks",
				takes: []docsTableLock{{"asks", docsRowShareMode}},
			},
			{
				name: "the follower row", order: docsProjectionStep,
				hold: holdDocsTableWrites("ask_followers"), at: "update ask_followers f set node_kind",
				takes: []docsTableLock{{"ask_followers", docsRowExclusiveMode}},
			},
			{
				name: "the session's node", order: docsNodeStep,
				hold: holdDocsTableWrites("graph_nodes"), at: docsNodeStatement,
				takes: []docsTableLock{{"graph_nodes", docsRowExclusiveMode}},
			},
			{
				name: "the followed_by", order: docsTupleStep,
				hold: holdDocsTableWrites("graph_tuples"), at: docsTupleStatement,
				takes: []docsTableLock{{"graph_tuples", docsRowExclusiveMode}},
			},
		},
		ready: func(t *testing.T, ctx context.Context) docsRun {
			r.named++
			ask, issue = seedCatchUpAsk(t, r.database, fmt.Sprintf("CATCH%d", r.named))
			session := r.fresh("lock-steps-follower")
			followed := asThePreviousBuild(t, r.database, issue, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
				if _, err := tx.Exec(ctx, `insert into ask_followers (ask_id, session_id) values ($1::uuid, $2)`, ask, session); err != nil {
					return model.Event{}, err
				}
				return model.Event{Type: "ask.follower_added", Actor: catchUpAlice, Payload: model.AskFollowerEventPayload{
					AskID: ask, SessionID: session, By: catchUpAlice,
				}}, nil
			})
			caughtUp := ask
			return docsRun{write: func() error {
				failed, err := NewDecisionStep(r.database, catchUpCommit, nil).catchUp(ctx)
				if err != nil || failed {
					return fmt.Errorf("the catch-up answered failed=%v: %v", failed, err)
				}
				var marked bool
				var cause int64
				if err := r.database.Pool.QueryRow(ctx, `
					select f.node_kind is not null, coalesce((
						select t.source_event from graph_tuples t
						where t.from_kind = $3 and t.from_id = $1::uuid::text and t.kind = $4 and t.to_id = $2 and t.asserted
						order by t.seq desc limit 1), 0)
					from ask_followers f where f.ask_id = $1::uuid and f.session_id = $2
				`, caughtUp, session, graphstore.KindAsk, graphstore.TupleFollowedBy).Scan(&marked, &cause); err != nil {
					return fmt.Errorf("read the caught-up follow of %s: %w", session, err)
				}
				if !marked || cause != followed {
					return fmt.Errorf("the follow of %s reads marked %v, its followed_by caused by %d, want it marked and caused by the follow's event %d",
						session, marked, cause, followed)
				}
				return nil
			}}
		},
	}
}
