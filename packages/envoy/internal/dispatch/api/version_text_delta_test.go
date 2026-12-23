// version_text_delta_test.go holds the delta read tests: a version stored whole and then turned
// into a delta reads as its whole row through the SQL accessor and through every route that
// returns version text, a corrupt delta is an error that gives no text, and turning a row into a
// delta keeps its stored search vector.
//
// Each test reaches the code only through an HTTP route or a database read or write: it writes
// its own deltas (deltaOf, deltaRow) rather than calling the versions package, and it makes the
// version form's table itself (addVersionFormTable). Every version is written whole through the
// server and then turned into a delta by one statement, which records the delta in the version's
// form row and sets its markdown null, through the migrated triggers. The first assertion of each
// test reads a delta row through GET /api/v1/artifacts/{id}/versions/{n}.
package api

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// addVersionFormTable makes the table of the versions' forms, artifact_version_forms, with its
// columns and its key and no other constraint, where the database lacks it. Where the migrations
// have run the table is there, so the statement changes nothing.
func addVersionFormTable(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		create table if not exists artifact_version_forms (
		  version_id uuid primary key,
		  text_form smallint,
		  delta_base integer,
		  delta jsonb,
		  text_sha256 bytea,
		  text_length integer,
		  schema_version integer
		)`); err != nil {
		t.Fatalf("make the table of migration 20261222010748_artifact_versions_text_form the database lacks: %v", err)
	}
}

// deltaOf is the delta that builds text from base: the bytes text shares with base at its start
// and at its end as copies of base's bytes ([offset, length], in bytes), and the bytes between as
// one insert (a JSON string). Each copy ends on a character boundary of both texts, so the insert
// is whole UTF-8. Equal texts are one copy; an empty text is no operation at all.
func deltaOf(base, text string) []byte {
	prefix := 0
	for prefix < len(base) && prefix < len(text) && base[prefix] == text[prefix] {
		prefix++
	}
	for prefix > 0 && ((prefix < len(base) && !utf8.RuneStart(base[prefix])) || (prefix < len(text) && !utf8.RuneStart(text[prefix]))) {
		prefix--
	}
	suffix := 0
	for suffix < len(base)-prefix && suffix < len(text)-prefix && base[len(base)-1-suffix] == text[len(text)-1-suffix] {
		suffix++
	}
	for suffix > 0 && !utf8.RuneStart(text[len(text)-suffix]) {
		suffix--
	}
	ops := []any{}
	if prefix > 0 {
		ops = append(ops, [2]int{0, prefix})
	}
	if middle := text[prefix : len(text)-suffix]; middle != "" {
		ops = append(ops, middle)
	}
	if suffix > 0 {
		ops = append(ops, [2]int{len(base) - suffix, suffix})
	}
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	// ops holds only pairs of ints and whole UTF-8 strings, which JSON always encodes.
	_ = encoder.Encode(ops)
	return bytes.TrimSuffix(encoded.Bytes(), []byte("\n"))
}

// deltaRow turns whole version number of artifactID into a delta row, in one statement: its form
// row records text_form 2, delta, delta_base number + 1, text_sha256 and text_length, and keeps the
// schema version it records, and the version's markdown and content are set null. It writes what
// it is given, so a test can store a corrupt delta; turnIntoDeltas writes valid ones.
func deltaRow(t *testing.T, database *store.Store, artifactID string, number int, delta, sum []byte, length int) {
	t.Helper()
	tag, err := database.Pool.Exec(t.Context(), `
		with form as (
		  insert into artifact_version_forms as f (version_id, text_form, delta_base, delta, text_sha256, text_length)
		  select v.id, 2, v.number + 1, $3::jsonb, $4, $5
		    from artifact_versions v
		   where v.artifact_id = $1::uuid and v.number = $2 and v.markdown is not null
		  on conflict (version_id) do update
		     set text_form = excluded.text_form, delta_base = excluded.delta_base, delta = excluded.delta,
		         text_sha256 = excluded.text_sha256, text_length = excluded.text_length
		  returning f.version_id
		)
		update artifact_versions v
		   set markdown = null, content = null
		  from form
		 where v.id = form.version_id`, artifactID, number, string(delta), sum, length)
	if err != nil {
		t.Fatalf("turn version %d of %s into a delta: %v", number, artifactID, err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("turn version %d of %s into a delta: the update changed %d rows, want 1", number, artifactID, tag.RowsAffected())
	}
}

// wholeRow is one artifact_versions row as it is read while every row is whole: its text (nil for
// a file version), its size, its single-version hash (artifact_version_text_sha256), its stored
// search vector as text, and when its insert began.
type wholeRow struct {
	number  int
	text    *string
	size    *int64
	sha     *string
	search  *string
	created time.Time
}

// wholeRows reads every version row of artifactID, by number, as a whole row: markdown for its
// text.
func wholeRows(t *testing.T, database *store.Store, artifactID string) []wholeRow {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select number, markdown, coalesce(size, octet_length(markdown))::bigint,
		       artifact_version_text_sha256(artifact_id, number), search::text, created_at
		  from artifact_versions where artifact_id = $1::uuid order by number`, artifactID)
	if err != nil {
		t.Fatalf("read the versions of %s: %v", artifactID, err)
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (wholeRow, error) {
		var version wholeRow
		err := row.Scan(&version.number, &version.text, &version.size, &version.sha, &version.search, &version.created)
		return version, err
	})
	if err != nil {
		t.Fatalf("read the versions of %s: %v", artifactID, err)
	}
	return read
}

// turnIntoDeltas turns each of numbers of artifactID into the delta that builds its whole text
// from the text of the version after it, by the chain rule: the version after each is a
// document version, the newest version stays whole, and no chain holds more than 15 deltas. It
// reads every text before it writes, so the order of the writes does not matter.
func turnIntoDeltas(t *testing.T, database *store.Store, artifactID string, numbers ...int) {
	t.Helper()
	texts := map[int]*string{}
	newest := 0
	for _, version := range wholeRows(t, database, artifactID) {
		texts[version.number] = version.text
		newest = max(newest, version.number)
	}
	for _, number := range numbers {
		hops := 0
		for slices.Contains(numbers, number+hops) {
			hops++
		}
		switch {
		case number >= newest:
			t.Fatalf("the chain rule keeps version %d of %s whole: it is the newest", number, artifactID)
		case texts[number] == nil || texts[number+1] == nil:
			t.Fatalf("version %d of %s or the version after it is no document version", number, artifactID)
		case hops > 15:
			t.Fatalf("version %d of %s would read through %d deltas; the chain rule allows 15", number, artifactID, hops)
		}
		text := *texts[number]
		sum := sha256.Sum256([]byte(text))
		deltaRow(t, database, artifactID, number, deltaOf(*texts[number+1], text), sum[:], len(text))
	}
}

// deltaRig is a server on a database of its own that holds the version form's table, with the
// test hooks in, so settle can quiesce its documents (POST /api/v1/artifacts/_test/quiesce), and
// the keyword table's reach margin of the as-of searches (asOfReachMargin).
type deltaRig struct {
	handler  http.Handler
	database *store.Store
	served   *server
}

func newDeltaRig(t *testing.T) *deltaRig {
	t.Helper()
	database := storetest.Open(t)
	addVersionFormTable(t, database)
	database.TextVersionsReachMargin = asOfReachMargin
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{store: database, testHooks: true})
	return &deltaRig{handler: handler, database: database, served: served}
}

// settle finishes everything the writes so far left running: the documents' settlements, the
// server's detached work and the term statistics' refresh, and the event horizon.
func (r *deltaRig) settle(t *testing.T) {
	t.Helper()
	asOfWrite(t, r.handler, http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, "alice")
	awaitBackgroundWrites(t, r.served)
	safeHorizon(t, r.served)
}

// get reads target as alice, with Dispatch-Trees: 1 where trees is set, and keeps the answer.
func (r *deltaRig) get(t *testing.T, target string, trees bool) asOfAnswer {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	if trees {
		request.Header.Set("Dispatch-Trees", "1")
	}
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, request)
	return asOfAnswer{status: response.Code, header: response.Header().Clone(), body: bytes.Clone(response.Body.Bytes())}
}

// deltaVersionMarkdown is the markdown of a JSON answer of GET /api/v1/artifacts/{id}/versions/{n},
// or of a text read, and whether the answer is one.
func deltaVersionMarkdown(answer asOfAnswer) (string, bool) {
	var read struct {
		Markdown *string `json:"markdown"`
	}
	if answer.status != http.StatusOK || json.Unmarshal(answer.body, &read) != nil || read.Markdown == nil {
		return "", false
	}
	return *read.Markdown, true
}

const (
	// deltaProject is TestADeltaRowReadsAsItsWholeRow's project.
	deltaProject = "DLTA"
	// deltaEarlierWord is a word only the chain's versions before the cut hold, and deltaLaterWord
	// one only its versions after the cut hold: the version at the cut is a delta whose chain runs
	// through versions that hold the later word.
	deltaEarlierWord = "lighthouse"
	deltaLaterWord   = "zeppelin"
	// deltaChainVersions is how many versions the chain document has: 15 deltas and the newest,
	// whole. deltaChainAtTheCut is its version at the cut.
	deltaChainVersions = 16
	deltaChainAtTheCut = 7
	// deltaPinnedVersion is the chain's version a pinned block reference names.
	deltaPinnedVersion = 3
)

// deltaChainText is version k of the chain document: a heading and an opening paragraph every
// version keeps, a line that names its version and the earlier or the later word, and k steps.
func deltaChainText(k int) string {
	word := deltaEarlierWord
	if k > deltaChainAtTheCut {
		word = deltaLaterWord
	}
	var text strings.Builder
	fmt.Fprintf(&text, "# Chain\n\nThe chain's opening paragraph stays as it was.\n\nThe %s of version %d.\n\n", word, k)
	for step := 1; step <= k; step++ {
		fmt.Fprintf(&text, "- Step %d of the chain.\n", step)
	}
	return text.String()
}

// deltaMultibyte is the multibyte document's two versions. They differ in one character, é and è,
// which stands between an em dash and a cup, so the delta of version 1 copies the bytes up to the
// em dash, inserts é, and copies from the cup on: both copies start or end beside a multibyte
// character, and a byte copy cut inside one would build invalid UTF-8.
var deltaMultibyte = [2]string{
	"# Grüße\n\nThe menu: brûlée—é☕ für Ünal.\n",
	"# Grüße\n\nThe menu: brûlée—è☕ für Ünal.\n",
}

// deltaArtifact is one artifact of TestADeltaRowReadsAsItsWholeRow's world: the fixture row it
// stands for, its id and slug, the path of its owner's artifacts its slug routes read under, the
// versions turned into deltas, and its rows as read while every row was whole.
type deltaArtifact struct {
	row    string
	id     string
	slug   string
	twin   string
	file   bool
	deltas []int
	whole  []wholeRow
}

// version is the whole row of number.
func (a *deltaArtifact) version(t *testing.T, number int) wholeRow {
	t.Helper()
	for _, version := range a.whole {
		if version.number == number {
			return version
		}
	}
	t.Fatalf("%s (%s) has no version %d", a.row, a.id, number)
	return wholeRow{}
}

// deltaWorld is what seedDeltaWorld wrote: the issue, the agent session, the cut, every artifact
// with its fixture row, the agent session's file, and the references the reference rows read.
type deltaWorld struct {
	issue, spec, session string
	cut                  asof.Cut
	artifacts            []*deltaArtifact
	chain, handbook      *deltaArtifact
	notes, multibyte     *deltaArtifact
	brief                *deltaArtifact
	chainRef, blockRef   string
}

// seedDeltaWorld writes, through the routes, every fixture row of TestADeltaRowReadsAsItsWholeRow,
// each version whole: the issue's spec, whose second version comes after the cut; the chain of 16
// versions, 7 of them before the cut; two documents written turn about, so each has versions 1 to
// 3 and the other's rows lie between its own; an empty text; the multibyte text; a project
// document and the notes document, each with a named version that is equal to the version
// before it; a document whose first version is stamped by an older renderer (renderer_version 3);
// the plan, whose first version a file upload stored before Markdown made it a document; the
// Verification document with a result, whose second version comes after the cut; a real file in
// two versions; and a file in the agent session's conversation. After the cut it writes a comment
// that cites the chain and a block of it pinned to an earlier version, and bob's approval of the
// chain's newest version.
func seedDeltaWorld(t *testing.T, rig *deltaRig) *deltaWorld {
	t.Helper()
	handler, database := rig.handler, rig.database
	issue := createInteractionIssue(t, handler, deltaProject, "Read every delta as its whole row",
		"# Delta reads\n\nThe spec's first words name the lighthouse.\n\n- [ ] A task of the spec\n")
	w := &deltaWorld{issue: issue.Key, spec: issue.PrimaryArtifactID, session: sessionActor()["id"].(string)}
	issueArtifacts := "/api/v1/issues/" + w.issue + "/artifacts"
	projectArtifacts := "/api/v1/projects/" + deltaProject + "/artifacts"
	owner := "/api/v1/issues/" + w.issue
	add := func(row string, artifact model.Artifact, twin string, deltas ...int) *deltaArtifact {
		added := &deltaArtifact{row: row, id: artifact.ID, slug: artifact.Slug, twin: twin, file: artifact.Kind != "doc", deltas: deltas}
		w.artifacts = append(w.artifacts, added)
		return added
	}
	read := func(id string) model.Artifact {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+id, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read the artifact %s: status=%d body=%s", id, response.Code, response.Body.String())
		}
		return decodeBody[model.Artifact](t, response)
	}
	named := func(id, summary string) {
		asOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+id+"/versions", map[string]any{"summary": summary}, "alice")
	}
	upload := func(target, name, contentType string, content []byte) model.Artifact {
		response := multipartRequest(t, handler, target, map[string]string{"name": name}, name, contentType, content, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("upload %s to %s: status=%d body=%s", name, target, response.Code, response.Body.String())
		}
		return decodeBody[uploadedArtifact](t, response).Artifact
	}

	// A project document with a named version equal to the version before it; its third version
	// comes after the cut.
	handbook := asOfUpload(t, handler, "/api/v1/projects/"+deltaProject, "handbook.md", "# Handbook\n\nThe handbook of the delta reads.\n")
	named(handbook.ID, "The handbook as first written")
	w.handbook = add("a project document whose named version equals the version before it (one copy)", handbook, projectArtifacts, 1, 2)

	// The notes document: a named version equal to the version before it, then a third.
	notes := asOfUpload(t, handler, owner, "notes.md", "## Read each version whole\n\nThe note as first written.\n")
	named(notes.ID, "The note as first written")
	asOfUpload(t, handler, owner, "notes.md", "## Read each version whole\n\nThe note as first written, then kept.\n")
	w.notes = add("the notes document, whose named version equals the version before it", notes, issueArtifacts, 1, 2)

	// The Verification document with a result; its second version comes after the cut.
	verification := asOfUpload(t, handler, owner, "verification.md", twoChecks)
	if recorded := recordResult(t, handler, w.issue, resultBody("k1", "pass", headCommit, nil)); recorded.Code != http.StatusCreated {
		t.Fatalf("record the check's result: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	add("the Verification document", verification, issueArtifacts, 1)

	// Two documents written turn about: each has versions 1 to 3, and the other's rows lie
	// between its own.
	var pair [2]model.Artifact
	for version := 1; version <= 3; version++ {
		for index, name := range []string{"pair-a.md", "pair-b.md"} {
			pair[index] = asOfUpload(t, handler, owner, name, fmt.Sprintf("# %s\n\nVersion %d of %s.\n", name, version, name))
		}
	}
	add("a chain of 2 deltas, whose version 2 is a chain of 1, beside a second artifact with the same version numbers", pair[0], issueArtifacts, 1, 2)
	add("the second artifact with the same version numbers between the first one's rows", pair[1], issueArtifacts, 1, 2)

	// An empty text, then a second version.
	empty := asOfUpload(t, handler, owner, "Empty", "")
	asOfUpload(t, handler, owner, "Empty", "# Empty\n\nNo longer empty.\n")
	add("an empty text", empty, issueArtifacts, 1)

	// The multibyte text.
	multibyte := asOfUpload(t, handler, owner, "multibyte.md", deltaMultibyte[0])
	asOfUpload(t, handler, owner, "multibyte.md", deltaMultibyte[1])
	w.multibyte = add("a multibyte text whose copies start and end beside multibyte characters", multibyte, issueArtifacts, 1)

	// A document an older renderer wrote: its first version carries renderer_version 3, the
	// stamp a build of renderer 3 wrote.
	renderer := asOfUpload(t, handler, owner, "renderer.md", "# Renderer\n\nWritten by an older renderer.\n")
	asOfUpload(t, handler, owner, "renderer.md", "# Renderer\n\nWritten by an older renderer, then by this one.\n")
	seedExec(t, database, "stamp the renderer document's version 1 with renderer 3",
		`update artifact_versions set renderer_version = 3 where artifact_id = $1::uuid and number = 1`, renderer.ID)
	add("a document an older renderer wrote (renderer_version 3)", renderer, issueArtifacts, 1)

	// The plan, stored as a file before Markdown made it a document: version 1 is the file.
	plan := apitest.SeedRoleDocumentAsFile(t, database.Pool, w.issue, "plan.md", "file", "text/plain; charset=utf-8",
		[]byte("The plan, typed in an editor and saved as plan.txt.\n"))
	if converted := dispatchRequest(t, handler, http.MethodPost, issueArtifacts, map[string]string{
		"name": "plan.md", "content": "# Plan\n\nThe plan as Markdown.\n",
	}, "alice"); converted.Code != http.StatusCreated {
		t.Fatalf("a Markdown upload under plan.md onto the plan stored as a file: status=%d body=%s", converted.Code, converted.Body.String())
	}
	asOfUpload(t, handler, owner, "plan.md", "# Plan\n\nThe plan as Markdown, then revised.\n")
	add("a former file version of a document artifact", read(plan), issueArtifacts, 2)

	// A real file in two versions, and a file in the agent session's conversation.
	upload(issueArtifacts, "diagram.txt", "text/plain", []byte("The diagram as first drawn."))
	diagram := upload(issueArtifacts, "diagram.txt", "text/plain", []byte("The diagram as drawn again."))
	add("a real file", diagram, issueArtifacts)
	agentArtifacts := "/api/v1/agents/" + w.session + "/artifacts"
	w.brief = add("a file in an agent session's conversation", upload(agentArtifacts, "brief.txt", "text/plain", []byte("The brief as first sent.")), agentArtifacts)

	// The chain: versions 1 to 7, the cut, and versions 8 to 16.
	var chain model.Artifact
	for k := 1; k <= deltaChainAtTheCut; k++ {
		chain = asOfUpload(t, handler, owner, "chain.md", deltaChainText(k))
	}
	w.cut = databaseCut(t, database)
	awaitDatabasePast(t, database, w.cut.Time())
	for k := deltaChainAtTheCut + 1; k <= deltaChainVersions; k++ {
		asOfUpload(t, handler, owner, "chain.md", deltaChainText(k))
	}
	chainDeltas := make([]int, 0, deltaChainVersions-1)
	for k := 1; k < deltaChainVersions; k++ {
		chainDeltas = append(chainDeltas, k)
	}
	w.chain = add("a chain of 15 deltas, whose versions are chains of 15 down to 1 and its newest a chain of 0", chain, issueArtifacts, chainDeltas...)

	// After the cut: the spec's second version, which cites the chain, the Verification
	// document's second version and the handbook's third.
	w.chainRef = "dispatch://" + w.issue + "/artifact/" + chain.Slug
	asOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+w.spec+"/edits", map[string]any{
		"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": "- [ ] A task written after the cut, which reads " + w.chainRef + ".\n"}},
		"summary": "The spec after the cut",
	}, "alice")
	add("the issue's spec, its version at the cut a delta", read(w.spec), issueArtifacts, 1)
	asOfUpload(t, handler, owner, "verification.md", twoChecks+"\nThe Verification document after the cut.\n")
	asOfUpload(t, handler, "/api/v1/projects/"+deltaProject, "handbook.md", "# Handbook\n\nThe handbook of the delta reads, after the cut.\n")

	// A comment that cites the chain and its opening paragraph pinned to an earlier version.
	paragraph := blockIDsByText(t, handler, chain.ID)["The chain's opening paragraph stays as it was."]
	if paragraph == "" {
		t.Fatalf("the chain lists no block for its opening paragraph")
	}
	w.blockRef = refs.BlockRef(w.chainRef, paragraph) + "@v" + strconv.Itoa(deltaPinnedVersion)
	asOfWrite(t, handler, http.MethodPost, owner+"/comments",
		map[string]any{"body": "Read " + w.blockRef + " beside " + w.chainRef + "."}, "alice")

	// bob approves the chain's newest version.
	asOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+chain.ID+"/versions/"+strconv.Itoa(deltaChainVersions)+"/reviews",
		map[string]any{"state": "approved"}, "bob")

	rig.settle(t)
	fillTextVersionsPast(t, database, w.cut)
	for _, artifact := range w.artifacts {
		artifact.whole = wholeRows(t, database, artifact.id)
	}
	return w
}

// deltaRead is one read the delta test makes of a route, the same before and after the change:
// the fixture row it reads, its target, whether it asks for the display trees, whether it reads
// at the world's cut, the version of an artifact it names ("id/number", empty for none), and the
// status the whole rows answer it.
type deltaRead struct {
	row     string
	target  string
	trees   bool
	atCut   bool
	version string
	want    int
}

// reads is every read the delta test makes. Each read whose route answers as_of is read again at
// the cut, where a version made after the cut answers 404; each route that does not answer as_of
// is read once with as_of, which it refuses 400 before and after the change alike.
func (w *deltaWorld) reads(t *testing.T, mux *http.ServeMux) []deltaRead {
	t.Helper()
	var present []deltaRead
	add := func(row, target string, trees bool, version string) {
		present = append(present, deltaRead{row: row, target: target, trees: trees, version: version, want: http.StatusOK})
	}
	for _, a := range w.artifacts {
		add(a.row, "/api/v1/artifacts/"+a.id, false, "")
		add(a.row, a.twin+"/"+a.slug, false, "")
		add(a.row, "/api/v2/artifacts/"+a.id+"/versions", false, "")
		if a.file {
			add(a.row, "/api/v2/artifacts/"+a.id, false, "")
		} else {
			add(a.row, "/api/v2/artifacts/"+a.id+"?include=text", false, "")
		}
		for _, version := range a.whole {
			number := strconv.Itoa(version.number)
			names := a.id + "/" + number
			for _, path := range []string{"/api/v1/artifacts/" + a.id, a.twin + "/" + a.slug} {
				add(a.row, path+"/versions/"+number, false, names)
				add(a.row, path+"/versions/"+number+"?download=true", false, names)
				add(a.row, path+"/versions/"+number+"?blocks=true", false, names)
				add(a.row, path+"/versions/"+number, true, names)
			}
			add(a.row, "/api/v2/artifacts/"+a.id+"/versions/"+number, false, names)
			add(a.row, "/api/v2/artifacts/"+a.id+"/versions/"+number+"?include=blocks", false, names)
		}
	}
	issue, project := "/api/v1/issues/"+w.issue, "/api/v1/projects/"+deltaProject
	chain, handbook := w.chain, w.handbook
	add("the issue's documents", issue+"/artifacts", false, "")
	add("the project's documents", project+"/artifacts", false, "")
	add("the agent session's files", "/api/v1/agents/"+w.session+"/artifacts", false, "")
	add("the agent session's files", "/api/v2/agents/"+w.session+"/artifacts", false, "")
	add("the issue", "/api/v2/issues/"+w.issue, false, "")
	add("the issue's documents with their text", "/api/v2/issues/"+w.issue+"/artifacts?include=text", false, "")
	add("the project's documents with their text", "/api/v2/projects/"+deltaProject+"/artifacts?include=text", false, "")
	add(chain.row, "/api/v1/artifacts/"+chain.id+"/text", false, "")
	add(chain.row, "/api/v1/artifacts/"+chain.id+"/text?blocks=true", false, "")
	add(chain.row, issue+"/artifacts/"+chain.slug+"/text", false, "")
	add(handbook.row, project+"/artifacts/"+handbook.slug+"/text", false, "")
	add(chain.row, issue+"/artifacts/"+chain.slug+"/blocks", false, "")
	add(handbook.row, project+"/artifacts/"+handbook.slug+"/blocks", false, "")
	add(chain.row, "/api/v1/artifacts/"+chain.id+"/changes?from=3&to=9", false, "")
	add(w.multibyte.row, "/api/v1/artifacts/"+w.multibyte.id+"/changes?from=1&to=2", false, "")
	add(chain.row, "/api/v2/artifacts/"+chain.id+"/changes?version_from=3&version_to=9", false, "")
	add(chain.row, "/api/v1/artifacts/"+chain.id+"/spec-form?version=5", false, "")
	add("the issue's spec", "/api/v1/artifacts/"+w.spec+"/spec-form?version=1", false, "")
	add("the issue", issue+"/decisions", false, "")
	add("the issue", "/api/v2/issues/"+w.issue+"/decisions", false, "")
	add(handbook.row, "/api/v1/artifacts/"+handbook.id+"/events", false, "")
	add("the issue", "/api/v1/issues?project="+deltaProject, false, "")
	add("the issue", issue, false, "")
	add("the issue", issue+"/results", false, "")
	add("the issue", issue+"/references", false, "")
	add("the issue", "/api/v2/issues/"+w.issue+"/references", false, "")
	add("the issue's spec", "/api/v1/artifacts/"+w.spec+"/references", false, "")
	add("the issue's spec", "/api/v2/artifacts/"+w.spec+"/references?direction=out", false, "")
	add("the chain's block pinned to an earlier version", "/api/v1/references?"+url.Values{"to": {w.blockRef}}.Encode(), true, "")
	add(chain.row, "/api/v1/references?"+url.Values{"to": {w.chainRef}}.Encode(), true, "")
	add(chain.row, "/api/v2/references?"+url.Values{"to": {w.chainRef}}.Encode(), true, "")
	add(chain.row, "/api/v1/reference-targets?"+url.Values{"ref": {w.chainRef, w.blockRef}}.Encode(), true, "")
	add(chain.row, "/api/v2/reference-targets?"+url.Values{"ref": {w.chainRef, w.blockRef}}.Encode(), true, "")
	add("the issue's spec", "/api/v1/references/questions?"+url.Values{"kind": {"artifact"}, "id": {w.spec}}.Encode(), false, "")
	// A read of several records answers each member as its single read does, so it reads version
	// text through members that return it.
	members := url.Values{"read": {
		"/api/v1/references?" + url.Values{"to": {w.chainRef}}.Encode(),
		"/api/v1/reference-targets?" + url.Values{"ref": {w.chainRef, w.blockRef}}.Encode(),
		"/api/v1/references/questions?" + url.Values{"kind": {"artifact"}, "id": {w.spec}}.Encode(),
		w.brief.twin + "/" + w.brief.slug,
	}}.Encode()
	add(chain.row, "/api/v1/reference-reads?"+members, true, "")
	add(chain.row, "/api/v2/reference-reads?"+members, true, "")
	add("the issue's spec", "/api/v2/asks?"+url.Values{"source": {"artifact:" + w.spec}}.Encode(), false, "")
	for _, word := range []string{deltaEarlierWord, deltaLaterWord} {
		keywords := url.Values{"q": {word}, "keywords_only": {"true"}}.Encode()
		add(chain.row, "/api/v1/search?"+keywords, false, "")
		add(chain.row, "/api/v1/search/results?"+keywords, false, "")
		add(chain.row, "/api/v2/search-results?"+url.Values{"q": {word}}.Encode(), false, "")
	}
	add("the related terms", project+"/related?"+url.Values{
		"title": {"Keep the " + deltaEarlierWord}, "text": {"The " + deltaEarlierWord + " and the " + deltaLaterWord + " of the chain."},
	}.Encode(), false, "")

	later := map[string]bool{}
	for _, a := range w.artifacts {
		for _, version := range a.whole {
			later[a.id+"/"+strconv.Itoa(version.number)] = version.created.After(w.cut.Time())
		}
	}
	answers := declaredReads(packageRegistries().declarations())
	refused := map[string]bool{}
	reads := slices.Clone(present)
	for _, read := range present {
		route := deltaRouteOf(mux, read.target)
		switch {
		case answers[route].AsOf == asOfAnswers:
			atCut := read
			atCut.atCut = true
			if later[read.version] {
				atCut.want = http.StatusNotFound
			}
			reads = append(reads, atCut)
		case !refused[route]:
			refused[route] = true
			atCut := read
			atCut.atCut, atCut.want = true, http.StatusBadRequest
			reads = append(reads, atCut)
		}
	}
	return reads
}

// deltaRouteOf is the route of the table the server's mux sends target to, as a route names
// itself ("GET <pattern>").
func deltaRouteOf(mux *http.ServeMux, target string) string {
	_, pattern := mux.Handler(httptest.NewRequest(http.MethodGet, target, nil))
	return pattern
}

// read sends read to the rig and keeps its answer.
func (w *deltaWorld) read(t *testing.T, rig *deltaRig, read deltaRead) asOfAnswer {
	t.Helper()
	target := read.target
	if read.atCut {
		target = withAsOf(t, target, w.cut)
	}
	return rig.get(t, target, read.trees)
}

// deltaVolatile is a member of a route's answers that a server makes again on each read, so two
// reads of one state differ in it: left out of the comparison, with the reason.
type deltaVolatile struct {
	route  string
	path   []string
	reason string
}

// deltaVolatileMembers is every member the comparison leaves out, by route.
var deltaVolatileMembers = []deltaVolatile{
	{"GET /api/v1/search", []string{"took_ms"}, "how long the search ran, which each read times on its own clock"},
	{"GET /api/v1/search", []string{"search_id"}, "the id of the search's own record, which each search writes afresh"},
	{"GET /api/v1/search/results", []string{"took_ms"}, "how long the search ran, which each read times on its own clock"},
	{"GET /api/v1/search/results", []string{"search_id"}, "the id of the search's own record, which each search writes afresh"},
	{"GET /api/v2/search-results", []string{"took_ms"}, "how long the search ran, which each read times on its own clock"},
	{"GET /api/v2/search-results", []string{"search_id"}, "the id of the search's own record, which each search writes afresh"},
	{"GET /api/v2/asks", []string{"as_of"}, "the moment the list was read, which each read takes from its own clock"},
}

// deltaPresenceHeaders is every header whose value differs between two answers of one state by
// design, by route, with the reason: the comparison holds it to its presence in both answers, and
// compares the body it validates.
var deltaPresenceHeaders = []struct{ route, header, reason string }{
	{"GET /api/v1/references/questions", "Etag", "the question map's validator is its state sealed under AES-256-GCM with a random nonce on each answer (questionMapETagSeal), so two answers of one state carry two values"},
}

// deltaDifference says how delta, an answer read after the change, differs from whole, the same
// read's answer while every row was whole, and is empty when it does not: the status, every
// header (a header deltaPresenceHeaders names for route by its presence alone), and the body,
// decoded where it is JSON, but for the members deltaVolatileMembers leaves out of route's
// answers.
func deltaDifference(route string, whole, delta asOfAnswer) string {
	if whole.status != delta.status {
		return fmt.Sprintf("answered %d %s, and %d %s while every row was whole",
			delta.status, abbreviateAnswer(delta.body), whole.status, abbreviateAnswer(whole.body))
	}
	presence := func(name string) bool {
		return slices.ContainsFunc(deltaPresenceHeaders, func(held struct{ route, header, reason string }) bool {
			return held.route == route && http.CanonicalHeaderKey(held.header) == name
		})
	}
	for _, name := range slices.Sorted(maps.Keys(whole.header)) {
		if presence(name) {
			if len(delta.header.Values(name)) == 0 {
				return fmt.Sprintf("it carries no header %s, and carried %q while every row was whole", name, whole.header.Values(name))
			}
			continue
		}
		if !slices.Equal(whole.header.Values(name), delta.header.Values(name)) {
			return fmt.Sprintf("its header %s is %q, and was %q while every row was whole", name, delta.header.Values(name), whole.header.Values(name))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(delta.header)) {
		if _, held := whole.header[name]; !held {
			return fmt.Sprintf("it carries the header %s %q, which it did not carry while every row was whole", name, delta.header.Values(name))
		}
	}
	if !strings.HasPrefix(whole.header.Get("Content-Type"), "application/json") {
		if !bytes.Equal(whole.body, delta.body) {
			return fmt.Sprintf("its %d bytes %q are not the %d bytes %q it answered while every row was whole",
				len(delta.body), abbreviateAnswer(delta.body), len(whole.body), abbreviateAnswer(whole.body))
		}
		return ""
	}
	wholeDoc, wholeErr := decodeAsOfBody(whole.body)
	deltaDoc, deltaErr := decodeAsOfBody(delta.body)
	if wholeErr != nil || deltaErr != nil {
		return fmt.Sprintf("its JSON reads %v, and %v while every row was whole", deltaErr, wholeErr)
	}
	for _, member := range deltaVolatileMembers {
		if member.route == route {
			dropMember(wholeDoc, member.path)
			dropMember(deltaDoc, member.path)
		}
	}
	if difference, found := deltaJSONDifference("", wholeDoc, deltaDoc); found {
		return difference
	}
	return ""
}

// deltaJSONDifference is the first member at which delta differs from whole, by JSON pointer.
func deltaJSONDifference(path string, whole, delta any) (string, bool) {
	switch wanted := whole.(type) {
	case map[string]any:
		got, ok := delta.(map[string]any)
		if !ok {
			break
		}
		keys := slices.Sorted(maps.Keys(wanted))
		for key := range got {
			if _, held := wanted[key]; !held {
				keys = append(keys, key)
			}
		}
		slices.Sort(keys)
		for _, key := range slices.Compact(keys) {
			wantMember, wantHeld := wanted[key]
			gotMember, gotHeld := got[key]
			member := path + "/" + key
			switch {
			case !gotHeld:
				return fmt.Sprintf("%s is not in the answer, and was %s while every row was whole", member, abbreviateValue(wantMember)), true
			case !wantHeld:
				return fmt.Sprintf("%s is %s, and was not in the answer while every row was whole", member, abbreviateValue(gotMember)), true
			}
			if difference, found := deltaJSONDifference(member, wantMember, gotMember); found {
				return difference, true
			}
		}
		return "", false
	case []any:
		got, ok := delta.([]any)
		if !ok {
			break
		}
		for index := range min(len(wanted), len(got)) {
			if difference, found := deltaJSONDifference(path+"/"+strconv.Itoa(index), wanted[index], got[index]); found {
				return difference, true
			}
		}
		if len(wanted) != len(got) {
			return fmt.Sprintf("%s holds %d elements, and held %d while every row was whole", path, len(got), len(wanted)), true
		}
		return "", false
	}
	if reflect.DeepEqual(whole, delta) {
		return "", false
	}
	return fmt.Sprintf("%s is %s, and was %s while every row was whole", cmp.Or(path, "the answer"), abbreviateValue(delta), abbreviateValue(whole)), true
}

// pointed is what pointer points to, or nil, for a failure to show.
func pointed[T any](pointer *T) any {
	if pointer == nil {
		return nil
	}
	return *pointer
}

// deltaVersionEntries is each version a JSON answer lists, by number: every object in it that
// holds a number, a created_at and a named member, as model.Version does.
func deltaVersionEntries(doc any) map[int]map[string]any {
	entries := map[int]map[string]any{}
	var walk func(value any)
	walk = func(value any) {
		switch node := value.(type) {
		case map[string]any:
			_, dated := node["created_at"]
			_, named := node["named"]
			if number, ok := node["number"].(json.Number); ok && dated && named {
				if n, err := number.Int64(); err == nil {
					entries[int(n)] = node
				}
			}
			for _, child := range node {
				walk(child)
			}
		case []any:
			for _, child := range node {
				walk(child)
			}
		}
	}
	walk(doc)
	return entries
}

// TestADeltaRowReadsAsItsWholeRow: each version of the world (seedDeltaWorld) is written whole
// through the routes, read through every read of the walk (deltaWorld.reads), then turned into a
// delta (deltaRow) through the migrated triggers, by the chain rule, and read again. The
// rows are chains of 0, 1 and 15 deltas, an empty text, a multibyte text whose copies fall beside
// multibyte characters, a text equal to the version after it (one copy), a second artifact with
// the same version numbers between the rows, a document an older renderer wrote, a former file
// version of a document artifact and a real file.
//
// First, every delta row is read through GET /api/v1/artifacts/{id}/versions/{n}, which must
// answer its whole text. Then the SQL accessor (artifact_version_text, after its presence) gives
// each row the whole row's text, size, single-version hash (artifact_version_text_sha256) and
// stored search vector, and the document_search rows do not change. Then every route of
// versionTextRoutes that returns version text is walked: each read of it, at the present and,
// where the route answers as_of, at the cut, which falls strictly inside the chain (its version 7
// is a delta built through versions 8 to 16, which hold a word version 7 does not), answers as it
// answered while every row was whole: status, headers and body, but for the members
// deltaVolatileMembers names with their reasons. So the text, the size, the single-version sha256,
// the list sha256 (absent for a document), the as-of search hits, ranks and snippets and the
// related terms are each the whole row's. The going items' text, read through goingItemText for a
// hit that names a block of each document's newest version, gives the passage around that block
// and the issue's fields as before the change. Last, an approval made after the
// change pins the hash of the whole text, as bob's approval made before it did.
func TestADeltaRowReadsAsItsWholeRow(t *testing.T) {
	t.Parallel()
	rig := newDeltaRig(t)
	world := seedDeltaWorld(t, rig)
	mux, ok := rig.handler.(*http.ServeMux)
	if !ok {
		t.Fatalf("the rig's handler is %T, want the *http.ServeMux register mounted", rig.handler)
	}
	reads := world.reads(t, mux)

	// A first pass starts what a first read starts (the term statistics a related read refreshes,
	// the trees a version read stores), so the pass that is compared reads what a settled server
	// reads.
	for _, read := range reads {
		world.read(t, rig, read)
	}
	rig.settle(t)
	whole := make([]asOfAnswer, len(reads))
	for index, read := range reads {
		whole[index] = world.read(t, rig, read)
	}
	rig.settle(t)
	ids := make([]string, 0, len(world.artifacts))
	for _, artifact := range world.artifacts {
		ids = append(ids, artifact.id)
	}
	documentSearch := deltaDocumentSearchRows(t, rig.database, ids)
	// The going items' text of every document and of the issue, read while every row is whole. A
	// document hit is given its version's text only where it names a block (goingItemTextQuery's
	// passage), so each names a block of its newest version. An error is reported in the row of its
	// own below, after the first assertion.
	goingHits := []going.Hit{{Kind: "issue", ID: world.issue}}
	goingBlocks := map[string]string{}
	for _, artifact := range world.artifacts {
		if !artifact.file {
			goingBlocks[artifact.id] = deltaNewestBlock(t, rig.database, artifact)
			goingHits = append(goingHits, going.Hit{Kind: "document", ID: artifact.id, Block: goingBlocks[artifact.id]})
		}
	}
	goingWhole, goingWholeErr := goingItemText(t.Context(), rig.database.Pool, goingHits, contracts.GoingHitRuneMax)

	for _, artifact := range world.artifacts {
		if len(artifact.deltas) > 0 {
			turnIntoDeltas(t, rig.database, artifact.id, artifact.deltas...)
		}
	}

	// The first assertion: the version route serves each delta row's whole text.
	for _, artifact := range world.artifacts {
		for _, number := range artifact.deltas {
			target := "/api/v1/artifacts/" + artifact.id + "/versions/" + strconv.Itoa(number)
			answer := rig.get(t, target, false)
			want := artifact.version(t, number).text
			if markdown, ok := deltaVersionMarkdown(answer); !ok || want == nil || markdown != *want {
				t.Errorf("%s: GET %s, a delta row, answered %d %s; want 200 with its whole text %q",
					artifact.row, target, answer.status, abbreviateAnswer(answer.body), deref(want))
			}
		}
	}
	if t.Failed() {
		t.FailNow()
	}

	t.Run("the SQL accessor reads each delta row as its whole row", func(t *testing.T) {
		var present bool
		if err := rig.database.Pool.QueryRow(t.Context(), `select to_regproc('artifact_version_text') is not null`).Scan(&present); err != nil {
			t.Fatalf("look up artifact_version_text: %v", err)
		}
		if !present {
			t.Fatal("the database holds no function artifact_version_text, the SQL accessor of a delta row's text")
		}
		for _, artifact := range world.artifacts {
			rows, err := rig.database.Pool.Query(t.Context(), `
				select v.number,
				       case when v.markdown is not null then v.markdown else artifact_version_text(v.artifact_id, v.number) end,
				       coalesce(v.size, octet_length(v.markdown), f.text_length)::bigint,
				       artifact_version_text_sha256(v.artifact_id, v.number), v.search::text,
				       f.text_form, (v.markdown is null and f.text_form is null)
				  from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
				 where v.artifact_id = $1::uuid order by v.number`, artifact.id)
			if err != nil {
				t.Fatalf("%s: read its versions through the SQL accessor: %v", artifact.row, err)
			}
			for rows.Next() {
				var number int
				var text, sha, search *string
				var size *int64
				var form *int16
				var file bool
				if err := rows.Scan(&number, &text, &size, &sha, &search, &form, &file); err != nil {
					rows.Close()
					t.Fatalf("%s: read its versions through the SQL accessor: %v", artifact.row, err)
				}
				wholeVersion := artifact.version(t, number)
				isDelta := slices.Contains(artifact.deltas, number)
				switch {
				case isDelta != (form != nil && *form == 2):
					t.Errorf("%s: version %d's form row records text_form %v, want 2 for a delta row and none for a whole one (a delta: %t)", artifact.row, number, pointed(form), isDelta)
				case !reflect.DeepEqual(text, wholeVersion.text):
					t.Errorf("%s: version %d's text through the SQL accessor is %q, and %q while it was whole", artifact.row, number, deref(text), deref(wholeVersion.text))
				case !reflect.DeepEqual(size, wholeVersion.size):
					t.Errorf("%s: version %d's size is %v, and %v while it was whole", artifact.row, number, pointed(size), pointed(wholeVersion.size))
				case !reflect.DeepEqual(sha, wholeVersion.sha):
					t.Errorf("%s: version %d's artifact_version_text_sha256 is %v, and %v while it was whole", artifact.row, number, deref(sha), deref(wholeVersion.sha))
				case !reflect.DeepEqual(search, wholeVersion.search):
					t.Errorf("%s: version %d's stored search vector is %v, and %v while it was whole", artifact.row, number, deref(search), deref(wholeVersion.search))
				case file != (wholeVersion.text == nil):
					t.Errorf("%s: version %d reads as a file row: %t, and %t while it was whole", artifact.row, number, file, wholeVersion.text == nil)
				}
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				t.Fatalf("%s: read its versions through the SQL accessor: %v", artifact.row, err)
			}
		}
	})

	t.Run("the deltas are the rows they stand for", func(t *testing.T) {
		// The multibyte row's copies start and end beside multibyte characters, and the rows of
		// a text equal to the version after it are one copy of it.
		var ops []json.RawMessage
		stored := storedDelta(t, rig.database, world.multibyte.id, 1)
		if err := json.Unmarshal([]byte(stored), &ops); err != nil || len(ops) != 3 {
			t.Fatalf("the multibyte row's delta is %s; want a copy, an insert and a copy", stored)
		}
		base := *world.multibyte.version(t, 2).text
		var head, tail [2]int
		if json.Unmarshal(ops[0], &head) != nil || json.Unmarshal(ops[2], &tail) != nil || head[0] != 0 {
			t.Fatalf("the multibyte row's delta is %s; want a copy from byte 0, an insert and a copy", stored)
		}
		before, _ := utf8.DecodeLastRuneInString(base[:head[1]])
		after, _ := utf8.DecodeRuneInString(base[tail[0]:])
		if utf8.RuneLen(before) < 2 || utf8.RuneLen(after) < 2 {
			t.Errorf("the multibyte row's copies end after %q and start at %q; want each beside a multibyte character", before, after)
		}
		for _, artifact := range []*deltaArtifact{world.handbook, world.notes} {
			if first, second := artifact.version(t, 1).text, artifact.version(t, 2).text; first == nil || second == nil || *first != *second {
				t.Fatalf("%s: version 1 is %q and version 2 %q; want the named version equal to the version before it", artifact.row, deref(first), deref(second))
			}
			stored = storedDelta(t, rig.database, artifact.id, 1)
			if want := fmt.Sprintf("[[0, %d]]", len(*artifact.version(t, 1).text)); stored != want {
				t.Errorf("%s: version 1's delta is %s; want the one copy %s", artifact.row, stored, want)
			}
		}
	})

	t.Run("the document_search rows do not change", func(t *testing.T) {
		if after := deltaDocumentSearchRows(t, rig.database, ids); !slices.Equal(after, documentSearch) {
			t.Errorf("the document_search rows are\n  %s\nand were\n  %s\nwhile every row was whole", strings.Join(after, "\n  "), strings.Join(documentSearch, "\n  "))
		}
	})

	t.Run("each version list lists each version with its whole size and no sha256 for a document", func(t *testing.T) {
		for _, artifact := range world.artifacts {
			target := "/api/v1/artifacts/" + artifact.id
			answer := rig.get(t, target, false)
			doc, err := decodeAsOfBody(answer.body)
			if answer.status != http.StatusOK || err != nil {
				t.Errorf("%s: GET %s answered %d %s", artifact.row, target, answer.status, abbreviateAnswer(answer.body))
				continue
			}
			entries := deltaVersionEntries(doc)
			for _, version := range artifact.whole {
				entry, listed := entries[version.number]
				if !listed {
					t.Errorf("%s: GET %s lists no version %d", artifact.row, target, version.number)
					continue
				}
				size, _ := entry["size"].(json.Number)
				if version.size == nil || string(size) != strconv.FormatInt(*version.size, 10) {
					t.Errorf("%s: GET %s lists version %d with size %v; want its whole size %v", artifact.row, target, version.number, entry["size"], pointed(version.size))
				}
				if _, hashed := entry["sha256"]; hashed && version.text != nil && !artifact.file {
					t.Errorf("%s: GET %s lists document version %d with a sha256 %v; a document's version list carries none", artifact.row, target, version.number, entry["sha256"])
				}
			}
		}
	})

	t.Run("the cut falls strictly inside the chain", func(t *testing.T) {
		target := withAsOf(t, "/api/v1/artifacts/"+world.chain.id+"/text", world.cut)
		answer := rig.get(t, target, false)
		markdown, ok := deltaVersionMarkdown(answer)
		if !ok || markdown != *world.chain.version(t, deltaChainAtTheCut).text || strings.Contains(markdown, deltaLaterWord) {
			t.Errorf("GET %s answered %d %s; want version %d's whole text, which holds %q and not %q",
				target, answer.status, abbreviateAnswer(answer.body), deltaChainAtTheCut, deltaEarlierWord, deltaLaterWord)
		}
		if version := world.chain.version(t, deltaChainAtTheCut+1); !version.created.After(world.cut.Time()) {
			t.Errorf("the chain's version %d was written at %s, not after the cut %s", deltaChainAtTheCut+1, version.created, world.cut)
		}
		// The search at the cut finds the chain by the word its version at the cut holds, from that
		// delta row's stored vector, with a snippet cut from its text, and not by the later word.
		for _, search := range []struct {
			word  string
			found bool
		}{{deltaEarlierWord, true}, {deltaLaterWord, false}} {
			target := withAsOf(t, "/api/v1/search/results?"+url.Values{"q": {search.word}, "keywords_only": {"true"}}.Encode(), world.cut)
			answer := rig.get(t, target, false)
			var page displaymodel.SearchResponse
			if err := json.Unmarshal(answer.body, &page); answer.status != http.StatusOK || err != nil {
				t.Errorf("GET %s answered %d %s", target, answer.status, abbreviateAnswer(answer.body))
				continue
			}
			hit := slices.IndexFunc(page.Results, func(result displaymodel.SearchResult) bool {
				return result.Kind == "document" && result.ID == world.chain.id
			})
			switch {
			case (hit >= 0) != search.found:
				t.Errorf("GET %s finds the chain: %t, want %t: %s", target, hit >= 0, search.found, abbreviateAnswer(answer.body))
			case hit >= 0 && !strings.Contains(strings.ToLower(page.Results[hit].Snippet), search.word):
				t.Errorf("GET %s finds the chain with the snippet %q, which does not show %q", target, page.Results[hit].Snippet, search.word)
			}
		}
	})

	byRoute := map[string][]int{}
	for index, read := range reads {
		route := deltaRouteOf(mux, read.target)
		byRoute[route] = append(byRoute[route], index)
	}
	walked := map[string]bool{}
	for _, route := range versionTextRoutes {
		if !route.returnsText() {
			continue
		}
		walked[route.route] = true
		t.Run(route.route, func(t *testing.T) {
			indexes := byRoute[route.route]
			if len(indexes) == 0 {
				t.Fatalf("no read of the walk reaches %s, which versionTextRoutes classes as returning version text", route.route)
			}
			for _, index := range indexes {
				read := reads[index]
				name := read.target
				if read.atCut {
					name += " as of the cut"
				}
				if read.trees {
					name += " with Dispatch-Trees: 1"
				}
				if whole[index].status != read.want {
					t.Errorf("%s: %s answered %d %s while every row was whole; want %d",
						read.row, name, whole[index].status, abbreviateAnswer(whole[index].body), read.want)
					continue
				}
				if difference := deltaDifference(route.route, whole[index], world.read(t, rig, read)); difference != "" {
					t.Errorf("%s: %s %s", read.row, name, difference)
				}
			}
		})
	}
	for route := range byRoute {
		if !walked[route] {
			t.Errorf("the walk reads %s, which versionTextRoutes does not class as returning version text", route)
		}
	}

	t.Run("the going items' text (goingItemText) reads each newest version as before the change", func(t *testing.T) {
		if goingWholeErr != nil {
			t.Fatalf("goingItemText while every row was whole: %v", goingWholeErr)
		}
		// A document hit that names a block is given the passage around that block in its newest
		// version, which the chain rule keeps whole, so the passage is a part of that version's text.
		named := 0
		for _, artifact := range world.artifacts {
			block := goingBlocks[artifact.id]
			if block == "" {
				continue
			}
			named++
			newest := artifact.whole[len(artifact.whole)-1]
			key := going.Hit{Kind: "document", ID: artifact.id}.Key()
			if got, held := goingWhole[key]; !held || got.Passage == "" || !strings.Contains(deref(newest.text), got.Passage) {
				t.Errorf("%s: the going items' passage around block %s read %q (held: %t) while every row was whole; want a part of its newest version %d, %q",
					artifact.row, block, got.Passage, held, newest.number, deref(newest.text))
			}
		}
		if named == 0 {
			t.Errorf("no document hit names a block of its newest version, so goingItemText read no version's text")
		}
		if _, held := goingWhole[going.Hit{Kind: "issue", ID: world.issue}.Key()]; !held {
			t.Errorf("the going items' text holds no text of the issue %s while every row was whole: %v", world.issue, goingWhole)
		}
		after, err := goingItemText(t.Context(), rig.database.Pool, goingHits, contracts.GoingHitRuneMax)
		if err != nil {
			t.Fatalf("goingItemText after the change: %v", err)
		}
		for _, hit := range goingHits {
			key := hit.Key()
			wholeText, wholeHeld := goingWhole[key]
			deltaText, deltaHeld := after[key]
			if wholeHeld != deltaHeld || wholeText != deltaText {
				t.Errorf("the going items' text of %s is %q (held: %t), and was %q (held: %t) while every row was whole",
					key, deltaText, deltaHeld, wholeText, wholeHeld)
			}
		}
		if len(after) != len(goingWhole) {
			t.Errorf("the going items' text answers %d items, and answered %d while every row was whole", len(after), len(goingWhole))
		}
	})

	t.Run("an approval made after the change pins the whole text's hash", func(t *testing.T) {
		newest := strconv.Itoa(deltaChainVersions)
		asOfWrite(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+world.chain.id+"/versions/"+newest+"/reviews",
			map[string]any{"state": "approved"}, "alice")
		rows, err := rig.database.Pool.Query(t.Context(), `
			select content_sha256 from artifact_reviews where artifact_id = $1::uuid and version = $2 order by created_at`,
			world.chain.id, deltaChainVersions)
		if err != nil {
			t.Fatalf("read the chain's reviews: %v", err)
		}
		pins, err := pgx.CollectRows(rows, pgx.RowTo[*string])
		if err != nil {
			t.Fatalf("read the chain's reviews: %v", err)
		}
		sum := sha256.Sum256([]byte(*world.chain.version(t, deltaChainVersions).text))
		want := hex.EncodeToString(sum[:])
		if len(pins) != 2 {
			t.Fatalf("the chain's version %s holds %d reviews; want bob's, made while every row was whole, and alice's, made after the change", newest, len(pins))
		}
		for index, pin := range pins {
			if pin == nil || *pin != want {
				t.Errorf("review %d of the chain's version %s pins %v; want %s, the hash of its whole text", index+1, newest, deref(pin), want)
			}
		}
	})
}

// deltaDocumentSearchRows is each document_search row of ids, as text, in a stable order.
func deltaDocumentSearchRows(t *testing.T, database *store.Store, ids []string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select d::text from document_search d where d.artifact_id = any($1::uuid[]) order by d.artifact_id`, ids)
	if err != nil {
		t.Fatalf("read the document_search rows: %v", err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the document_search rows: %v", err)
	}
	return read
}

// deltaNewestBlock is a block of artifact whose latest stored text (document_block_texts) stands
// in its newest version's text, which goingItemTextQuery reads a passage around, or "" for none.
func deltaNewestBlock(t *testing.T, database *store.Store, artifact *deltaArtifact) string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select distinct on (block_id) block_id, coalesce(text, '') from document_block_texts
		 where artifact_id = $1::uuid order by block_id, version desc`, artifact.id)
	if err != nil {
		t.Fatalf("read the block texts of %s: %v", artifact.row, err)
	}
	blocks, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ ID, Text string }])
	if err != nil {
		t.Fatalf("read the block texts of %s: %v", artifact.row, err)
	}
	newest := deref(artifact.whole[len(artifact.whole)-1].text)
	for _, block := range blocks {
		if block.Text != "" && strings.Contains(newest, block.Text) {
			return block.ID
		}
	}
	return ""
}

// deltaCorruptText is version k of the corrupt row whose word is word: the word, a café (a
// multibyte character), and the version's number between two runs its neighbours share.
func deltaCorruptText(word string, k int) string {
	return fmt.Sprintf("# The %s café\n\nThe %s's version %d keeps its own words.\n", word, word, k)
}

// deltaInsertOf is the index and the text of the insert of delta, a delta of deltaOf's shape.
func deltaInsertOf(t *testing.T, delta string) ([]any, int, string) {
	t.Helper()
	var ops []any
	if err := json.Unmarshal([]byte(delta), &ops); err != nil {
		t.Fatalf("decode the delta %s: %v", delta, err)
	}
	for index, op := range ops {
		if insert, ok := op.(string); ok {
			return ops, index, insert
		}
	}
	t.Fatalf("the delta %s holds no insert", delta)
	return nil, 0, ""
}

// storedDelta is the delta the form row of version number of artifactID holds, as text.
func storedDelta(t *testing.T, database *store.Store, artifactID string, number int) string {
	t.Helper()
	var delta string
	if err := database.Pool.QueryRow(t.Context(), `
		select f.delta::text from artifact_version_forms f join artifact_versions v on v.id = f.version_id
		 where v.artifact_id = $1::uuid and v.number = $2`,
		artifactID, number).Scan(&delta); err != nil {
		t.Fatalf("read the delta of version %d of %s: %v", number, artifactID, err)
	}
	return delta
}

// rewriteDelta stores ops as the delta in the form row of version number of artifactID, leaving
// the text_sha256 and text_length it records as they are.
func rewriteDelta(t *testing.T, database *store.Store, artifactID string, number int, ops []any) {
	t.Helper()
	encoded, err := json.Marshal(ops)
	if err != nil {
		t.Fatalf("encode a delta: %v", err)
	}
	seedExec(t, database, "rewrite a delta", `
		update artifact_version_forms f set delta = $3::jsonb
		  from artifact_versions v
		 where f.version_id = v.id and v.artifact_id = $1::uuid and v.number = $2`,
		artifactID, number, string(encoded))
}

// deltaCorruptCopies is how many copies of its whole base the repeated-copy row's delta holds,
// enough to build far more than the version's recorded length.
const deltaCorruptCopies = 10_000

// TestACorruptDeltaIsAnErrorAndNoText: a delta that cannot build its version's text gives an
// error and no text. Each row is a document of its own, written whole through the routes, whose
// version 1 is turned into a delta and then made corrupt by a database write: one byte of its
// insert changed at the same length, so its SHA-256 differs; an insert one byte longer, so it
// builds the wrong length; a changed text_sha256; a chain of 16 deltas, one past the 15 the
// accessor follows; a missing successor (version 2 deleted); a successor that is a file row; a
// delta that builds invalid UTF-8, whose stored length and hash are those of the bytes it builds;
// and a delta of deltaCorruptCopies copies of its whole base, with the version's own length and
// hash, which builds far more than that length. Version 1 is read first through GET
// /api/v1/artifacts/{id}/versions/{n}, which must answer 500 with no text. Then the SQL accessor
// refuses it with SQLSTATE XX001 (data_corrupted), or for the invalid UTF-8 with the 22021
// (character_not_in_repertoire) that convert_from raises itself. It refuses the repeated copies
// with the message of its running total of the bytes a step builds, which stops the step at the
// first copy past its recorded length, and not with the length check of the step it built whole.
// Every other route that serves its body answers 500 with no word of its text (each version route
// and variant, the change sets from it, its spec form, and the text and blocks read at a cut where
// it is the version), and the version lists still list it with its size, which they read without
// its body.
func TestACorruptDeltaIsAnErrorAndNoText(t *testing.T) {
	t.Parallel()
	rig := newDeltaRig(t)
	issue := createInteractionIssue(t, rig.handler, "DLTC", "Refuse every corrupt delta", "# Corrupt deltas\n\nThe spec of the corrupt deltas.\n")
	owner := "/api/v1/issues/" + issue.Key
	type corruption struct {
		row      string
		word     string
		versions int
		deltas   []int
		// sqlstate is the SQLSTATE the SQL accessor refuses the corrupt version with, and message,
		// where set, is text its error message holds.
		sqlstate string
		message  string
		corrupt  func(t *testing.T, id string, texts map[int]string)
	}
	database := rig.database
	rows := []corruption{
		{"one inserted byte changed at the same length", "quokka", 3, []int{1, 2}, "XX001", "", func(t *testing.T, id string, _ map[int]string) {
			ops, index, insert := deltaInsertOf(t, storedDelta(t, database, id, 1))
			changed := []byte(insert)
			changed[0] ^= 0x01
			ops[index] = string(changed)
			rewriteDelta(t, database, id, 1, ops)
		}},
		{"a delta that builds the wrong length", "narwhal", 3, []int{1, 2}, "XX001", "", func(t *testing.T, id string, _ map[int]string) {
			ops, index, insert := deltaInsertOf(t, storedDelta(t, database, id, 1))
			ops[index] = insert + "x"
			rewriteDelta(t, database, id, 1, ops)
		}},
		{"a changed text_sha256", "axolotl", 3, []int{1, 2}, "XX001", "", func(t *testing.T, id string, _ map[int]string) {
			seedExec(t, database, "change a text_sha256", `
				update artifact_version_forms f set text_sha256 = set_byte(f.text_sha256, 0, get_byte(f.text_sha256, 0) # 255)
				  from artifact_versions v
				 where f.version_id = v.id and v.artifact_id = $1::uuid and v.number = 1`, id)
		}},
		{"a chain of 16 deltas", "pangolin", 17, []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}, "XX001", "", nil},
		{"a missing successor", "okapi", 3, []int{1, 2}, "XX001", "", func(t *testing.T, id string, _ map[int]string) {
			seedExec(t, database, "delete a delta's successor", `
				with gone as (delete from artifact_versions where artifact_id = $1::uuid and number = 2 returning id)
				delete from artifact_version_forms f using gone where f.version_id = gone.id`, id)
		}},
		{"a successor that is a file row", "tapir", 3, []int{1}, "XX001", "", func(t *testing.T, id string, _ map[int]string) {
			content := []byte("The tapir's second version, stored as a file.")
			sum := sha256.Sum256(content)
			seedExec(t, database, "make a delta's successor a file row", `
				with file as (
					update artifact_versions
					   set markdown = null, content = $2, mime = 'text/plain', size = $3, sha256 = $4
					 where artifact_id = $1::uuid and number = 2
					returning id
				)
				update artifact_version_forms f set schema_version = null from file where f.version_id = file.id`,
				id, content, len(content), hex.EncodeToString(sum[:]))
		}},
		{"a delta that builds invalid UTF-8", "dugong", 3, []int{1, 2}, "22021", "", func(t *testing.T, id string, texts map[int]string) {
			offset := strings.Index(texts[2], "é")
			built := []byte{texts[2][offset]}
			sum := sha256.Sum256(built)
			seedExec(t, database, "store a delta that builds invalid UTF-8", `
				update artifact_version_forms f set delta = $2::jsonb, text_sha256 = $3, text_length = $4
				  from artifact_versions v
				 where f.version_id = v.id and v.artifact_id = $1::uuid and v.number = 1`,
				id, fmt.Sprintf("[[%d, 1]]", offset), sum[:], len(built))
		}},
		{"a delta whose copies repeat far past its recorded length", "wombat", 3, []int{1, 2}, "XX001", "builds more than its recorded length", func(t *testing.T, id string, texts map[int]string) {
			rewriteDelta(t, database, id, 1, slices.Repeat([]any{[2]int{0, len(texts[2])}}, deltaCorruptCopies))
		}},
	}
	type written struct {
		corruption
		id, slug string
		cut      asof.Cut
		texts    map[int]string
	}
	docs := make([]written, 0, len(rows))
	for _, row := range rows {
		name := row.word + ".md"
		first := asOfUpload(t, rig.handler, owner, name, deltaCorruptText(row.word, 1))
		cut := databaseCut(t, database)
		awaitDatabasePast(t, database, cut.Time())
		for k := 2; k <= row.versions; k++ {
			asOfUpload(t, rig.handler, owner, name, deltaCorruptText(row.word, k))
		}
		docs = append(docs, written{corruption: row, id: first.ID, slug: first.Slug, cut: cut})
	}
	rig.settle(t)
	for index := range docs {
		doc := &docs[index]
		doc.texts = map[int]string{}
		for _, version := range wholeRows(t, database, doc.id) {
			doc.texts[version.number] = deref(version.text)
		}
		for _, number := range doc.deltas {
			text := doc.texts[number]
			sum := sha256.Sum256([]byte(text))
			deltaRow(t, database, doc.id, number, deltaOf(doc.texts[number+1], text), sum[:], len(text))
		}
		if doc.corrupt != nil {
			doc.corrupt(t, doc.id, doc.texts)
		}
	}

	for _, doc := range docs {
		t.Run(doc.row, func(t *testing.T) {
			// A corrupt answer is 500 INTERNAL and holds no word of the document's text.
			requireNoText := func(target string, answer asOfAnswer) bool {
				t.Helper()
				var refusal struct {
					Code string `json:"code"`
				}
				_ = json.Unmarshal(answer.body, &refusal)
				if answer.status != http.StatusInternalServerError || refusal.Code != "INTERNAL" ||
					strings.Contains(strings.ToLower(string(answer.body)), doc.word) {
					t.Errorf("GET %s answered %d %s; want 500 INTERNAL with no word of the version's text (%q)",
						target, answer.status, abbreviateAnswer(answer.body), doc.word)
					return false
				}
				return true
			}

			first := "/api/v1/artifacts/" + doc.id + "/versions/1"
			if !requireNoText(first, rig.get(t, first, false)) {
				t.FailNow()
			}

			var text string
			err := database.Pool.QueryRow(t.Context(), `
				select artifact_version_text(artifact_id, number) from artifact_versions
				 where artifact_id = $1::uuid and number = 1`, doc.id).Scan(&text)
			var refused *pgconn.PgError
			if !errors.As(err, &refused) || refused.Code != doc.sqlstate || !strings.Contains(refused.Message, doc.message) {
				want := "SQLSTATE " + doc.sqlstate
				if doc.message != "" {
					want += fmt.Sprintf(" with a message holding %q", doc.message)
				}
				t.Errorf("artifact_version_text of the corrupt version 1 answered %q, %v; want %s", text, err, want)
			}

			newest := strconv.Itoa(doc.versions)
			twin := owner + "/artifacts/" + doc.slug
			for _, read := range []struct {
				target string
				trees  bool
			}{
				{"/api/v1/artifacts/" + doc.id + "/versions/1?download=true", false},
				{"/api/v1/artifacts/" + doc.id + "/versions/1?blocks=true", false},
				{"/api/v1/artifacts/" + doc.id + "/versions/1", true},
				{twin + "/versions/1", false},
				{twin + "/versions/1?download=true", false},
				{"/api/v2/artifacts/" + doc.id + "/versions/1", false},
				{"/api/v2/artifacts/" + doc.id + "/versions/1?include=blocks", false},
				{"/api/v1/artifacts/" + doc.id + "/changes?from=1&to=" + newest, false},
				{"/api/v2/artifacts/" + doc.id + "/changes?version_from=1&version_to=" + newest, false},
				{"/api/v1/artifacts/" + doc.id + "/spec-form?version=1", false},
				{withAsOf(t, "/api/v1/artifacts/"+doc.id+"/versions/1", doc.cut), false},
				{withAsOf(t, "/api/v1/artifacts/"+doc.id+"/text", doc.cut), false},
				{withAsOf(t, "/api/v1/artifacts/"+doc.id+"/text?blocks=true", doc.cut), false},
				{withAsOf(t, twin+"/blocks", doc.cut), false},
			} {
				requireNoText(read.target, rig.get(t, read.target, read.trees))
			}

			var length int64
			if err := database.Pool.QueryRow(t.Context(), `
				select f.text_length from artifact_version_forms f join artifact_versions v on v.id = f.version_id
				 where v.artifact_id = $1::uuid and v.number = 1`, doc.id).Scan(&length); err != nil {
				t.Fatalf("read the text_length the corrupt version's form row records: %v", err)
			}
			for _, target := range []string{"/api/v1/artifacts/" + doc.id, twin, "/api/v2/artifacts/" + doc.id + "/versions?limit=100"} {
				answer := rig.get(t, target, false)
				listed, err := decodeAsOfBody(answer.body)
				if answer.status != http.StatusOK || err != nil {
					t.Errorf("GET %s answered %d %s; want 200 listing the corrupt version", target, answer.status, abbreviateAnswer(answer.body))
					continue
				}
				entry, found := deltaVersionEntries(listed)[1]
				size, _ := entry["size"].(json.Number)
				if !found || string(size) != strconv.FormatInt(length, 10) {
					t.Errorf("GET %s lists version 1 as %v; want it listed with its stored size %d", target, entry, length)
				}
			}
		})
	}
}

// TestTurningARowIntoADeltaKeepsItsSearchVector: a document's version 1 has its stored search
// vector set straight to one its text does not build (search_vector of other words), and a
// keyword search at a cut where version 1 is the document's newest version finds the document by
// a word of that vector alone. Then version 1 is turned into a delta through the migrated
// triggers: it reads as its whole text through GET /api/v1/artifacts/{id}/versions/{n} first,
// its stored vector is the same bytes, and the search at the cut answers what it answered before
// the change, hits, ranks and snippet, but for the members each search makes afresh.
func TestTurningARowIntoADeltaKeepsItsSearchVector(t *testing.T) {
	t.Parallel()
	rig := newDeltaRig(t)
	database := rig.database
	issue := createInteractionIssue(t, rig.handler, "DLTS", "Keep a delta's vector", "# Vectors\n\nThe spec of the kept vectors.\n")
	owner := "/api/v1/issues/" + issue.Key
	ledger := asOfUpload(t, rig.handler, owner, "ledger.md", "# Ledger\n\nThe ledger of the first quarter.\n")
	cut := databaseCut(t, database)
	awaitDatabasePast(t, database, cut.Time())
	asOfUpload(t, rig.handler, owner, "ledger.md", "# Ledger\n\nThe ledger of the second quarter.\n")
	rig.settle(t)

	const plantedWord = "marzipan"
	seedExec(t, database, "set version 1's vector straight", `
		update artifact_versions set search = search_vector('', $2) where artifact_id = $1::uuid and number = 1`,
		ledger.ID, "The "+plantedWord+" inventory.")
	var ruled bool
	if err := database.Pool.QueryRow(t.Context(), `
		select search::text = search_vector('', search_document_text(markdown))::text from artifact_versions
		 where artifact_id = $1::uuid and number = 1`, ledger.ID).Scan(&ruled); err != nil {
		t.Fatalf("compare version 1's vector with the one its text builds: %v", err)
	}
	if ruled {
		t.Fatal("version 1's vector is the one its text builds; the test needs one the text rule would not build")
	}
	rig.settle(t)
	fillTextVersionsPast(t, database, cut)

	vector := func() string {
		t.Helper()
		var stored string
		if err := database.Pool.QueryRow(t.Context(), `select search::text from artifact_versions where artifact_id = $1::uuid and number = 1`,
			ledger.ID).Scan(&stored); err != nil {
			t.Fatalf("read version 1's stored vector: %v", err)
		}
		return stored
	}
	planted := vector()
	searches := []string{
		withAsOf(t, "/api/v1/search/results?"+url.Values{"q": {plantedWord}, "keywords_only": {"true"}}.Encode(), cut),
		withAsOf(t, "/api/v1/search?"+url.Values{"q": {plantedWord}, "keywords_only": {"true"}}.Encode(), cut),
	}
	whole := make([]asOfAnswer, len(searches))
	for index, target := range searches {
		whole[index] = rig.get(t, target, false)
		var page displaymodel.SearchResponse
		if err := json.Unmarshal(whole[index].body, &page); whole[index].status != http.StatusOK || err != nil {
			t.Fatalf("GET %s answered %d %s", target, whole[index].status, abbreviateAnswer(whole[index].body))
		}
		if !slices.ContainsFunc(page.Results, func(hit displaymodel.SearchResult) bool { return hit.Kind == "document" && hit.ID == ledger.ID }) {
			t.Fatalf("GET %s misses the ledger, whose version at the cut holds %q in its stored vector alone: %s",
				target, plantedWord, abbreviateAnswer(whole[index].body))
		}
	}
	stored := wholeRows(t, database, ledger.ID)
	turnIntoDeltas(t, database, ledger.ID, 1)

	first := "/api/v1/artifacts/" + ledger.ID + "/versions/1"
	if answer := rig.get(t, first, false); stored[0].text == nil {
		t.Fatalf("the ledger's version 1 holds no text")
	} else if markdown, ok := deltaVersionMarkdown(answer); !ok || markdown != *stored[0].text {
		t.Fatalf("GET %s, a delta row, answered %d %s; want 200 with its whole text %q", first, answer.status, abbreviateAnswer(answer.body), *stored[0].text)
	}
	if after := vector(); after != planted {
		t.Errorf("turned into a delta, version 1's stored vector is %s; it was %s", after, planted)
	}
	for index, target := range searches {
		if difference := deltaDifference(deltaRouteOf(rig.handler.(*http.ServeMux), target), whole[index], rig.get(t, target, false)); difference != "" {
			t.Errorf("GET %s %s", target, difference)
		}
	}
}
