package docs

import (
	"context"
	"crypto/sha256"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// producerAgent is the session the producer tests' native writes are made as.
var producerAgent = model.Actor{Kind: "session", ID: "session-0123456789abcdef"}

// requireProducer reads version number of artifactID through q (ReadStoredVersion) and fails t
// unless this build's writer left it as it writes every version of a tree it rendered: stamped
// with this build's renderer, and with a producer row naming that renderer, entry and the
// SHA-256 of the Markdown the version stores. It answers what it read.
func requireProducer(t *testing.T, q store.Queryer, what, artifactID string, number int, entry Entry) StoredVersion {
	t.Helper()
	stored, err := ReadStoredVersion(context.Background(), q, artifactID, number)
	if err != nil {
		t.Fatalf("%s: read version %d: %v", what, number, err)
	}
	if stored.Markdown == nil {
		t.Fatalf("%s: version %d stores no Markdown", what, number)
	}
	want := ProducerProfile{Renderer: pmdoc.RendererVersion, Entry: entry, MarkdownSHA256: sha256.Sum256([]byte(*stored.Markdown))}
	if stored.Producer == nil || *stored.Producer != want {
		t.Fatalf("%s: version %d has the producer %+v, want %+v", what, number, stored.Producer, want)
	}
	if stored.Renderer == nil || *stored.Renderer != pmdoc.RendererVersion {
		t.Fatalf("%s: version %d is stamped with renderer %v, want this build's %d", what, number, stored.Renderer, pmdoc.RendererVersion)
	}
	return stored
}

// insertEditAndSnapshot inserts a paragraph at the end of artifactID as producerAgent and takes
// the version of the edit, in the transaction ctx joins (SnapshotVersion, which writes through
// writeVersionTx), and answers that version.
func insertEditAndSnapshot(t *testing.T, ctx context.Context, service *Service, artifactID, paragraph string) VersionResult {
	t.Helper()
	if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: paragraph}}, producerAgent, nil); err != nil {
		t.Fatalf("insert %q: %v", paragraph, err)
	}
	snapshot, err := service.SnapshotVersion(ctx, artifactID, producerAgent)
	if err != nil || !snapshot.Wrote {
		t.Fatalf("take the version of the edit (wrote %v): %v", snapshot.Wrote, err)
	}
	return snapshot
}

// Both writers of a version leave its producer row: the version write a document operation makes
// (writeVersionTx, through an edit's snapshot), which records native entry, and the version a
// caller queues itself (Ledger.QueueVersion, through an upload), which records upload entry.
func TestProducerProfileBothCallers(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Seeded.\n")
	var snapshot VersionResult
	if err := joinedWrite(service, func(ctx context.Context) error {
		snapshot = insertEditAndSnapshot(t, ctx, service, artifactID, "Edited.")
		return nil
	}); err != nil {
		t.Fatalf("commit the edit: %v", err)
	}
	requireProducer(t, service.store.Pool, "the edit's version (writeVersionTx)", artifactID, snapshot.Version.Number, EntryNative)

	var upload WrittenText
	if err := joinedWrite(service, func(ctx context.Context) (err error) {
		upload, err = WriteDocumentText(ctx, service, artifactID, "Uploaded.\n", model.Actor{Kind: "user", ID: "alice"}, nil, false, nil)
		return err
	}); err != nil {
		t.Fatalf("upload: %v", err)
	}
	requireProducer(t, service.store.Pool, "the upload's version (Ledger.QueueVersion)", artifactID, upload.Version.Number, EntryUpload)
}

// In a transaction whose writes are queued, a version's producer is in the version as the ledger
// records it (latestVersion) before the write phase has run, for both writers, while the table
// holds no row of it yet; the write phase writes both rows.
func TestProducerProfileQueuedBeforeBatch(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Seeded.\n")
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	joined, ledger := service.Join(ctx, tx)
	testcleanup.Add(t, ledger.Discard)

	requireQueued := func(what string, number int, entry Entry) {
		t.Helper()
		latest, err := latestVersion(joined, tx, artifactID)
		if err != nil {
			t.Fatalf("%s: read the latest version: %v", what, err)
		}
		want := ProducerProfile{Renderer: pmdoc.RendererVersion, Entry: entry, MarkdownSHA256: sha256.Sum256([]byte(latest.markdown))}
		if latest.Number != number || latest.producer != want {
			t.Fatalf("%s: the latest version is %d with the producer %+v, want %d with %+v", what, latest.Number, latest.producer, number, want)
		}
		var rows int
		if err := tx.QueryRow(ctx, `select count(*) from artifact_version_producer_profiles where artifact_id = $1 and version = $2`, artifactID, number).Scan(&rows); err != nil {
			t.Fatalf("%s: count the producer rows: %v", what, err)
		}
		if rows != 0 {
			t.Fatalf("%s: the table holds %d producer rows of version %d before the write phase, want none: the ledger answered for it", what, rows, number)
		}
	}
	snapshot := insertEditAndSnapshot(t, joined, service, artifactID, "Edited.")
	requireQueued("the edit's version (writeVersionTx)", snapshot.Version.Number, EntryNative)
	upload, err := WriteDocumentText(joined, service, artifactID, "Uploaded.\n", model.Actor{Kind: "user", ID: "alice"}, nil, false, nil)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	requireQueued("the upload's version (Ledger.QueueVersion)", upload.Version.Number, EntryUpload)
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	requireProducer(t, service.store.Pool, "the edit's version once written", artifactID, snapshot.Version.Number, EntryNative)
	requireProducer(t, service.store.Pool, "the upload's version once written", artifactID, upload.Version.Number, EntryUpload)
}

// A ledger that runs its writes at once (joinAtOnce), the decisions step's restore's, writes a
// version and its producer row in one statement, so a later statement of the same transaction,
// before any commit, reads both: the restore's own version write (issueRestore.writeVersion)
// records decision_restore entry, and the latest version read through that ledger carries it.
func TestProducerProfileJoinAtOnceIsImmediate(t *testing.T) {
	t.Parallel()
	issue := newRestoreIssue(t, "# Spec\n\nThe spec's own text.\n")
	ctx := context.Background()
	tx, err := issue.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	joined, ledger := issue.service.joinAtOnce(ctx, tx)
	testcleanup.Add(t, ledger.Discard)
	if _, err := issue.service.ApplyOps(joined, issue.spec, []model.EditOp{{Op: "insert", After: "end", Markdown: "Restored."}}, producerAgent, nil); err != nil {
		t.Fatalf("edit the spec: %v", err)
	}
	restore := &issueRestore{service: issue.service, tx: tx, issue: issue.key, spec: issueDocument{id: issue.spec, name: "spec.md"}}
	var number int
	if _, err := restore.writeVersion(joined, restore.spec, &number, false); err != nil {
		t.Fatalf("the restore's version write: %v", err)
	}
	if number == 0 {
		t.Fatal("the restore's version write wrote no version of the edited spec")
	}
	stored := requireProducer(t, tx, "the restore's version, in its own transaction", issue.spec, number, EntryDecisionRestore)
	latest, err := latestVersion(joined, tx, issue.spec)
	if err != nil {
		t.Fatalf("read the latest version through the restore's ledger: %v", err)
	}
	if latest.Number != number || latest.producer != *stored.Producer {
		t.Fatalf("the latest version through the restore's ledger is %d with the producer %+v, want %d with %+v", latest.Number, latest.producer, number, *stored.Producer)
	}
}

// Once committed, a version's producer is read from the table by a transaction no ledger holds
// (latestVersion) and by ReadStoredVersion, with the entry of the path that wrote it: a named
// version is native, a settlement's is settlement and a rebuild from supplied markdown's is
// rebuild.
func TestProducerProfileDurableAfterCommit(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		entry Entry
		write func(t *testing.T) (*Service, string, int)
	}{
		{"a named version", EntryNative, func(t *testing.T) (*Service, string, int) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "Seeded.\n")
			var named VersionResult
			if err := joinedWrite(service, func(ctx context.Context) (err error) {
				named, err = service.NamedVersion(ctx, artifactID, "Named", producerAgent)
				return err
			}); err != nil {
				t.Fatalf("name a version: %v", err)
			}
			return service, artifactID, named.Version.Number
		}},
		{"a settlement's version", EntrySettlement, func(t *testing.T) (*Service, string, int) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "Seeded.\n")
			settleCurrentGeneration(t, service, artifactID)
			return service, artifactID, latestVersionNumber(t, service, artifactID)
		}},
		{"a rebuild's version from supplied markdown", EntryRebuild, func(t *testing.T) (*Service, string, int) {
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "before\n")
			service := New(Deps{Store: database, Persistence: &rebuildCaptureStore{VersionedStore: NewPgVersioned(database), invalid: true}})
			testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
			markdown := "rebuilt\n"
			_, written, err := rebuildDocument(t, service, artifactID, &markdown)
			if err != nil || !written.Wrote {
				t.Fatalf("rebuild from supplied markdown (wrote %v): %v", written.Wrote, err)
			}
			return service, artifactID, written.Version.Number
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID, number := test.write(t)
			stored := requireProducer(t, service.store.Pool, test.name, artifactID, number, test.entry)
			ctx := context.Background()
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(ctx)
			latest, err := latestVersion(ctx, tx, artifactID)
			if err != nil {
				t.Fatalf("read the latest version: %v", err)
			}
			if latest.Number != number || latest.producer != *stored.Producer {
				t.Fatalf("the latest version reads %d with the producer %+v, want %d with %+v", latest.Number, latest.producer, number, *stored.Producer)
			}
		})
	}
}

// A tree no document token encodes still has the writer that rendered it: its stamp names this
// build's renderer with no token, so a stored text read never serves the version as the
// document's own (storedText), and the version's producer row records that renderer.
func TestProducerProfileTokenFailureKeepsRenderer(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	tree, err := pmdoc.Parse("Kept.\n")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	tree.Children = append(tree.Children, &pmdoc.Node{
		Type:     "paragraph",
		Attrs:    unencodableTokenAttrs(t),
		Children: []*pmdoc.Node{{Type: "text", Text: "No token encodes this."}},
	})
	if _, err := nodeToken(tree); err == nil {
		t.Fatal("the tree holding a channel has a document token")
	}
	stamp := renderStampOf(nil, artifactID, tree)
	if stamp.Token != nil || stamp.Renderer == nil || *stamp.Renderer != pmdoc.RendererVersion {
		t.Fatalf("the stamp of the tree no token encodes is token %v, renderer %v; want no token and this build's renderer %d", stamp.Token, stamp.Renderer, pmdoc.RendererVersion)
	}
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	version, err := queueVersionInsert(ctx, tx, artifactID, "Kept.\n\nNo token encodes this.\n", []model.Actor{producerAgent}, false, nil, nil, stamp, producerOf(stamp, EntryNative))
	if err != nil {
		t.Fatalf("write the version: %v", err)
	}
	requireProducer(t, tx, "the version of the tree no token encodes", artifactID, version.Number, EntryNative)
	var token *string
	if err := tx.QueryRow(ctx, `select document_token from artifact_versions where artifact_id = $1 and number = $2`, artifactID, version.Number).Scan(&token); err != nil {
		t.Fatalf("read the version's token: %v", err)
	}
	if token != nil {
		t.Fatalf("the version stores the token %q, want none", *token)
	}
}

// A named upload of the text the document already holds changes nothing and appends no update,
// and still writes a version: that version records the renderer that rendered the tree the upload
// accepted, with upload entry, and no token, since the tree it accepted is not the live tree a
// token would name.
func TestProducerProfileNamedUnchangedUpload(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Kept as it is.\n")
	ctx := context.Background()
	text, err := service.Text(ctx, artifactID)
	if err != nil {
		t.Fatalf("read the document: %v", err)
	}
	updates := func() int {
		t.Helper()
		var count int
		if err := service.store.Pool.QueryRow(ctx, `select count(*) from doc_updates where artifact_id = $1`, artifactID).Scan(&count); err != nil {
			t.Fatalf("count the document's updates: %v", err)
		}
		return count
	}
	before := updates()
	summary := "Named with no change"
	var written WrittenText
	if err := joinedWrite(service, func(ctx context.Context) (err error) {
		written, err = WriteDocumentText(ctx, service, artifactID, text, model.Actor{Kind: "user", ID: "alice"}, &summary, false, nil)
		return err
	}); err != nil {
		t.Fatalf("the named upload of the document's own text: %v", err)
	}
	if after := updates(); after != before || !written.Version.Named || written.Markdown != text {
		t.Fatalf("the upload appended %d updates, wrote named=%v holding %q; want no update and a named version of %q", after-before, written.Version.Named, written.Markdown, text)
	}
	requireProducer(t, service.store.Pool, "the named unchanged upload's version", artifactID, written.Version.Number, EntryUpload)
	var token *string
	if err := service.store.Pool.QueryRow(ctx, `select document_token from artifact_versions where artifact_id = $1 and number = $2`, artifactID, written.Version.Number).Scan(&token); err != nil {
		t.Fatalf("read the version's token: %v", err)
	}
	if token != nil {
		t.Fatalf("the unchanged upload's version stores the token %q, want none", *token)
	}
}

// producerRows is a test document whose versions a test writes row by row: an artifact of issue
// DOC-1 created as kind, whose versions take the next number at each write.
type producerRows struct {
	t          *testing.T
	database   *store.Store
	artifactID string
	next       int
}

func newProducerRows(t *testing.T, kind string) *producerRows {
	t.Helper()
	database := storetest.Open(t)
	rows := &producerRows{t: t, database: database, next: 1}
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('DOC', 'Documents', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('DOC-1', 'DOC', 1, 'Document', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("create the issue: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('DOC-1', 'DOC', 'plan-md', 'plan.md', $1, false, '{"kind":"user","id":"alice"}')
		returning id::text
	`, kind).Scan(&rows.artifactID); err != nil {
		t.Fatalf("create the document: %v", err)
	}
	return rows
}

// version inserts the next version, with these columns as given (nil for null), and answers its
// number.
func (r *producerRows) version(markdown *string, content []byte, sha *string, renderer *int) int {
	r.t.Helper()
	number := r.next
	r.next++
	if _, err := r.database.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown, content, sha256, renderer_version, authors)
		values ($1, $2, $3, $4, $5, $6, '[]')
	`, r.artifactID, number, markdown, content, sha, renderer); err != nil {
		r.t.Fatalf("insert version %d: %v", number, err)
	}
	return number
}

// producer writes version number's producer row: renderer, entry and the SHA-256 of digested.
func (r *producerRows) producer(number, renderer int, entry Entry, digested string) {
	r.t.Helper()
	sum := sha256.Sum256([]byte(digested))
	if _, err := r.database.Pool.Exec(context.Background(), `
		insert into artifact_version_producer_profiles (artifact_id, version, renderer, entry, markdown_sha256)
		values ($1, $2, $3, $4, $5)
	`, r.artifactID, number, renderer, entry, sum[:]); err != nil {
		r.t.Fatalf("insert the producer row of version %d: %v", number, err)
	}
}

// modeOf is how version number reads its leading U+FEFF (StoredProducerProfile), with what
// ReadStoredVersion read of it.
func (r *producerRows) modeOf(number int) (pmdoc.LeadingMarkMode, StoredVersion) {
	r.t.Helper()
	stored, err := ReadStoredVersion(context.Background(), r.database.Pool, r.artifactID, number)
	if err != nil {
		r.t.Fatalf("read version %d: %v", number, err)
	}
	return StoredProducerProfile(stored), stored
}

// markModeName names mode for a failure message: pmdoc.LeadingMarkMode has no text form.
func markModeName(mode pmdoc.LeadingMarkMode) string {
	if mode == pmdoc.KeepLeadingMark {
		return "KeepLeadingMark"
	}
	return "DropLeadingMark"
}

// Each version is classified by its own columns, not by what its artifact is now: the file
// versions of a role document an upload converted from a file (api's storeArtifact), one inline
// and one whose bytes the file store holds, drop the mark however they are stamped, as a typeless
// row does; empty Markdown is Markdown. A version a release that writes no producer row stored at
// renderer 9 keeps the mark, and one it stored at renderer 10 drops it, where a leading character
// reference, the spelling renderer 10 writes, stays a content U+FEFF. A valid producer row decides
// over the stamp: a renderer-9 producer keeps the mark for each entry that stores the writer's
// own rendering of a tree, and drops it for an upload, and a renderer-10 producer drops it.
func TestStoredProducerProfileClassifiesRowsByTheirColumns(t *testing.T) {
	t.Parallel()
	rows := newProducerRows(t, "file")
	nine, ten := 9, 10
	text := func(markdown string) *string { return &markdown }
	inlineSHA, storedSHA := "a1b2c3", "d4e5f6"
	inline := rows.version(nil, []byte("\ufeffinline file bytes"), &inlineSHA, &nine)
	fileStore := rows.version(nil, nil, &storedSHA, &nine)
	if _, err := rows.database.Pool.Exec(context.Background(), `update artifacts set kind = 'doc' where id = $1`, rows.artifactID); err != nil {
		t.Fatalf("convert the file to a document: %v", err)
	}
	typeless := rows.version(nil, nil, nil, &nine)
	empty := rows.version(text(""), nil, nil, &nine)
	stampedNine := rows.version(text("\ufeffA paragraph renderer 9 wrote.\n"), nil, nil, &nine)
	reference := "&#xFEFF;A paragraph renderer 10 wrote.\n"
	stampedTen := rows.version(&reference, nil, nil, &ten)
	unstamped := rows.version(text("\ufeffA paragraph no build stamped.\n"), nil, nil, nil)
	entries := map[Entry]int{}
	for _, entry := range Entries {
		markdown := "\ufeffA tree a renderer-9 writer rendered, by " + string(entry) + ".\n"
		entries[entry] = rows.version(&markdown, nil, nil, &ten)
		rows.producer(entries[entry], 9, entry, markdown)
	}
	tenProducer := "\ufeffA tree a renderer-10 writer rendered.\n"
	producedByTen := rows.version(&tenProducer, nil, nil, &nine)
	rows.producer(producedByTen, 10, EntryNative, tenProducer)

	for _, test := range []struct {
		name    string
		version int
		want    pmdoc.LeadingMarkMode
	}{
		{"an inline file version", inline, pmdoc.DropLeadingMark},
		{"a file version the file store holds", fileStore, pmdoc.DropLeadingMark},
		{"a typeless row", typeless, pmdoc.DropLeadingMark},
		{"empty Markdown stamped 9", empty, pmdoc.KeepLeadingMark},
		{"Markdown stamped 9 with no producer", stampedNine, pmdoc.KeepLeadingMark},
		{"Markdown stamped 10 with no producer", stampedTen, pmdoc.DropLeadingMark},
		{"Markdown no build stamped", unstamped, pmdoc.DropLeadingMark},
		{"a native renderer-9 producer", entries[EntryNative], pmdoc.KeepLeadingMark},
		{"a rebuild's renderer-9 producer", entries[EntryRebuild], pmdoc.KeepLeadingMark},
		{"a settlement's renderer-9 producer", entries[EntrySettlement], pmdoc.KeepLeadingMark},
		{"the decisions step's restore's renderer-9 producer", entries[EntryDecisionRestore], pmdoc.KeepLeadingMark},
		{"an upload's renderer-9 producer", entries[EntryUpload], pmdoc.DropLeadingMark},
		{"a native renderer-10 producer of a version stamped 9", producedByTen, pmdoc.DropLeadingMark},
	} {
		if got, stored := rows.modeOf(test.version); got != test.want {
			t.Errorf("%s (version %d, %+v): StoredProducerProfile = %s, want %s", test.name, test.version, stored, markModeName(got), markModeName(test.want))
		}
	}

	_, file := rows.modeOf(inline)
	if file.Markdown != nil || string(file.Content) != "\ufeffinline file bytes" || file.SHA256 == nil || *file.SHA256 != inlineSHA {
		t.Errorf("the inline file version reads %+v, want its content and sha256 and no Markdown", file)
	}
	_, stored := rows.modeOf(fileStore)
	if stored.Markdown != nil || stored.Content != nil || stored.SHA256 == nil || *stored.SHA256 != storedSHA {
		t.Errorf("the file-store version reads %+v, want its sha256 alone", stored)
	}
	read, err := pmdoc.Parse(reference)
	if err != nil {
		t.Fatalf("parse %q: %v", reference, err)
	}
	if len(read.Children) != 1 || !strings.HasPrefix(pmdoc.TextContent(read.Children[0]), "\ufeffA paragraph") {
		t.Errorf("%q dropping its leading mark reads %q, want the character reference as a content U+FEFF", reference, pmdoc.TextContent(read.Children[0]))
	}
}

// A producer row whose digest is not the SHA-256 of the bytes the version stores now is no
// producer of them: the version reads by its renderer_version, as a version with no producer row
// does. A native renderer-9 producer keeps the mark of the bytes it digested and, once those bytes
// change, the version stamped 10 drops it; an upload's producer whose digest names other bytes
// leaves a version stamped 9 keeping it.
func TestStoredProducerProfileDigestMismatch(t *testing.T) {
	t.Parallel()
	rows := newProducerRows(t, "doc")
	nine, ten := 9, 10
	written := "\ufeffA tree a renderer-9 writer rendered.\n"
	native := rows.version(&written, nil, nil, &ten)
	rows.producer(native, 9, EntryNative, written)
	if got, stored := rows.modeOf(native); got != pmdoc.KeepLeadingMark {
		t.Fatalf("the version its producer digested (%+v) reads %s, want KeepLeadingMark", stored, markModeName(got))
	}
	if _, err := rows.database.Pool.Exec(context.Background(), `
		update artifact_versions set markdown = $3 where artifact_id = $1 and number = $2
	`, rows.artifactID, native, "\ufeffBytes the producer never digested.\n"); err != nil {
		t.Fatalf("change the version's bytes: %v", err)
	}
	if got, stored := rows.modeOf(native); got != pmdoc.DropLeadingMark {
		t.Errorf("the version stamped 10 whose bytes its producer did not digest (%+v) reads %s, want DropLeadingMark", stored, markModeName(got))
	}

	kept := "\ufeffA paragraph renderer 9 wrote.\n"
	stampedNine := rows.version(&kept, nil, nil, &nine)
	rows.producer(stampedNine, 9, EntryUpload, "other bytes")
	if got, stored := rows.modeOf(stampedNine); got != pmdoc.KeepLeadingMark {
		t.Errorf("the version stamped 9 whose upload producer digested other bytes (%+v) reads %s, want KeepLeadingMark", stored, markModeName(got))
	}
}
