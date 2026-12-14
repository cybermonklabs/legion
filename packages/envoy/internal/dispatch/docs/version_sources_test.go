package docs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"log/slog"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// requireWrittenSource requires src to be the written source of a version that stores markdown and
// whose writer held tree: its bytes decode to tree, value for value, its Markdown hash is
// markdown's, and its digest is tree's own at the first content revision, recorded by this
// unstamped test build.
func requireWrittenSource(t *testing.T, src store.VersionSource, tree *pmdoc.Node, markdown string) {
	t.Helper()
	decoded, err := pmdoc.DecodeSource(src.SourceBytes)
	if err != nil {
		t.Fatalf("decode the source of version %d: %v", src.VersionNumber, err)
	}
	got, err := pmdoc.EncodeSource(decoded)
	if err != nil {
		t.Fatalf("encode the decoded source of version %d: %v", src.VersionNumber, err)
	}
	want, err := pmdoc.EncodeSource(tree)
	if err != nil {
		t.Fatalf("encode the tree version %d's writer held: %v", src.VersionNumber, err)
	}
	if !bytes.Equal(got, want) {
		decodedJSON, _ := decoded.JSON()
		treeJSON, _ := tree.JSON()
		t.Fatalf("the source of version %d decodes to\n%s\nwant the tree its writer held\n%s", src.VersionNumber, decodedJSON, treeJSON)
	}
	digest, err := pmdoc.ContentDigest(tree)
	if err != nil {
		t.Fatalf("digest the tree version %d's writer held: %v", src.VersionNumber, err)
	}
	if src.ContentDigest != digest || src.ContentRevisionP != pmdoc.FirstContentRevision.P || src.ContentRevisionS != pmdoc.FirstContentRevision.S {
		t.Fatalf("the source of version %d holds digest %x at (%d, %d), want %x at %+v", src.VersionNumber,
			src.ContentDigest, src.ContentRevisionP, src.ContentRevisionS, digest, pmdoc.FirstContentRevision)
	}
	if src.MarkdownSHA256 != sha256.Sum256([]byte(markdown)) {
		t.Fatalf("the source of version %d is bound to other Markdown than the %q it stores", src.VersionNumber, markdown)
	}
	if src.Basis != store.SourceWritten || src.CodecRevision != pmdoc.SourceCodecRevision || src.RecordingBuild != unstampedBuild ||
		src.OriginalUploadBytes != nil || src.QualificationEvidence != nil {
		t.Fatalf("the source of version %d is basis %q, codec %d, build %q, upload bytes %v, evidence %s; want a written source of codec %d recorded by %q",
			src.VersionNumber, src.Basis, src.CodecRevision, src.RecordingBuild, src.OriginalUploadBytes, src.QualificationEvidence,
			pmdoc.SourceCodecRevision, unstampedBuild)
	}
}

// readStoredSource is the source the table holds for version of artifactID, failing the test where
// it holds none.
func readStoredSource(t *testing.T, q store.Queryer, artifactID string, version int) store.VersionSource {
	t.Helper()
	src, found, err := store.ReadVersionSource(context.Background(), q, artifactID, version)
	if err != nil {
		t.Fatalf("read the source of version %d: %v", version, err)
	}
	if !found {
		t.Fatalf("version %d of %s has no source", version, artifactID)
	}
	return src
}

// countVersions is how many versions of artifactID q sees, with how many sources.
func countVersions(t *testing.T, q store.Queryer, artifactID string) (versions, sources int) {
	t.Helper()
	if err := q.QueryRow(context.Background(), `
		select (select count(*) from artifact_versions where artifact_id = $1),
			(select count(*) from artifact_version_sources where artifact_id = $1)
	`, artifactID).Scan(&versions, &sources); err != nil {
		t.Fatalf("count the versions of %s: %v", artifactID, err)
	}
	return versions, sources
}

// A queued version carries its source, bound to the number its insert takes, from the moment it is
// queued: a later read of the same transaction finds it beside the version before the write phase
// has written either, and the row the write phase writes is that very source.
func TestAQueuedVersionCarriesItsSourceBeforeTheWritePhase(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Captured before the batch.\n")
	held := liveTree(t, service, artifactID)

	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	named, err := service.NamedVersion(joined, artifactID, "Captured", model.Actor{Kind: "user", ID: "alice"})
	if err != nil {
		t.Fatalf("name a version: %v", err)
	}
	pending, err := latestVersion(joined, tx, artifactID)
	if err != nil {
		t.Fatalf("read the latest version in the version's transaction: %v", err)
	}
	if pending.Number != named.Version.Number || pending.source.ArtifactID != artifactID || pending.source.VersionNumber != named.Version.Number {
		t.Fatalf("the transaction reads version %d with a source of version %d of %q, want version %d of %s with its own source",
			pending.Number, pending.source.VersionNumber, pending.source.ArtifactID, named.Version.Number, artifactID)
	}
	requireWrittenSource(t, pending.source, held, pending.markdown)
	if versions, sources := countVersions(t, tx, artifactID); versions != 1 || sources != 0 {
		t.Fatalf("before the write phase the table holds %d versions and %d sources, want the fixture's one version and no source", versions, sources)
	}

	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the named version: %v", err)
	}
	stored := readStoredSource(t, service.store.Pool, artifactID, named.Version.Number)
	if stored.InsertTxID == 0 {
		t.Fatal("the stored source names no inserting transaction")
	}
	stored.InsertTxID = 0
	if !reflect.DeepEqual(stored, pending.source) {
		t.Fatalf("the stored source is %+v, want the one the transaction carried, %+v", stored, pending.source)
	}
}

// A version written at once, as the decisions step's restore writes its versions (joinAtOnce), is
// in its transaction with its source before the call returns: the transaction's next statement
// reads both rows, and the source was inserted by that transaction.
func TestAnImmediateVersionIsWrittenWithItsSource(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Restored at once.\n")
	held := liveTree(t, service, artifactID)

	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.joinAtOnce(ctx, tx)
	defer ledger.Discard()
	written, err := service.SettleVersion(joined, artifactID, DecisionStepActor)
	if err != nil {
		t.Fatalf("settle a version at once: %v", err)
	}
	if !written.Wrote {
		t.Fatal("the settle wrote no version of the seeded text")
	}
	var markdown string
	var ownTransaction bool
	if err := tx.QueryRow(ctx, `
		select v.markdown, s.insert_txid = pg_current_xact_id()
		from artifact_versions v join artifact_version_sources s using (artifact_id)
		where v.artifact_id = $1 and v.number = $2 and s.version_number = v.number
	`, artifactID, written.Version.Number).Scan(&markdown, &ownTransaction); err != nil {
		t.Fatalf("read version %d and its source in the version's transaction: %v", written.Version.Number, err)
	}
	if !ownTransaction {
		t.Fatal("the source was inserted by another transaction than its version's")
	}
	requireWrittenSource(t, readStoredSource(t, tx, artifactID, written.Version.Number), held, markdown)
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the version: %v", err)
	}
}

// A source the database refuses takes its version with it, queued or written at once: the
// version's transaction fails and leaves no version behind.
func TestAVersionWhoseSourceIsRefusedIsNotWritten(t *testing.T) {
	t.Parallel()
	for _, mode := range []struct {
		name  string
		write func(ctx context.Context, service *Service, tx pgx.Tx, artifactID string) error
	}{
		{"queued", func(ctx context.Context, service *Service, tx pgx.Tx, artifactID string) error {
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			if _, err := service.NamedVersion(joined, artifactID, "Refused", model.Actor{Kind: "user", ID: "alice"}); err != nil {
				return err
			}
			return ledger.Commit(ctx)
		}},
		{"at once", func(ctx context.Context, service *Service, tx pgx.Tx, artifactID string) error {
			joined, ledger := service.joinAtOnce(ctx, tx)
			defer ledger.Discard()
			if _, err := service.SettleVersion(joined, artifactID, DecisionStepActor); err != nil {
				return err
			}
			return ledger.Commit(ctx)
		}},
	} {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "Refused with its source.\n")
			ctx := context.Background()
			if _, err := service.store.Pool.Exec(ctx, `
				create function refuse_version_source() returns trigger language plpgsql
					as $$ begin raise exception 'the test refuses every version source'; end $$;
				create trigger refuse_version_source before insert on artifact_version_sources
					for each row execute function refuse_version_source();
			`); err != nil {
				t.Fatalf("install the refusal: %v", err)
			}
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			err = mode.write(ctx, service, tx, artifactID)
			_ = tx.Rollback(ctx)
			if err == nil {
				t.Fatal("the version's transaction committed past its refused source")
			}
			if versions, sources := countVersions(t, service.store.Pool, artifactID); versions != 1 || sources != 0 {
				t.Fatalf("after the refusal (%v) the table holds %d versions and %d sources, want the fixture's one version alone", err, versions, sources)
			}
		})
	}
}

// Each version write logs one capture timing line once its source's insert has run, queued or
// written at once: the version's artifact and number with the microseconds its source took to
// prepare and to insert, and no other field, so no document text. A settle that writes no version
// logs none, and neither does a version whose source the database refuses.
//
// Control: logging the line where the version is queued, before its source's insert has run, logs
// one for the refused source; a line that also names the version's Markdown holds a field beyond
// those four.
func TestEachVersionWriteLogsOneCaptureTimingLine(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelInfo)
	service, artifactID := newTestServiceTo(t, logger)
	service.settle = time.Hour
	const words = "Timed capture wording"
	seedServiceText(t, service, artifactID, words+".\n")
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}

	commit := func(atOnce bool, write func(joined context.Context) error) error {
		tx, err := service.store.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		var joined context.Context
		var ledger *Ledger
		if atOnce {
			joined, ledger = service.joinAtOnce(ctx, tx)
		} else {
			joined, ledger = service.Join(ctx, tx)
		}
		defer ledger.Discard()
		if err := write(joined); err != nil {
			return err
		}
		return ledger.Commit(ctx)
	}
	requireLines := func(what string, from int, versions ...int) {
		t.Helper()
		lines := captureTimingLines(logs.String()[from:])
		if len(lines) != len(versions) {
			t.Fatalf("%s logged %d capture timing lines, want %d:\n%s", what, len(lines), len(versions), strings.Join(lines, ""))
		}
		for index, line := range lines {
			fields := logFields(line)
			keys := make([]string, 0, len(fields))
			for key := range fields {
				keys = append(keys, key)
			}
			slices.Sort(keys)
			if want := []string{"artifact_id", "insert_us", "level", "msg", "prepare_us", "time", "version"}; !slices.Equal(keys, want) || strings.Contains(line, words) {
				t.Fatalf("%s logged %q; want the fields %v alone and no document text", what, line, want)
			}
			if fields["artifact_id"] != artifactID || fields["version"] != strconv.Itoa(versions[index]) {
				t.Fatalf("%s logged %q; want version %d of %s", what, line, versions[index], artifactID)
			}
			for _, key := range []string{"prepare_us", "insert_us"} {
				if micros, err := strconv.ParseInt(fields[key], 10, 64); err != nil || micros < 0 {
					t.Fatalf("%s logged %s=%q; want a whole number of microseconds", what, key, fields[key])
				}
			}
		}
	}

	mark := logs.Len()
	var settled VersionResult
	if err := commit(true, func(joined context.Context) (err error) {
		settled, err = service.SettleVersion(joined, artifactID, DecisionStepActor)
		return err
	}); err != nil || !settled.Wrote {
		t.Fatalf("settle a version at once: wrote %t, %v; want a version written", settled.Wrote, err)
	}
	requireLines("a version written at once", mark, settled.Version.Number)

	mark = logs.Len()
	var again VersionResult
	if err := commit(true, func(joined context.Context) (err error) {
		again, err = service.SettleVersion(joined, artifactID, DecisionStepActor)
		return err
	}); err != nil || again.Wrote {
		t.Fatalf("settle the unchanged document again: wrote %t, %v; want no version", again.Wrote, err)
	}
	requireLines("a settle that wrote no version", mark)

	mark = logs.Len()
	var named VersionResult
	if err := commit(false, func(joined context.Context) (err error) {
		named, err = service.NamedVersion(joined, artifactID, "Timed", alice)
		return err
	}); err != nil {
		t.Fatalf("name a version: %v", err)
	}
	requireLines("a queued version", mark, named.Version.Number)

	if _, err := service.store.Pool.Exec(ctx, `
		create function refuse_version_source() returns trigger language plpgsql
			as $$ begin raise exception 'the test refuses every version source'; end $$;
		create trigger refuse_version_source before insert on artifact_version_sources
			for each row execute function refuse_version_source();
	`); err != nil {
		t.Fatalf("install the refusal: %v", err)
	}
	mark = logs.Len()
	if err := commit(false, func(joined context.Context) error {
		_, err := service.NamedVersion(joined, artifactID, "Refused", alice)
		return err
	}); err == nil {
		t.Fatal("a version whose source the database refuses committed")
	}
	requireLines("a version whose source was refused", mark)
}

// captureTimingLines is the lines of logged that carry the capture timing line's message.
func captureTimingLines(logged string) []string {
	var lines []string
	for line := range strings.Lines(logged) {
		if strings.Contains(line, `msg="`+captureTimingMessage+`"`) {
			lines = append(lines, line)
		}
	}
	return lines
}

var logField = regexp.MustCompile(`(\w+)=("(?:[^"\\]|\\.)*"|\S*)`)

// logFields is the fields of one line of a text handler, each value unquoted.
func logFields(line string) map[string]string {
	fields := map[string]string{}
	for _, match := range logField.FindAllStringSubmatch(line, -1) {
		value := match[2]
		if unquoted, err := strconv.Unquote(value); err == nil {
			value = unquoted
		}
		fields[match[1]] = value
	}
	return fields
}

// A version its caller queues itself (QueueVersion) takes the input its transaction's whole-text
// write of the document selected for exactly the Markdown it stores, once. A version with no such
// input is refused before it takes a number, and nothing else stands in for it: not the tree a
// live write of the same transaction left, not an input another write already used, and not one a
// later write that failed was to replace.
func TestAQueuedWholeTextVersionTakesOnlyItsOwnWritesInput(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	for _, row := range []struct {
		name string
		// write runs the transaction's writes and answers the Markdown the refused version would
		// store, after any version the write itself queued.
		write func(t *testing.T, ctx context.Context, service *Service, ledger *Ledger, artifactID string) string
	}{
		{"no whole-text write", func(t *testing.T, ctx context.Context, service *Service, ledger *Ledger, artifactID string) string {
			return "# First\n"
		}},
		{"a live write's tree", func(t *testing.T, ctx context.Context, service *Service, ledger *Ledger, artifactID string) string {
			if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "Edited live."}}, alice, nil); err != nil {
				t.Fatalf("edit the document: %v", err)
			}
			rendered := ledger.writtenRendering(artifactID)
			if rendered.tree == nil {
				t.Fatal("the live write left the transaction no tree")
			}
			return rendered.markdown
		}},
		{"an input its version already took", func(t *testing.T, ctx context.Context, service *Service, ledger *Ledger, artifactID string) string {
			stored, err := service.ReplaceText(ctx, artifactID, "Uploaded once.\n", alice, nil)
			if err != nil {
				t.Fatalf("upload: %v", err)
			}
			if _, err := ledger.QueueVersion(ctx, artifactID, stored, []model.Actor{alice}, nil); err != nil {
				t.Fatalf("queue the upload's version: %v", err)
			}
			return stored
		}},
		{"an input a failed write dropped", func(t *testing.T, ctx context.Context, service *Service, ledger *Ledger, artifactID string) string {
			stored, err := service.ReplaceText(ctx, artifactID, "Uploaded first.\n", alice, nil)
			if err != nil {
				t.Fatalf("upload: %v", err)
			}
			if _, err := service.ReplaceText(ctx, artifactID, "Uploaded second.\n", alice, &model.EditPrecondition{Document: "sha256:not-this-document"}); err == nil {
				t.Fatal("the upload over another document's token was taken")
			}
			return stored
		}},
		{"an input of other Markdown", func(t *testing.T, ctx context.Context, service *Service, ledger *Ledger, artifactID string) string {
			if _, err := service.ReplaceText(ctx, artifactID, "Uploaded.\n", alice, nil); err != nil {
				t.Fatalf("upload: %v", err)
			}
			return "Uploaded, then told otherwise.\n"
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "Seeded.\n")
			ctx := context.Background()
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			markdown := row.write(t, joined, service, ledger, artifactID)
			before, _, err := ledger.NextVersion(ctx, artifactID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ledger.QueueVersion(ctx, artifactID, markdown, []model.Actor{alice}, nil); !errors.Is(err, errMissingVersionSource) {
				t.Fatalf("the version with no input of its own answered %v, want errMissingVersionSource", err)
			}
			if after, _, err := ledger.NextVersion(ctx, artifactID); err != nil || after != before+1 {
				t.Fatalf("the refused version took a number: the next one is %d (%v), want %d", after, err, before+1)
			}
		})
	}
}

// A settlement's version records the tree the settlement versioned, its own copy of the document
// after its stamp and repairs, even where nothing it did reached the room: its repair of a peer's
// forged answer, which a peer had already taken off the room, and its stamp of block ids another
// writer had already given. Neither minted an update or an id the version could be traced from.
func TestASettlementsVersionRecordsTheTreeItVersioned(t *testing.T) {
	t.Parallel()
	t.Run("a repair the room already holds", func(t *testing.T) {
		t.Parallel()
		service, artifactID := newTestService(t)
		service.settle = stagedAhead
		seedServiceText(t, service, artifactID, ":::ask{#ask-block urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Monday.\n- No: Later.\n:::\n\nContext before.\n")
		service.settleRoom(artifactID, 0)
		editAsPeer(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
			pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
				if node.ID() == "ask-block" {
					node.Attrs.Block["state"], node.Attrs.Block["answered_by"] = "answered", "mallory"
					return false
				}
				return true
			})
			return replaceRun("Context before.", "Context after.")(tree)
		})
		versionsBefore := latestVersionNumber(t, service, artifactID)
		var release func()
		service.afterSettleReconcile = func(room string) {
			if room != artifactID || release != nil {
				return
			}
			release = holdPeerEdit(t, service, artifactID, &service.afterCreditUpdate, func(tree *pmdoc.Node) *pmdoc.Node {
				pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
					if node.ID() == "ask-block" {
						withoutStoredAskAttributes(node)
						return false
					}
					return true
				})
				return tree
			})
		}
		settleCurrentGeneration(t, service, artifactID)
		if release == nil {
			t.Fatal("settlement never reached the window between its reconciliation and its repair")
		}
		release()
		service.afterSettleReconcile = nil
		requireNoSuppressedSlots(t, service, artifactID, "after the repair")
		requireSettledSource(t, service, artifactID, versionsBefore+1)
	})
	t.Run("a stamp that minted nothing", func(t *testing.T) {
		t.Parallel()
		service, artifactID := newTestService(t)
		service.settle = stagedAhead
		seedServiceText(t, service, artifactID, "before\n\n:::callout{#note kind=\"note\" title=\"\"}\nNoted.\n:::\n")
		settleCurrentGeneration(t, service, artifactID)
		editLiveTree(t, service, artifactID, appendUnidentifiedBlocks(t, "added"))
		editLiveTree(t, service, artifactID, appendBlockWithCraftedID(t, ":::callout{kind=\"note\" title=\"\"}\nCopied.\n:::\n", "note"))
		versionsBefore := latestVersionNumber(t, service, artifactID)
		var release func()
		service.afterSettleRead = func(room string) {
			if room != artifactID || release != nil {
				return
			}
			release = holdPeerEdit(t, service, artifactID, &service.afterCreditUpdate, func(tree *pmdoc.Node) *pmdoc.Node {
				pmdoc.EnsureBlockIDs(tree)
				return tree
			})
		}
		settleCurrentGeneration(t, service, artifactID)
		if release == nil {
			t.Fatal("settlement never reached the window between its read and its stamp")
		}
		release()
		service.afterSettleRead = nil
		requireNoSuppressedSlots(t, service, artifactID, "after the stamp")
		requireSettledSource(t, service, artifactID, versionsBefore+1)
	})
}

// requireSettledSource requires the settlement to have written version number of artifactID as
// the document's latest, with the room's tree, which is what the settlement versioned, as its
// source.
func requireSettledSource(t *testing.T, service *Service, artifactID string, number int) {
	t.Helper()
	if latest := latestVersionNumber(t, service, artifactID); latest != number {
		t.Fatalf("latest version = %d, want the settlement's %d", latest, number)
	}
	var markdown string
	if err := service.store.Pool.QueryRow(context.Background(),
		`select markdown from artifact_versions where artifact_id = $1 and number = $2`, artifactID, number).Scan(&markdown); err != nil {
		t.Fatalf("read version %d: %v", number, err)
	}
	requireWrittenSource(t, readStoredSource(t, service.store.Pool, artifactID, number), liveTree(t, service, artifactID), markdown)
}
