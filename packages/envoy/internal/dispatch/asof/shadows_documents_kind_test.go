package asof_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// A role-named Markdown upload makes an issue's file or image at the slug of a role document
// (plan-md, verification-md) that document: one statement sets the row's kind and role, and the
// same transaction writes a version that stores the Markdown, while the file's versions keep their
// rows (api's storeArtifact). These tests write those rows and events as the writers leave them,
// and read the artifacts shadow's kind and role at cuts around the conversion, and which kinds no
// record at a cut gives (asof.ArtifactKindsNotGivenStatement).

// storedVersion is one artifact_versions row as a writer leaves it: markdown for a document's
// version; content, mime, size and sha256 for a file's version whose row holds its bytes; mime,
// size and sha256 alone where the file store holds them (api's queueFileVersion, files'
// backfill); and none of markdown, content and sha256 for a row that records nothing of what it
// stored.
type storedVersion struct {
	markdown *string
	content  []byte
	mime     *string
	sha256   *string
	size     *int
	at       time.Time
}

// markdownVersion is a document's version that stores markdown.
func markdownVersion(markdown string, at time.Time) storedVersion {
	return storedVersion{markdown: &markdown, at: at}
}

// byteVersion is a file's or an image's version of bytes under mime. inStore says the file store
// holds the bytes and the row their hash alone; else the row holds them with their hash.
func byteVersion(mime string, bytes []byte, inStore bool, at time.Time) storedVersion {
	sum := sha256.Sum256(bytes)
	hash := hex.EncodeToString(sum[:])
	size := len(bytes)
	version := storedVersion{mime: &mime, sha256: &hash, size: &size, at: at}
	if !inStore {
		version.content = bytes
	}
	return version
}

// unhashedVersion is a file's version whose row holds its bytes and no hash, as a version stored
// before versions recorded one.
func unhashedVersion(mime string, bytes []byte, at time.Time) storedVersion {
	size := len(bytes)
	return storedVersion{content: bytes, mime: &mime, size: &size, at: at}
}

// recordsNothing is a version whose row holds no markdown, no bytes and no hash.
func recordsNothing(at time.Time) storedVersion {
	return storedVersion{at: at}
}

// storeVersion inserts version number of artifactID.
func (w world) storeVersion(artifactID string, number int, version storedVersion) {
	w.t.Helper()
	w.exec(`
		insert into artifact_versions (artifact_id, number, markdown, content, mime, size, sha256, authors, created_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9)
	`, artifactID, number, version.markdown, version.content, version.mime, version.size, version.sha256,
		w.encode([]model.Actor{alice}), version.at)
}

// kindIssue writes issue key of project ASOF, made at made, with its issue.created event.
func (w world) kindIssue(key string, number int, made time.Time) model.Issue {
	w.t.Helper()
	issue := newIssue(key, "ASOF", number, "A role document stored as a file", made)
	w.insertIssue(issue)
	w.issueEvent("issue.created", issue, made)
	return issue
}

// storeArtifact inserts issue's artifact named name, of kind, with no role, made at first.at with
// first as its version 1, and answers its id. created appends the artifact.created event the
// upload appended on the issue in the same transaction (docs.ArtifactCreatedEventPayload), which
// records the artifact with its kind and its version 1.
func (w world) storeArtifact(issue model.Issue, name, kind string, first storedVersion, created bool) string {
	w.t.Helper()
	slug := model.ArtifactSlug(name)
	var id string
	if err := w.database.Pool.QueryRow(context.Background(), `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by, created_at)
		values ($1, $2, $3, $4, $5, $6, $7) returning id::text
	`, issue.Key, issue.Project, slug, name, kind, w.encode(alice), first.at).Scan(&id); err != nil {
		w.t.Fatalf("store %s as a %s: %v", name, kind, err)
	}
	w.storeVersion(id, 1, first)
	if created {
		recorded := model.Version{Number: 1, Authors: []model.Actor{alice}, CreatedAt: first.at, MIME: first.mime, SHA256: first.sha256, Size: first.size}
		w.event(issueOwned(issue.Key), "artifact.created", alice, map[string]any{"artifact": model.Artifact{
			ID: id, IssueKey: &issue.Key, Project: issue.Project, RefKey: issue.Key + "/" + slug, Slug: slug, Name: name,
			Kind: kind, CreatedBy: alice, CreatedAt: first.at, Versions: []model.Version{recorded},
		}}, first.at)
	}
	return id
}

// convertToDocument writes the role-named Markdown upload that makes artifactID, a file or an
// image named name, issue's document of role at at: the one statement that sets its kind and its
// role, its version number storing the upload's Markdown, and the artifact.version event the upload
// appends on the issue.
func (w world) convertToDocument(issue model.Issue, artifactID, name, role string, number int, at time.Time) {
	w.t.Helper()
	w.exec(`update artifacts set kind = 'doc', role = $2 where id = $1 and kind <> 'doc'`, artifactID, role)
	markdown := "# " + name + "\n\nThe document the upload made of the file.\n"
	w.storeVersion(artifactID, number, markdownVersion(markdown, at))
	size := len(markdown)
	w.event(issueOwned(issue.Key), "artifact.version", alice, map[string]any{
		"artifact_id": artifactID, "name": name,
		"version": model.Version{Number: number, Authors: []model.Actor{alice}, CreatedAt: at, Size: &size},
	}, at)
}

// retireDocument writes docs.RetireDocument's retirement of artifactID, issue's document named
// name that played role, at at, marking versions through through.
func (w world) retireDocument(issue model.Issue, artifactID, name, role string, through int64, at time.Time) {
	w.t.Helper()
	w.exec(`insert into artifact_retirements (artifact_id, retired_at, last_retired_at, versions_through) values ($1, $2, $2, $3)`,
		artifactID, at, through)
	w.exec(`update artifacts set role = null where id = $1`, artifactID)
	w.event(issueOwned(issue.Key), model.DocumentRetiredEventType, alice, model.DocumentRetiredEventPayload{
		ArtifactID: artifactID, RefKey: issue.Key + "/" + model.ArtifactSlug(name), Name: name, Role: role,
		Reason: "Folded into the spec.", VersionsThrough: through,
	}, at)
}

// kindAndRole is what the shadow gives of an artifact: its kind, and its role or "" for none.
type kindAndRole struct{ kind, role string }

func (k kindAndRole) String() string {
	if k.role == "" {
		return k.kind + " with no role"
	}
	return k.kind + " with role " + k.role
}

// kindsOf is the kind and the role of each artifact of issueKey, by id, read at cut, or the rows as
// they stand for a cut of "".
func kindsOf(t *testing.T, w world, cut, issueKey string) map[string]kindAndRole {
	t.Helper()
	ctx := context.Background()
	if cut != "" {
		ctx = atCut(t, cut)
	}
	rows, err := w.database.Pool.Query(ctx, `select a.id::text, a.kind, a.role from artifacts a where a.issue_key = $1`, issueKey)
	read := map[string]kindAndRole{}
	for _, row := range scanAll(t, rows, err) {
		got := kindAndRole{kind: row["kind"].(string)}
		if role, ok := row["role"].(string); ok {
			got.role = role
		}
		read[row["id"].(string)] = got
	}
	return read
}

// kindsNotGiven is the set of those of ids whose kind at cut asof.ArtifactKindsNotGivenStatement
// names: the kinds that no record at the cut gives, which an answer leaves out.
func kindsNotGiven(t *testing.T, w world, cut string, ids ...string) map[string]bool {
	t.Helper()
	rows, err := w.database.Pool.Query(context.Background(), asof.ArtifactKindsNotGivenStatement, ids, mustCut(t, cut).Time())
	named := map[string]bool{}
	for _, row := range scanAll(t, rows, err) {
		named[row["id"].(string)] = true
	}
	return named
}

// TestArtifactKindAtCutPrecedesRoleNamedConversion: at a cut before the role-named upload that
// made an issue's file or image its plan or its Verification document, the artifact reads as the
// file or the image it was, with no role, as the read at that cut gave it, whether its version's
// row or the file store holds its bytes. At a cut after the conversion it reads as the document
// with its role, and at a cut after the document's retirement as a document with no role. The
// retirement's event records the role the document played, and a cut before the conversion still
// reads no role: a role belongs to a document alone (artifacts_role_is_an_issue_document). A read
// with no cut gives each row as it stands, and a document and a file of the same issue that no
// upload converted read their own kind at every cut.
func TestArtifactKindAtCutPrecedesRoleNamedConversion(t *testing.T) {
	w := newWorld(t)
	made := when(t, "2026-11-10T09:00:00Z")
	converted := when(t, "2026-11-10T11:00:00Z")
	retired := when(t, "2026-11-10T13:00:00Z")
	const beforeConversion, afterConversion, afterRetirement = "2026-11-10T10:00:00Z", "2026-11-10T12:00:00Z", "2026-11-10T14:00:00Z"
	w.project("ASOF", "carol", made.Add(-time.Hour))
	planText := []byte("The plan, typed in an editor and saved as plan.txt.\n")
	picture := append([]byte("\x89PNG\r\n\x1a\n"), "the Verification document, drawn"...)

	type converting struct {
		name                       string
		issue                      model.Issue
		file, kind, role           string
		inStore                    bool
		converted, notes, dataFile string
	}
	cases := []*converting{
		{name: "a plan whose version's row holds its bytes", file: "plan.md", kind: "file", role: model.ArtifactRolePlan},
		{name: "a plan whose bytes the file store holds", file: "plan.md", kind: "file", role: model.ArtifactRolePlan, inStore: true},
		{name: "a Verification document stored as a picture", file: "verification.md", kind: "image", role: model.ArtifactRoleVerification, inStore: true},
	}
	for index, c := range cases {
		c.issue = w.kindIssue(fmt.Sprintf("ASOF-%d", index+1), index+1, made.Add(-time.Hour))
		first := byteVersion("text/plain; charset=utf-8", planText, c.inStore, made)
		if c.kind == "image" {
			first = byteVersion("image/png", picture, c.inStore, made)
		}
		c.converted = w.storeArtifact(c.issue, c.file, c.kind, first, true)
		c.notes = w.storeArtifact(c.issue, "notes.md", "doc", markdownVersion("# Notes\n\nNever a file.\n", made), true)
		c.dataFile = w.storeArtifact(c.issue, "data.txt", "file", byteVersion("text/plain", []byte("Never a document.\n"), true, made), true)
		w.convertToDocument(c.issue, c.converted, c.file, c.role, 2, converted)
	}

	// requireKinds holds each issue's artifacts to what each cut of wants gives the converted one,
	// and the two counterparts to their own kind at every cut, and present, the converted one now.
	requireKinds := func(t *testing.T, stage string, present func(c *converting) kindAndRole, wants map[string]func(c *converting) kindAndRole) {
		t.Helper()
		for _, c := range cases {
			for cut, want := range wants {
				read := kindsOf(t, w, cut, c.issue.Key)
				expected := map[string]kindAndRole{c.converted: want(c), c.notes: {kind: "doc"}, c.dataFile: {kind: "file"}}
				if len(read) != len(expected) {
					t.Errorf("%s: %s at %s: the shadow gives %d artifacts of %s, want %d: %v", stage, c.name, cut, len(read), c.issue.Key, len(expected), read)
				}
				for id, kind := range expected {
					if got, ok := read[id]; !ok || got != kind {
						t.Errorf("%s: %s at %s: artifact %s reads as %v (given %t), want %v", stage, c.name, cut, id, got, ok, kind)
					}
				}
			}
			ids := []string{c.converted, c.notes, c.dataFile}
			for cut := range wants {
				if named := kindsNotGiven(t, w, cut, ids...); len(named) != 0 {
					t.Errorf("%s: %s at %s: the kinds of %v are named not given, where artifact.created records each", stage, c.name, cut, named)
				}
			}
			if got := kindsOf(t, w, "", c.issue.Key)[c.converted]; got != present(c) {
				t.Errorf("%s: %s now reads as %v, want %v: the row as it stands", stage, c.name, got, present(c))
			}
		}
	}
	wasFile := func(c *converting) kindAndRole { return kindAndRole{kind: c.kind} }
	isDocument := func(c *converting) kindAndRole { return kindAndRole{kind: "doc", role: c.role} }
	isRetired := func(*converting) kindAndRole { return kindAndRole{kind: "doc"} }

	requireKinds(t, "after the conversion", isDocument, map[string]func(*converting) kindAndRole{
		beforeConversion: wasFile,
		afterConversion:  isDocument,
	})
	for _, c := range cases {
		w.retireDocument(c.issue, c.converted, c.file, c.role, 2, retired)
	}
	requireKinds(t, "after the retirement", isRetired, map[string]func(*converting) kindAndRole{
		beforeConversion: wasFile,
		afterConversion:  isDocument,
		afterRetirement:  isRetired,
	})
}

// TestArtifactKindHistoryUsesRecordedVersionSource: what each version's row stores decides what the
// records give of the kind at a cut of an issue's artifact that is a document now, as it decides
// how a version is read (api's serveArtifactVersion), never the row's kind now. A version is
// written with bytes only while its row is a file or an image, and with markdown only while it is
// a document. So a document whose newest version at the cut stores bytes was a file or an image
// then, whether its row holds the bytes, with or without their hash, or the file store does and
// its content is null: a null content is no Markdown and no lost bytes. The bytes do not say
// whether it was a file or an image; its artifact.created event does, and where none records the
// kind, the shadow gives file, so the bytes read as bytes, and the kind is named not given
// (asof.ArtifactKindsNotGivenStatement). The upload that made the artifact wrote its version 1,
// so an artifact.created that records a file shows version 1 a file's, whatever it stores. A
// version that stores no markdown, no bytes and no hash records nothing: where it follows the
// newest version shown a file's, it could be the version of the upload that made the artifact a
// document, and where nothing at the cut shows a file, an image or a document, nothing decides.
// Then the shadow gives the row's kind, a document, so each version reads by what it stores, and
// its role, and the kind is named not given. A document whose first version stores markdown was a
// document at every cut. Each case reads its artifact at a cut before the upload that made it the
// issue's plan, if one did, and at a cut after it, where the plan's markdown version decides.
func TestArtifactKindHistoryUsesRecordedVersionSource(t *testing.T) {
	w := newWorld(t)
	made := when(t, "2026-11-10T09:00:00Z")
	between := when(t, "2026-11-10T09:30:00Z")
	later := when(t, "2026-11-10T10:30:00Z")
	converted := when(t, "2026-11-10T11:00:00Z")
	const beforeConversion, afterConversion = "2026-11-10T10:00:00Z", "2026-11-10T12:00:00Z"
	w.project("ASOF", "carol", made.Add(-time.Hour))
	text := []byte("The plan, typed in an editor.\n")
	picture := append([]byte("\x89PNG\r\n\x1a\n"), "pixels"...)
	for index, c := range []struct {
		name string
		// kind is the kind the artifact was created as, which created records in its
		// artifact.created event, and versions its versions, from version 1.
		kind     string
		created  bool
		versions []storedVersion
		// converts is whether an upload makes the artifact the issue's plan after the cut, as its
		// next version; an artifact it does not convert is notes.md.
		converts bool
		// noFirst deletes the row of version 1, so the artifact holds no version 1.
		noFirst bool
		// before is the kind the shadow gives at the cut before the conversion, and given whether
		// the records give it there.
		before string
		given  bool
	}{
		{
			name: "bytes in the version's row", kind: "file", created: true, converts: true,
			versions: []storedVersion{byteVersion("text/plain", text, false, made)},
			before:   "file", given: true,
		},
		{
			name: "bytes in the file store, the row's content null", kind: "file", created: true, converts: true,
			versions: []storedVersion{byteVersion("text/plain", text, true, made)},
			before:   "file", given: true,
		},
		{
			name: "bytes in a row that holds no hash", kind: "file", created: true, converts: true,
			versions: []storedVersion{unhashedVersion("text/plain", text, made)},
			before:   "file", given: true,
		},
		{
			name: "a picture in the file store", kind: "image", created: true, converts: true,
			versions: []storedVersion{byteVersion("image/png", picture, true, made)},
			before:   "image", given: true,
		},
		{
			// Read as missing bytes, the null content would leave the row's kind now, a document.
			name: "a file's bytes in the file store, with no artifact.created", kind: "file", converts: true,
			versions: []storedVersion{byteVersion("text/plain", text, true, made)},
			before:   "file", given: false,
		},
		{
			// The bytes are a picture and the stored type a picture's, and neither says the artifact
			// was an image: only artifact.created would.
			name: "a picture's bytes in the file store, with no artifact.created", kind: "image", converts: true,
			versions: []storedVersion{byteVersion("image/png", picture, true, made)},
			before:   "file", given: false,
		},
		{
			name: "a version that records nothing after a file's", kind: "file", created: true, converts: true,
			versions: []storedVersion{byteVersion("text/plain", text, true, made), recordsNothing(between)},
			before:   "doc", given: false,
		},
		{
			name: "a file's bytes after a version that records nothing", kind: "file", created: true, converts: true,
			versions: []storedVersion{byteVersion("text/plain", text, true, made), recordsNothing(between),
				byteVersion("text/plain", text, false, between.Add(time.Minute))},
			before: "file", given: true,
		},
		{
			name: "a file's one version records nothing", kind: "file", created: true, converts: true,
			versions: []storedVersion{recordsNothing(made)},
			before:   "file", given: true,
		},
		{
			name: "a file's versions record nothing", kind: "file", created: true, converts: true,
			versions: []storedVersion{recordsNothing(made), recordsNothing(between)},
			before:   "doc", given: false,
		},
		{
			// No version at the cut: version 1 follows it. artifact.created records the file.
			name: "a file with no version at the cut", kind: "file", created: true, converts: true,
			versions: []storedVersion{byteVersion("text/plain", text, true, later)},
			before:   "file", given: true,
		},
		{
			// No row holds version 1: artifact.created records the file all the same.
			name: "a file whose version 1 no row holds", kind: "file", created: true, converts: true, noFirst: true,
			versions: []storedVersion{byteVersion("text/plain", text, true, made)},
			before:   "file", given: true,
		},
		{
			name: "a document whose version records nothing", kind: "doc", created: true,
			versions: []storedVersion{recordsNothing(made)},
			before:   "doc", given: true,
		},
		{
			name: "a document whose version records nothing, with no artifact.created", kind: "doc",
			versions: []storedVersion{recordsNothing(made)},
			before:   "doc", given: false,
		},
		{
			name: "a document whose first version stores an empty markdown", kind: "doc",
			versions: []storedVersion{markdownVersion("", made), recordsNothing(between)},
			before:   "doc", given: true,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			issue := w.kindIssue(fmt.Sprintf("ASOF-%d", index+1), index+1, made.Add(-time.Hour))
			name := "notes.md"
			if c.converts {
				name = "plan.md"
			}
			first := c.versions[0]
			first.at = made
			id := w.storeArtifact(issue, name, c.kind, first, c.created)
			if !c.versions[0].at.Equal(made) {
				// Version 1 follows the artifact's creation, as no upload writes it.
				w.exec(`update artifact_versions set created_at = $2 where artifact_id = $1 and number = 1`, id, c.versions[0].at)
			}
			if c.noFirst {
				w.exec(`delete from artifact_versions where artifact_id = $1 and number = 1`, id)
			}
			for number, version := range c.versions[1:] {
				w.storeVersion(id, number+2, version)
			}
			role := ""
			if c.converts {
				w.convertToDocument(issue, id, name, model.ArtifactRolePlan, len(c.versions)+1, converted)
				role = model.ArtifactRolePlan
			}
			// The shadow gives a document its role, and a file or an image none. After the upload
			// that made the artifact the plan, the plan's markdown version decides; an artifact no
			// upload converted reads after the cut as before it.
			beforeRole := ""
			if c.before == "doc" {
				beforeRole = role
			}
			before := kindAndRole{kind: c.before, role: beforeRole}
			after, afterGiven := before, c.given
			if c.converts {
				after, afterGiven = kindAndRole{kind: "doc", role: role}, true
			}
			for _, read := range []struct {
				cut   string
				want  kindAndRole
				given bool
			}{
				{beforeConversion, before, c.given},
				{afterConversion, after, afterGiven},
			} {
				if got, ok := kindsOf(t, w, read.cut, issue.Key)[id]; !ok || got != read.want {
					t.Errorf("at %s the shadow gives the artifact as %v (given %t), want %v", read.cut, got, ok, read.want)
				}
				if named := kindsNotGiven(t, w, read.cut, id)[id]; named == read.given {
					t.Errorf("at %s the statement names the artifact's kind not given: %t, want %t", read.cut, named, !read.given)
				}
			}
			if got := kindsOf(t, w, "", issue.Key)[id]; got != (kindAndRole{kind: "doc", role: role}) {
				t.Errorf("the artifact now reads as %v, want the row as it stands, doc with role %q", got, role)
			}
		})
	}
}

// The kind at a cut of a document that an upload made of a file after the cut reads the
// artifact.created event its creation appended on its issue, through an index of the issue's
// events that leads with issue_key, whichever the planner costs lowest (events_issue_activity,
// whose predicate the type implies, or events_issue_key_seq_key), and never through an index
// that leads with another column, as events_created_at does, or a scan of every event. Its
// versions are read through an index that leads with artifact_id, artifact_versions' unique
// (artifact_id, number), the one such index of the table. The artifact is IDX-7's, among
// seedIndexedReads's events, and made amid them.
func TestArtifactKindAtCutReadsTheCreationThroughTheIssuesEvents(t *testing.T) {
	w := newWorld(t)
	seedIndexedReads(t, w)
	cut := mustCut(t, "2026-11-01T01:40:00Z")
	made := when(t, "2026-11-01T00:03:40.5Z")
	issue := model.Issue{Key: "IDX-7", Project: "IDX"}
	id := w.storeArtifact(issue, "plan.md", "file", byteVersion("text/plain", []byte("The plan.\n"), true, made), true)
	w.convertToDocument(issue, id, "plan.md", model.ArtifactRolePlan, 2, when(t, "2026-11-01T02:00:00Z"))
	w.exec(`analyze events, artifacts, artifact_versions`)

	statement := `select a.kind from artifacts a where a.id = $1::uuid`
	bound, err := asof.Bind(statement, cut)
	if err != nil {
		t.Fatalf("Bind(%q): %v", statement, err)
	}
	var kind string
	if err := w.database.Pool.QueryRow(context.Background(), bound, id).Scan(&kind); err != nil {
		t.Fatalf("read the kind at the cut: %v", err)
	}
	if kind != "file" {
		t.Fatalf("the plan reads as a %s at the cut, want the file it was until the upload after the cut", kind)
	}
	const name = "the kind at the cut of a document converted after the cut"
	keys := explaintest.NewIndexKeys(w.database.Pool)
	plan := planWithoutSequentialScans(t, w, bound, id)
	keys.RequireIndexKeyed(t, plan, explaintest.AnyIndex, name, explaintest.CondRequired)
	requireReadKeyedBy(t, keys, plan, name, "events", "issue_key")
	requireReadKeyedBy(t, keys, plan, name, "artifact_versions", "artifact_id")
}
