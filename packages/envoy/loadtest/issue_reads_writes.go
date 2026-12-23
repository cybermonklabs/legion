package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// writes.json is what the capture (loadgen issue-reads-capture-writes) records of production's
// answers for the writes the SQL seed cannot make, sizes, structures, counts and placeholders
// alone (the contract of the run's tools, "writes.json"): each text target's newest version and
// which version its live text is, each served Markdown version's structure and each served JSON
// file version's gzip size (versions and files, beside the contract's three: the seed's filler is
// of the right size and no structure, so the writes give those versions theirs), each coverage
// target's requirements and what serves them, and each steps target's tasks and step rows. Versions
// and files also hold each version a version route of the workload targets that the census holds
// no read of (captureUnreadVersions), which issue-reads-shapes makes a served read of its artifact
// at its size (markTextTargets), with its own facts where the capture read them (facts). Listed
// holds each version a v2 version list of production's lists in a form of skeletons.json's
// (captureListedVersions), by its number and its own facts alone, which issue-reads-shapes makes
// that version's own facts (markTextTargets).
type writesFile struct {
	Documents []writesDocument      `json:"documents"`
	Versions  []writesVersion       `json:"versions,omitempty"`
	Files     []writesFileVersion   `json:"files,omitempty"`
	Listed    []writesListedVersion `json:"listed_versions,omitempty"`
	Coverage  []writesCoverage      `json:"coverage"`
	Steps     []writesSteps         `json:"steps"`
}

// writesDocument is one text target: its newest version's number, size and structure, the
// version its live text is (live), the asks production's text read answered of its ask blocks,
// in document order (asks; null in a writes.json captured before it), and whether production's
// text read answered a version past the census's newest (moved): production wrote the document
// after the census, the seed holds the census's versions, and the read-back marks the reads of the
// document moved (movedCensus.moved, dispatch://INFRA-7290/comment/674d06ff-fa24-439f-b47c-d28fd50d6394).
type writesDocument struct {
	Artifact  string      `json:"artifact"`
	OwnerKind string      `json:"owner_kind"`
	Owner     string      `json:"owner"`
	Newest    writesText  `json:"newest"`
	Live      writesLive  `json:"live"`
	Asks      []writesAsk `json:"asks"`
	Moved     bool        `json:"moved,omitempty"`
}

// writesAsk is the ask of one ask block as production's text read answers it: its state, how many
// options its answer selected, and whether it has an answer and an answerer.
type writesAsk struct {
	State      string `json:"state"`
	Selected   int    `json:"selected"`
	Answer     bool   `json:"answer"`
	AnsweredBy bool   `json:"answered_by"`
}

// uploadsNewest reports whether the writes upload d's newest version through the stack's API:
// every text target but an empty document, whose one version production's content-free create
// made. The server refuses an upload with no content to a document that exists, and the SQL seed
// holds the document's row, so the SQL seed writes that version, empty, as it writes every
// version of a document that is no text target.
func (d writesDocument) uploadsNewest() bool { return d.Newest.Bytes > 0 }

// storesLive reports whether the writes store d's live state directly (writeLive): production
// answered its live text as an older version or as none, which no route leaves.
func (d writesDocument) storesLive() bool { return d.Live.Matches != "newest" && d.Live.Matches != "" }

// liveScratch is the scratch document of project scratchProject whose upload holds d's live text
// and whose stored history writeLive copies into d's document.
func (d writesDocument) liveScratch() artifactRef {
	return artifactRef{"project", scratchProject, "live-" + strings.ReplaceAll(strings.ToLower(d.Owner), "_", "-") + "-" + d.Artifact}
}

// writesText is one text: its version's number, its markdown's byte length and its top-level
// blocks in document order (documentStructure).
type writesText struct {
	Number int           `json:"number"`
	Bytes  int           `json:"bytes"`
	Blocks []writesBlock `json:"blocks"`
}

// writesBlock is one top-level block of a text: its type as the document schema names it, its
// markdown's byte length, and a table's rows or a list's items. Ask is what an ask block of the
// writes offers, which no capture records (askOptioned): nil for every other block and for an ask
// block that offers two options, one chosen, of low urgency.
type writesBlock struct {
	Type  string    `json:"type"`
	Bytes int       `json:"bytes"`
	Rows  int       `json:"rows,omitempty"`
	Ask   *askOffer `json:"-"`
}

// writesLive is which version production's text read answered the live text to be (versionOfText):
// newest (distance 0), older (distance versions below the newest) or none (unsettled). For older
// and none, Bytes and Blocks are the live text's size and structure, so the writes make a live
// text of them.
type writesLive struct {
	Matches  string        `json:"matches"`
	Distance int           `json:"distance"`
	Bytes    int           `json:"bytes,omitempty"`
	Blocks   []writesBlock `json:"blocks,omitempty"`
}

// writesVersion is one served Markdown version other than a text target's newest: its number,
// size and structure, and, a version the census holds no read of (captureUnreadVersions), its own
// facts as production's answer of it gives them (none for any other).
type writesVersion struct {
	Artifact  string              `json:"artifact"`
	OwnerKind string              `json:"owner_kind"`
	Owner     string              `json:"owner"`
	Number    int                 `json:"number"`
	Bytes     int                 `json:"bytes"`
	Blocks    []writesBlock       `json:"blocks"`
	Facts     *writesVersionFacts `json:"facts,omitempty"`
}

// writesFileVersion is one served version stored as bytes: its size, its media type as production
// serves it, and a JSON one's gzip size, production's bytes gzipped as the server's compression
// gzips an answer (gzipLength), 0 for any other. The capture records each JSON one a line of the
// census targets, and each one of any type a version route of the workload targets that the census
// holds no read of, whose size and media type the shapes take (markTextTargets), with its own facts
// where its artifact's v1 read lists them.
type writesFileVersion struct {
	Artifact  string              `json:"artifact"`
	OwnerKind string              `json:"owner_kind"`
	Owner     string              `json:"owner"`
	Number    int                 `json:"number"`
	Bytes     int64               `json:"bytes"`
	Mime      string              `json:"mime,omitempty"`
	GzipBytes int64               `json:"gzip_bytes"`
	Facts     *writesVersionFacts `json:"facts,omitempty"`
}

// writesListedVersion is one version a v2 version list of production's lists: its artifact, its
// number and its own facts.
type writesListedVersion struct {
	Artifact  string             `json:"artifact"`
	OwnerKind string             `json:"owner_kind"`
	Owner     string             `json:"owner"`
	Number    int                `json:"number"`
	Facts     writesVersionFacts `json:"facts"`
}

// writesVersionFacts is one version's own facts as production answers them (the facts contract,
// dispatch://INFRA-7290/artifact/facts-contract-md §3, version_reads): its authors' signature
// (actorSignature of each author; null where its authors is no array), whether it has a summary,
// whether it is named, and its stored mime column where that is not null. A signature holds keys,
// JSON types and kind's value alone, never a name of production's.
type writesVersionFacts struct {
	Authors    authorsSignature `json:"authors"`
	Summary    bool             `json:"summary"`
	Named      bool             `json:"named"`
	StoredMime *string          `json:"stored_mime,omitempty"`
}

// writesCoverage is production's GET /api/v1/issues/{key}/coverage of one issue, reduced to
// whether it has a plan and each requirement's count of check and plan_task blocks, in spec order.
type writesCoverage struct {
	Issue        string              `json:"issue"`
	HasPlan      bool                `json:"has_plan"`
	Requirements []writesRequirement `json:"requirements"`
}

// writesRequirement is one requirement of a coverage answer: its check and plan_task blocks, and
// the byte length of its text (text_bytes).
type writesRequirement struct {
	Checks    int `json:"checks"`
	PlanTasks int `json:"plan_tasks"`
	TextBytes int `json:"text_bytes"`
}

// writesSteps is production's GET /api/v1/issues/{key}/steps of one issue: its tasks, each with
// the steps its plan gives it and its step rows, every session, model and free text replaced by
// its placeholder or its size.
type writesSteps struct {
	Issue string       `json:"issue"`
	Tasks []writesTask `json:"tasks"`
}

type writesTask struct {
	Task    string        `json:"task"`
	Needs   *[]string     `json:"needs"`
	Planned []string      `json:"planned,omitempty"`
	Steps   []writesStep  `json:"steps"`
	Plan    *writesPlanID `json:"plan,omitempty"`
}

// writesPlanID is the generation a task's plan was written at.
type writesPlanID struct {
	Generation int64 `json:"generation"`
}

// writesStep is one step row: its fields as the steps read answers them, its session, agent,
// model and a type the answer skeleton does not keep replaced by placeholders (captureSteps), its
// answers (null where production's were, each model a placeholder, its calls kept), its rating and
// its rating_reason by its size.
type writesStep struct {
	Step         int             `json:"step"`
	Kind         string          `json:"kind"`
	Role         string          `json:"role"`
	Type         string          `json:"type,omitempty"`
	Agent        string          `json:"agent,omitempty"`
	Session      string          `json:"session,omitempty"`
	Model        string          `json:"model,omitempty"`
	Answers      *[]writesAnswer `json:"answers,omitempty"`
	Generation   int64           `json:"generation"`
	StartedAt    *time.Time      `json:"started_at,omitempty"`
	EndedAt      *time.Time      `json:"ended_at,omitempty"`
	Result       string          `json:"result,omitempty"`
	ReturnedTo   *int            `json:"returned_to,omitempty"`
	Report       *writesBytes    `json:"report,omitempty"`
	Rating       *int            `json:"rating,omitempty"`
	RatingReason *writesBytes    `json:"rating_reason,omitempty"`
}

// writesAnswer is one model that answered a step's agent, by its placeholder, and its calls.
type writesAnswer struct {
	Model string `json:"model"`
	Calls int64  `json:"calls"`
}

// writesBytes stands for a free text by its length.
type writesBytes struct {
	Bytes int `json:"bytes"`
}

// writesActor is the session every write of loadgen issue-reads-writes names as its actor.
const writesActor = "loadgen-issue-reads-writes"

// issueReadsWriter makes the writes of one run on the stack.
type issueReadsWriter struct {
	api    *api
	pool   *pgxpool.Pool
	shapes []seedShape
	writes writesFile
	// artifacts is each artifact of the shapes by its owner's kind, its owner and its slug.
	artifacts map[artifactRef]*seedArtifact
	ids       map[artifactRef]string
	counts    map[string]int
	// reopened is each closed issue the writes reopened before their upload steps, by the
	// closed_at it held (reopenClosedIssues), which closeReopenedIssues sets back after
	// writeBlockAskFacts or on failure.
	reopened map[string]time.Time
	// uploaded is each version of the shapes an upload made, whose authors writeAuthors and whose
	// summary and name writeSummaries set, and asked each uploaded document holding ask blocks,
	// whose asks writeAskStates sets, which waits askWait in all for the settlement to make them,
	// writeBlockAskFacts gives their census groups' author, edit and replies, and writeLive moves
	// to the ask blocks of a live text that is no newest version.
	uploaded []uploadedVersion
	asked    []askedDocument
	askWait  time.Duration
	// added is each document an upload created that no shape holds (an upload with no version to
	// hold), which targets.json lists (issueReadsTargets.Added).
	added []addedArtifact
}

// uploadedVersion is one version of the shapes an upload made: its artifact and its number.
type uploadedVersion struct {
	ref    artifactRef
	number int
}

// askedDocument is one uploaded document holding ask blocks: its stack id, the ids of its ask
// blocks in document order, the asks the capture read of the ask blocks at those places, and the
// census group each of those blocks took (the shape's block_asks, null for a block that took
// none).
type askedDocument struct {
	ref    artifactRef
	id     string
	blocks []string
	asks   []writesAsk
	groups []*seedAskGroup
}

// askBlocksWait is how long, in all, the writes wait for the settlement to make the asks of the
// uploaded documents' ask blocks.
const askBlocksWait = 10 * time.Minute

// artifactRef names one artifact by its owner's kind, its owner and its slug.
type artifactRef struct{ ownerKind, owner, name string }

// refKey is the artifact's address (artifacts.ref_key).
func (r artifactRef) refKey() string {
	if r.ownerKind == "session" {
		return "agent/" + r.owner + "/" + r.name
	}
	return r.owner + "/" + r.name
}

// ownerPath is the v1 route prefix of an owner.
func (r artifactRef) ownerPath() string {
	switch r.ownerKind {
	case "project":
		return "/api/v1/projects/" + url.PathEscape(r.owner)
	case "session":
		return "/api/v1/agents/" + url.PathEscape(r.owner)
	}
	return "/api/v1/issues/" + url.PathEscape(r.owner)
}

// shapeArtifacts is every artifact of shapes by its reference.
func shapeArtifacts(shapes []seedShape) map[artifactRef]*seedArtifact {
	refs := map[artifactRef]*seedArtifact{}
	for s := range shapes {
		for a := range shapes[s].Artifacts {
			artifact := &shapes[s].Artifacts[a]
			kind, owner := artifact.OwnerKind, artifact.Owner
			if kind == "" {
				kind, owner = "issue", shapes[s].Key
			}
			refs[artifactRef{kind, owner, artifact.Name}] = artifact
		}
	}
	return refs
}

// runIssueReadsWrites is loadgen issue-reads-writes: on the stack after the SQL seed, with
// Dispatch running, the writes of writes.json, then targets.json from the stack's API.
//
// In order: each served Markdown version the capture recorded the structure of gets text of that
// structure at its size, written into its row in Postgres, as the seed wrote the row (the seed's
// filler is of the size and of no structure); each text target's newest version is uploaded
// through the stack's upload route, text of its structure that renders to its size, which stores
// the document's live state as an upload does; each coverage target's spec is uploaded the same
// way holding its requirement blocks, each its text of the size production's coverage answers it
// at, with documents whose check and plan_task blocks serve them in production's counts on its
// first seeded child (on the issue itself where it has none), and a plan document where
// production's has one and the shape none; then what no upload can set, in the stack's database
// (dispatch://INFRA-7290/artifact/facts-contract-md §6): each version of the shapes an upload made
// takes the authors (writeAuthors) and the summary and the name (writeSummaries) its shape plans for
// it, each ask the settlement makes of an uploaded ask block the state the capture read of the
// ask block at its place (writeAskStates), and each such ask whose block took a census ask group
// the group's author, edit and replies (writeBlockAskFacts); and each steps target's plan and step
// rows, with each step's answers and rating, through the daemon's routes. Every closed issue the
// writes upload a document of is reopened before the uploads and closed again after
// writeBlockAskFacts (withClosedIssuesOpen).
//
// No HTTP route leaves a document's live text other than its newest version, since every upload
// or edit writes a version in the same transaction. So a text target whose live text production
// answered as an older version, or as none, gets its live state stored directly, after the API
// writes, as docs stores a live document's state (docs/persistence.go, doc_updates): text of the
// live structure is uploaded to a document of its own in project SRC, which no read of the run
// reads; for an older version that version's row is given the text that upload stored; and the
// scratch document's stored history (its doc_updates rows, the encoded live state) replaces the
// target's, under the document's advisory lock, with the change announced as docs announces a
// rebuild's (pg_notify on dispatch_doc_head and dispatch_doc_changed), so a room of it any process
// holds is reloaded. The text read then answers that text, whose version is the older one, or none;
// and the asks the upload of the newest made of its ask blocks are moved to the live text's ask
// blocks (liveAsks), whose asks the text read answers. The server's block-index duty indexes a
// document only from text its latest version holds, so each such document's block index is then
// written from its live state at its latest version (indexLive).
//
// After every upload, each review of a document whose latest review production hashed takes the
// hash of the version it names, which an upload may have written after the seed wrote the review
// (writeReviewHashes). Then every comment, message and ask of the stack still owed its blocks'
// index is indexed, as the block-index duty of production's server indexes it (writeItemIndex).
//
// Last, every seeded artifact is read back through the stack's v2 lists into targets.json, with
// each document the writes created that no shape holds (added). A write the server refuses ends
// the command with a non-zero exit.
func runIssueReadsWrites(args []string) error {
	fs := flag.NewFlagSet("issue-reads-writes", flag.ExitOnError)
	var ep endpointFlags
	ep.register(fs)
	shapesFile := fs.String("shapes", "", "the shape file the SQL seed wrote (loadgen issue-reads-shapes)")
	writesPath := fs.String("writes", "", "writes.json (loadgen issue-reads-capture-writes)")
	targetsOut := fs.String("targets-out", "", "targets.json, written from the stack's API after the writes")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *shapesFile == "" || *writesPath == "" || *targetsOut == "" {
		return errors.New("-shapes, -writes and -targets-out are required")
	}
	var shapes []seedShape
	var writes writesFile
	if err := readJSONFile(*shapesFile, &shapes); err != nil {
		return err
	}
	if err := readJSONFile(*writesPath, &writes); err != nil {
		return err
	}
	ctx := context.Background()
	e, err := ep.resolve()
	if err != nil {
		return err
	}
	if err := checkStack(ctx, e); err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, e.pg)
	if err != nil {
		return err
	}
	defer pool.Close()
	w := &issueReadsWriter{api: newAPI(e.dispatch, e.token, 16), pool: pool, shapes: shapes, writes: writes,
		artifacts: shapeArtifacts(shapes), ids: map[artifactRef]string{}, counts: map[string]int{}, askWait: askBlocksWait}
	if err := w.resolveIDs(ctx); err != nil {
		return err
	}
	runStep := func(what string, run func(context.Context) error) error {
		started := time.Now()
		if err := run(ctx); err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		fmt.Printf("issue-reads-writes: %s in %s\n", what, time.Since(started).Round(time.Millisecond))
		return nil
	}
	if err := runStep("the served versions' text", w.writeVersions); err != nil {
		return err
	}
	if err := w.withClosedIssuesOpen(ctx, func() error {
		for _, step := range []struct {
			what string
			run  func(context.Context) error
		}{
			{"the text targets' newest versions", w.writeNewest},
			{"the coverage targets' specs and serving blocks", w.writeCoverage},
			{"the uploaded versions' authors", w.writeAuthors},
			{"the uploaded versions' summaries and names", w.writeSummaries},
			{"the uploaded ask blocks' states", w.writeAskStates},
			{"the uploaded ask blocks' authors, edits and replies", w.writeBlockAskFacts},
		} {
			if err := runStep(step.what, step.run); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	for _, step := range []struct {
		what string
		run  func(context.Context) error
	}{
		{"the steps targets' plans and step rows", w.writeSteps},
		{"the live states no route leaves", w.writeLive},
		{"the live states' block index", w.indexLive},
		{"the hashes of the reviews of the uploaded versions", w.writeReviewHashes},
		{"the items' block index", w.writeItemIndex},
	} {
		if err := runStep(step.what, step.run); err != nil {
			return err
		}
	}
	targets, err := w.readTargets(ctx)
	if err != nil {
		return fmt.Errorf("read targets.json from the stack: %w", err)
	}
	if err := writeJSONOut(*targetsOut, targets, false); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(w.counts)) {
		fmt.Printf("issue-reads-writes: %6d %s\n", w.counts[name], name)
	}
	fmt.Printf("issue-reads-writes: targets.json holds %d issues, %d artifacts and %d documents the writes added\n",
		len(targets.Issues), len(targets.Artifacts), len(targets.Added))
	return nil
}

// resolveIDs reads every artifact of the shapes' stack id by its address, in batches.
func (w *issueReadsWriter) resolveIDs(ctx context.Context) error {
	refs := make([]artifactRef, 0, len(w.artifacts))
	for ref := range w.artifacts {
		refs = append(refs, ref)
	}
	byKey := map[string]artifactRef{}
	keys := make([]string, 0, len(refs))
	for _, ref := range refs {
		byKey[ref.refKey()] = ref
		keys = append(keys, ref.refKey())
	}
	for start := 0; start < len(keys); start += 10000 {
		rows, err := w.pool.Query(ctx, `select ref_key, id::text from public.artifacts where ref_key = any($1)`, keys[start:min(start+10000, len(keys))])
		if err != nil {
			return err
		}
		for rows.Next() {
			var key, id string
			if err := rows.Scan(&key, &id); err != nil {
				rows.Close()
				return err
			}
			w.ids[byKey[key]] = id
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	if missing := len(refs) - len(w.ids); missing > 0 {
		return fmt.Errorf("%d artifacts of the shapes are not on the stack: was the shape file seeded?", missing)
	}
	return nil
}

// uploadIssues is every issue key the writes upload a document to: each text target's issue
// (writeNewest) and each coverage target's issue and serving-document holder (writeCoverage).
func (w *issueReadsWriter) uploadIssues(ctx context.Context) ([]string, error) {
	documents := map[artifactRef]bool{}
	issues := map[string]bool{}
	for _, d := range w.writes.Documents {
		documents[artifactRef{d.OwnerKind, d.Owner, d.Artifact}] = true
		if d.uploadsNewest() && d.OwnerKind == "issue" {
			issues[d.Owner] = true
		}
	}
	for _, c := range w.writes.Coverage {
		if len(c.Requirements) == 0 {
			continue
		}
		spec, specRef, hasPlan := w.coverageSpec(c.Issue)
		if spec == nil || !spec.TextTarget {
			continue
		}
		if !documents[specRef] || (c.HasPlan && !hasPlan) {
			issues[c.Issue] = true
		}
		if slices.ContainsFunc(c.Requirements, func(r writesRequirement) bool { return r.Checks > 0 || r.PlanTasks > 0 }) {
			holder, _, err := w.coverageHolder(ctx, c.Issue)
			if err != nil {
				return nil, err
			}
			issues[holder] = true
		}
	}
	return slices.Sorted(maps.Keys(issues)), nil
}

// reopenClosedIssues clears closed_at on every closed issue the writes upload a document of
// (uploadIssues) and remembers each issue's old closed_at in reopened so closeReopenedIssues can
// restore it.
//
// Both the upload route and the asynchronous settlement that follows it require the owner issue
// to be open: the upload route refuses a closed owner 409 ISSUE_CLOSED (api's refuseClosed: an
// issue is open while its closed_at is null), and the settlement opens no ask for an uploaded ask
// block on a closed issue (docs' reconcileAskBlocks: "on a closed issue no ask changes ... A new
// block opens no ask"), so closing an issue right after its upload leaves writeAskStates waiting
// for asks that never come. Production's closed issues hold documents whose live state an upload
// stored, which the run reads as text, so the writes keep them open across the uploads and
// writeAskStates, then restore each issue's closed_at to the value it held.
func (w *issueReadsWriter) reopenClosedIssues(ctx context.Context) error {
	keys, err := w.uploadIssues(ctx)
	if err != nil {
		return err
	}
	if len(keys) == 0 {
		return nil
	}
	tx, err := w.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `select key, closed_at from public.issues where key = any($1) and closed_at is not null`, keys)
	if err != nil {
		return err
	}
	reopened := map[string]time.Time{}
	var toReopen []string
	var key string
	var closedAt time.Time
	if _, err := pgx.ForEachRow(rows, []any{&key, &closedAt}, func() error {
		reopened[key] = closedAt
		toReopen = append(toReopen, key)
		return nil
	}); err != nil {
		return err
	}
	if len(toReopen) == 0 {
		return nil
	}
	tag, err := tx.Exec(ctx, `update public.issues set closed_at = null where key = any($1)`, toReopen)
	if err != nil {
		return fmt.Errorf("reopen closed issues %s: %w", strings.Join(slices.Sorted(slices.Values(toReopen)), ", "), err)
	}
	if int(tag.RowsAffected()) != len(toReopen) {
		return fmt.Errorf("reopen %d closed issues: updated %d rows", len(toReopen), tag.RowsAffected())
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	w.reopened = reopened
	w.counts["closed issues reopened for their documents' uploads and closed again"] += len(reopened)
	return nil
}

// closeReopenedIssues sets closed_at back to the value each reopened issue held, removing each
// restored issue from reopened. A failure to restore any issue is returned naming that issue,
// after attempting the rest.
func (w *issueReadsWriter) closeReopenedIssues(ctx context.Context) error {
	var errs []error
	for _, key := range slices.Sorted(maps.Keys(w.reopened)) {
		closedAt := w.reopened[key]
		tag, err := w.pool.Exec(ctx, `update public.issues set closed_at = $2 where key = $1`, key, closedAt)
		if err == nil && tag.RowsAffected() != 1 {
			err = fmt.Errorf("updated %d rows", tag.RowsAffected())
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("close issue %s again at %s: %w", key, closedAt.Format(time.RFC3339Nano), err))
			continue
		}
		delete(w.reopened, key)
	}
	return errors.Join(errs...)
}

// withClosedIssuesOpen runs body with every closed issue the writes upload a document of reopened
// (reopenClosedIssues), and closes each again (closeReopenedIssues, under context.WithoutCancel)
// once body finishes, whether it succeeded or failed, joining any restore error naming the issue.
func (w *issueReadsWriter) withClosedIssuesOpen(ctx context.Context, body func() error) (err error) {
	if err := w.reopenClosedIssues(ctx); err != nil {
		return err
	}
	defer func() {
		if closeErr := w.closeReopenedIssues(context.WithoutCancel(ctx)); closeErr != nil {
			err = errors.Join(err, closeErr)
		}
	}()
	return body()
}

// writeVersions gives each served Markdown version writes.json records the structure of text of
// that structure at its size, in its row.
func (w *issueReadsWriter) writeVersions(ctx context.Context) error {
	for _, v := range w.writes.Versions {
		ref := artifactRef{v.OwnerKind, v.Owner, v.Artifact}
		id, ok := w.ids[ref]
		if !ok {
			return fmt.Errorf("version %d of %s: no such artifact on the stack", v.Number, ref.refKey())
		}
		text, err := structuredMarkdown(ref.refKey()+"@"+strconv.Itoa(v.Number), v.Bytes, v.Blocks, typedIDs("v"))
		if err != nil {
			return fmt.Errorf("version %d of %s: %w", v.Number, ref.refKey(), err)
		}
		tag, err := w.pool.Exec(ctx, `update public.artifact_versions set markdown = $3 where artifact_id = $1 and number = $2 and markdown is not null`,
			id, v.Number, text)
		if err != nil {
			return fmt.Errorf("version %d of %s: %w", v.Number, ref.refKey(), err)
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("version %d of %s: the seed wrote no Markdown version of that number", v.Number, ref.refKey())
		}
		w.counts["served Markdown versions given their structure"]++
	}
	return nil
}

// upload uploads text as the next version of the document ref, refusing an answer other than
// success, and where want is a version reads back the version it wrote, refusing any other, and
// records it (uploaded), a version of the shapes, whose authors writeAuthors sets. An upload with
// no version to hold (want 0) creates a document no shape holds: the server stores a name it slugs
// (plan.md as plan-md) at an address ref.refKey() does not give, so it reads nothing back and
// records the document (added) by the id and the slug its answer names, refusing an answer that
// names none.
func (w *issueReadsWriter) upload(ctx context.Context, ref artifactRef, text string, want int) error {
	body := map[string]any{"name": ref.name, "content": text, "actor": sessionActor(writesActor)}
	res := w.api.callRetry(ctx, "POST", ref.ownerPath()+"/artifacts", who{}, body)
	if !res.ok() {
		return fmt.Errorf("upload %s: %d %s", ref.refKey(), res.status, trunc(res.body))
	}
	if want == 0 {
		var answer struct {
			Artifact struct {
				ID   string `json:"id"`
				Slug string `json:"slug"`
			} `json:"artifact"`
		}
		if err := json.Unmarshal(res.body, &answer); err != nil || answer.Artifact.ID == "" || answer.Artifact.Slug == "" {
			return fmt.Errorf("upload %s: an answer naming no artifact's id and slug: %s", ref.refKey(), trunc(res.body))
		}
		w.added = append(w.added, addedArtifact{OwnerKind: ref.ownerKind, Owner: ref.owner, Name: ref.name,
			Slug: answer.Artifact.Slug, ID: answer.Artifact.ID})
		return nil
	}
	var number int
	if err := w.pool.QueryRow(ctx, `select max(v.number) from public.artifact_versions v join public.artifacts a on a.id = v.artifact_id where a.ref_key = $1`,
		ref.refKey()).Scan(&number); err != nil {
		return err
	}
	if number != want {
		return fmt.Errorf("the upload of %s wrote version %d, and writes.json gives its newest as %d", ref.refKey(), number, want)
	}
	w.uploaded = append(w.uploaded, uploadedVersion{ref, number})
	return nil
}

// writeNewest uploads each text target's newest version: text of its structure at its size, a
// coverage target's spec with each requirement's text of the size production's coverage answers
// it at (documentAttrs), each ask block offering what askOptioned gives it. Each one holding ask
// blocks is recorded (asked) with the asks the capture read of them and the census group each ask
// block took (the shape's block_asks).
func (w *issueReadsWriter) writeNewest(ctx context.Context) error {
	coverage := coverageByIssue(w.writes)
	for _, d := range w.writes.Documents {
		if !d.uploadsNewest() {
			w.counts["empty documents whose version the SQL seed wrote"]++
			continue
		}
		ref := artifactRef{d.OwnerKind, d.Owner, d.Artifact}
		artifact := w.artifacts[ref]
		if artifact == nil || !artifact.TextTarget {
			return fmt.Errorf("%s is no text target of the shapes: give issue-reads-shapes writes.json (-text-targets)", ref.refKey())
		}
		text, err := structuredMarkdown(ref.refKey(), d.Newest.Bytes, askOptioned(d.Newest.Blocks, d.Asks, artifact.BlockAsks),
			documentAttrs(coverage, d, artifact, "t"))
		if err != nil {
			return fmt.Errorf("%s: %w", ref.refKey(), err)
		}
		if err := w.upload(ctx, ref, text, d.Newest.Number); err != nil {
			return err
		}
		w.counts["text targets' newest versions uploaded"]++
		// The ids of its ask blocks, in document order: the blocks the upload makes an ask of
		// (docs' createAskBlock), each a directive of its own line as structuredMarkdown writes it.
		if blocks := askBlockIDs(text); len(blocks) > 0 {
			w.asked = append(w.asked, askedDocument{ref: ref, id: w.ids[ref], blocks: blocks, asks: d.Asks, groups: artifact.BlockAsks})
		}
	}
	return nil
}

// askOptioned is blocks with each ask block given what it offers (Ask, textBlock.markdown), from
// the census group it took (groups, the shape's block_asks, in the order of the ask blocks) and the
// options its ask selected (asks, the capture's, in that order). A block of a group offers as many
// options as the larger of the group's options and the selection, with multiple and urgency as the
// group gives them (urgency low where it gives none), so its ask has the options, multiple and
// urgency of production's and setAskStates can select as many as production's answer did. A block
// of no group whose ask selected two or more offers that many and lets more than one be chosen:
// production's ask with three options selected answered three where the writes' two-option block
// could answer two (run 13, doc-73780). Any other keeps its two options, one chosen.
func askOptioned(blocks []writesBlock, asks []writesAsk, groups []*seedAskGroup) []writesBlock {
	out := slices.Clone(blocks)
	place := 0
	for index, block := range out {
		if block.Type != "ask" {
			continue
		}
		selected := 0
		if place < len(asks) {
			selected = asks[place].Selected
		}
		switch {
		case place < len(groups) && groups[place] != nil:
			g := groups[place]
			out[index].Ask = &askOffer{Options: max(g.Options, selected), Multiple: g.Multiple, Urgency: cmp.Or(g.Urgency, "low")}
		case selected >= 2:
			out[index].Ask = &askOffer{Options: selected, Multiple: true, Urgency: "low"}
		}
		place++
	}
	return out
}

// coverageByIssue is each coverage target of writes by its issue.
func coverageByIssue(writes writesFile) map[string]writesCoverage {
	coverage := make(map[string]writesCoverage, len(writes.Coverage))
	for _, c := range writes.Coverage {
		coverage[c.Issue] = c
	}
	return coverage
}

// documentAttrs is the attributes structuredMarkdown gives the typed blocks of a text of d, its
// newest or its live text: each block the id prefix<index> (typedIDs), but a coverage target's spec
// (the issue's primary document, of an issue coverage holds) names its requirement blocks r1, r2,
// ..., each its text of the size production's coverage answers it at (requirementIDs), the blocks
// the serving blocks writeCoverage writes name.
func documentAttrs(coverage map[string]writesCoverage, d writesDocument, artifact *seedArtifact, prefix string) textAttrs {
	if c, ok := coverage[d.Owner]; ok && d.OwnerKind == "issue" && artifact != nil && artifact.Primary {
		return requirementIDs(typedIDs(prefix), c.Requirements)
	}
	return typedIDs(prefix)
}

// requirementIDs names the spec's requirement blocks r1, r2, ..., each the i'th of requirements,
// production's in spec order, whose words are of its text_bytes (0, an old writes.json's, sizes
// them with the rest), and every other typed block as fallback does.
func requirementIDs(fallback textAttrs, requirements []writesRequirement) textAttrs {
	seen := 0
	return func(index int, block writesBlock) (string, int) {
		if block.Type != "requirement" {
			return fallback(index, block)
		}
		seen++
		words := 0
		if seen <= len(requirements) {
			words = requirements[seen-1].TextBytes
		}
		return "#r" + strconv.Itoa(seen), words
	}
}

// madeSpecText is the text writeCoverage uploads as the newest version of a coverage target's
// spec that is no text target: a requirement block of each of requirements, its words of its
// text_bytes (64 bytes of block where an old writes.json gives none), then a paragraph of the rest
// of size, the spec's mean version size, which is raised to what the requirements take.
func madeSpecText(seed string, size int, requirements []writesRequirement) (string, error) {
	blocks := make([]writesBlock, 0, len(requirements)+1)
	held, taken := 16, 0
	for _, r := range requirements {
		blocks = append(blocks, writesBlock{Type: "requirement", Bytes: 64 + r.TextBytes})
		held, taken = held+80+r.TextBytes, taken+64+r.TextBytes
	}
	blocks = append(blocks, writesBlock{Type: "paragraph", Bytes: max(size-taken, 16)})
	return structuredMarkdown(seed, max(size, held), blocks, requirementIDs(typedIDs("t"), requirements))
}

// writeCoverage writes each coverage target's requirements and what serves them. The spec is the
// issue's primary document; where writes.json names it a text target its newest was written with
// its requirement blocks (writeNewest), and otherwise its newest is written here, that many
// requirement blocks at the spec's mean version size (madeSpecText), each block's text of the size
// production's coverage answers it at either way. The check and plan_task blocks serving the
// requirements go into two documents of the issue's first seeded child, which no count of the
// shapes holds, or of the issue itself where it has no child. A plan document is written on the
// issue where production's coverage has one and no document of the shape plays the plan role.
func (w *issueReadsWriter) writeCoverage(ctx context.Context) error {
	documents := map[artifactRef]writesDocument{}
	for _, d := range w.writes.Documents {
		documents[artifactRef{d.OwnerKind, d.Owner, d.Artifact}] = d
	}
	for _, c := range w.writes.Coverage {
		if len(c.Requirements) == 0 {
			continue
		}
		spec, specRef, hasPlan := w.coverageSpec(c.Issue)
		if spec == nil || !spec.TextTarget {
			w.counts["coverage targets with no spec the seed left the newest of (left out)"]++
			continue
		}
		// The requirement blocks the spec's uploaded text holds: every requirement where the writes
		// make the spec here, else the requirement blocks of the newest version writes.json
		// records. A spec production wrote past the census's newest can answer more requirements
		// than that version holds, and a serving block naming a requirement no document holds is
		// refused (pmdoc.CheckBlockPointers), so those requirements get no serving block; the
		// read-back lists that target as moved (coverageMoved).
		held := len(c.Requirements)
		if d, uploaded := documents[specRef]; uploaded {
			held = 0
			for _, b := range d.Newest.Blocks {
				if b.Type == "requirement" {
					held++
				}
			}
			if held < len(c.Requirements) {
				w.counts["coverage requirements the spec's uploaded newest holds no block of (its document moved since the census)"] += len(c.Requirements) - held
			}
		}
		if _, uploaded := documents[specRef]; !uploaded {
			text, err := madeSpecText(specRef.refKey(), int(spec.Bytes/int64(max(spec.Versions, 1))), c.Requirements)
			if err != nil {
				return fmt.Errorf("the spec of %s: %w", c.Issue, err)
			}
			if err := w.upload(ctx, specRef, text, spec.newest()); err != nil {
				return err
			}
		}
		holder, isChild, err := w.coverageHolder(ctx, c.Issue)
		if err != nil {
			return err
		}
		if !isChild {
			w.counts["coverage targets whose serving documents the issue itself holds (a document more than the census)"]++
		}
		var checks, tasks []string
		for index, r := range c.Requirements[:min(held, len(c.Requirements))] {
			// A serving block names the requirement in the form Dispatch writes a block reference
			// (text.CanonicalBlockRef): dispatch://KEY/artifact/<slug>#b-<id>, the seeded slug being
			// the spec's placeholder, so it resolves to KEY/<slug>, the node the block index holds the
			// spec's blocks under (text.TargetID). dispatch://KEY/spec names KEY/spec, which only a
			// document of slug spec holds, and the server refuses a pointer at a block no document
			// holds (pmdoc.CheckBlockPointers).
			serves := "dispatch://" + c.Issue + "/artifact/" + specRef.name + "#b-r" + strconv.Itoa(index+1)
			for n := range r.Checks {
				checks = append(checks, fmt.Sprintf(":::check{#k%d-%d serves=%q surface=\"cli\" run=\"go test ./...\"}\nThe check %d of requirement %d.\n:::", index+1, n+1, serves, n+1, index+1))
			}
			for n := range r.PlanTasks {
				tasks = append(tasks, fmt.Sprintf(":::plan_task{#p%d-%d serves=%q}\nThe task %d of requirement %d.\n:::", index+1, n+1, serves, n+1, index+1))
			}
		}
		if len(checks) > 0 {
			if err := w.upload(ctx, artifactRef{"issue", holder, "coverage-checks-" + strings.ToLower(c.Issue)}, strings.Join(checks, "\n\n")+"\n", 0); err != nil {
				return err
			}
		}
		if c.HasPlan && !hasPlan {
			if err := w.upload(ctx, artifactRef{"issue", c.Issue, "plan.md"}, "The plan.\n", 0); err != nil {
				return err
			}
			w.counts["coverage targets given a plan document the census did not hold"]++
		}
		if len(tasks) > 0 {
			if err := w.upload(ctx, artifactRef{"issue", holder, "coverage-plan-" + strings.ToLower(c.Issue)}, strings.Join(tasks, "\n\n")+"\n", 0); err != nil {
				return err
			}
		}
		w.counts["coverage targets written"]++
	}
	return nil
}

// coverageSpec returns the primary document (spec) of issue from the shapes, its reference, and
// whether the shapes already hold a plan document on the issue.
func (w *issueReadsWriter) coverageSpec(issue string) (spec *seedArtifact, specRef artifactRef, hasPlan bool) {
	for ref, a := range w.artifacts {
		if ref.ownerKind == "issue" && ref.owner == issue {
			if a.Primary {
				spec, specRef = a, ref
			}
			hasPlan = hasPlan || a.Role == "plan"
		}
	}
	return spec, specRef, hasPlan
}

// coverageHolder returns the issue that holds a coverage target's serving documents: its first
// seeded child where it has one (isChild true), and the issue itself otherwise.
func (w *issueReadsWriter) coverageHolder(ctx context.Context, issue string) (holder string, isChild bool, err error) {
	var child string
	if err := w.pool.QueryRow(ctx, `select coalesce((select key from public.issues where parent_key = $1 order by number limit 1), '')`,
		issue).Scan(&child); err != nil {
		return "", false, err
	}
	if child != "" {
		return child, true, nil
	}
	return issue, false, nil
}

// versionPlace is where a's version number stands in the dealing rule of
// dispatch://INFRA-7290/artifact/facts-contract-md §5 (Versions), which seed-issue-shape follows for
// each version it writes and the writes repeat for each version they upload (§6): own is the read
// that names the version with facts of its own (a read giving authors, summary and named, which the
// census gives together); else place is its place, from 0, among the versions from a's first to its
// newest that no such read names, in ascending number (the facts are netted of those reads,
// netReads, so they describe exactly the versions so placed). ok is false where neither stands: a
// has no facts, or the number is outside a's versions.
func versionPlace(a seedArtifact, number int) (own *seedRead, place int, ok bool) {
	owned := map[int]bool{}
	for index, r := range a.Reads {
		if !r.ownFacts() {
			continue
		}
		if r.Number == number {
			return &a.Reads[index], 0, true
		}
		owned[r.Number] = true
	}
	newest := a.newest()
	first := newest - a.Versions + 1
	if a.Facts == nil || number < first || number > newest {
		return nil, 0, false
	}
	for version := first; version < number; version++ {
		if !owned[version] {
			place++
		}
	}
	return nil, place, true
}

// ownFacts says the read names its version with facts of its own (the facts contract §4: then
// summary and named are given, beside its authors), as the seed's VersionRead.ownFacts says it.
func (r seedRead) ownFacts() bool {
	return r.Authors != nil || r.Summary != nil || r.Named != nil
}

// plannedAuthors is the authors a's shape plans for its version number, by the dealing rule of
// dispatch://INFRA-7290/artifact/facts-contract-md §5 (Versions) (versionPlace), so the seed's rule
// can be checked against this one: a version a read names with its own facts takes that read's
// authors, null where they are; every other version takes a's facts' authors groups in their order
// at its place, the first group's n versions first, then the next group's. planned is false where
// versionPlace places it nowhere or the groups run out before its place: the seed then writes what
// it wrote before the facts.
func plannedAuthors(a seedArtifact, number int) (authors []actor, planned bool) {
	own, place, ok := versionPlace(a, number)
	switch {
	case own != nil:
		if own.Authors == nil {
			return nil, true
		}
		return *own.Authors, true
	case !ok:
		return nil, false
	}
	for _, g := range a.Facts.Authors {
		if place < g.N {
			return g.Authors, true
		}
		place -= g.N
	}
	return nil, false
}

// plannedSummary is the summary and the name a's shape plans for its version number, by the
// dealing rule plannedAuthors follows (dispatch://INFRA-7290/artifact/facts-contract-md §5,
// Versions, as the seed's rowFacts deals them): a version a read names with its own facts takes
// that read's (a summary where the read's is true), and every other version, at its place, a
// summary where its place is below the facts' summaries and the name where it is below their named.
// A summary is "Version <number>", the one the seed writes. planned is false where versionPlace
// places the version nowhere: the upload's are kept.
func plannedSummary(a seedArtifact, number int) (summary *string, named, planned bool) {
	own, place, ok := versionPlace(a, number)
	text := "Version " + strconv.Itoa(number)
	switch {
	case own != nil:
		if own.Summary != nil && *own.Summary {
			summary = &text
		}
		return summary, own.Named != nil && *own.Named, true
	case !ok:
		return nil, false, false
	}
	if place < a.Facts.Summaries {
		summary = &text
	}
	return summary, place < a.Facts.Named, true
}

// writeAuthors gives each version of the shapes an upload made (uploaded) the authors its shape
// plans for its number (plannedAuthors), in its row: an upload's authors are its writer's
// credential's (api's bearerSessionActor), which no request body can set
// (dispatch://INFRA-7290/artifact/facts-contract-md §6). A version its shape plans none for keeps
// the upload's.
func (w *issueReadsWriter) writeAuthors(ctx context.Context) error {
	for _, v := range w.uploaded {
		artifact := w.artifacts[v.ref]
		if artifact == nil {
			return fmt.Errorf("version %d of %s: no artifact of the shapes", v.number, v.ref.refKey())
		}
		authors, planned := plannedAuthors(*artifact, v.number)
		if !planned {
			w.counts["uploaded versions whose shape plans no authors (the upload's kept)"]++
			continue
		}
		raw, err := json.Marshal(authors)
		if err != nil {
			return fmt.Errorf("version %d of %s: %w", v.number, v.ref.refKey(), err)
		}
		tag, err := w.pool.Exec(ctx, `update public.artifact_versions set authors = $3::jsonb where artifact_id = $1 and number = $2`,
			w.ids[v.ref], v.number, string(raw))
		if err != nil {
			return fmt.Errorf("version %d of %s: %w", v.number, v.ref.refKey(), err)
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("version %d of %s: no such version on the stack", v.number, v.ref.refKey())
		}
		w.counts["uploaded versions given the authors their shape plans"]++
	}
	return nil
}

// writeSummaries gives each version of the shapes an upload made (uploaded) the summary and the
// name its shape plans for its number (plannedSummary), in its row: an upload makes a version of no
// summary and no name, where the seed would have dealt the version the facts' summaries and names
// (dispatch://INFRA-7290/artifact/facts-contract-md §5, Versions). A version its shape plans none
// for keeps the upload's.
func (w *issueReadsWriter) writeSummaries(ctx context.Context) error {
	for _, v := range w.uploaded {
		artifact := w.artifacts[v.ref]
		if artifact == nil {
			return fmt.Errorf("version %d of %s: no artifact of the shapes", v.number, v.ref.refKey())
		}
		summary, named, planned := plannedSummary(*artifact, v.number)
		if !planned {
			w.counts["uploaded versions whose shape plans no summary and name (the upload's kept)"]++
			continue
		}
		tag, err := w.pool.Exec(ctx, `update public.artifact_versions set summary = $3, named = $4 where artifact_id = $1 and number = $2`,
			w.ids[v.ref], v.number, summary, named)
		if err != nil {
			return fmt.Errorf("version %d of %s: %w", v.number, v.ref.refKey(), err)
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("version %d of %s: no such version on the stack", v.number, v.ref.refKey())
		}
		w.counts["uploaded versions given the summary and the name their shape plans"]++
	}
	return nil
}

// unhashedLatestReviewStatement is each document of $1 whose latest review (docs.ReviewOrder, the
// one every read answers as its approval) holds no hash.
const unhashedLatestReviewStatement = `
	select artifact_id::text from (
		select distinct on (artifact_id) artifact_id, content_sha256 from public.artifact_reviews
		where artifact_id = any($1::uuid[]) order by artifact_id, ` + docs.ReviewOrder + `) latest
	where content_sha256 is null`

// writeReviewHashes gives each review the hash of the version it names, where that version now
// holds text, after every upload, through the fill every Dispatch boot runs
// (docs.FillReviewContentHashes, the one writer of a review's hash beside docs.QueueReview that
// api's TestOnlyQueueReviewWritesReviews allows). The seed writes a document's reviews after its
// versions, and the insert trigger (artifact_review_content_sha256_insert) hashes the Markdown of
// the version a review names; but the seed leaves a text target's newest version, and a coverage
// target's spec's, to an upload of the writes, so a review of that version found no row and holds
// no hash. The fill hashes it now (source backfill; the skeleton keeps content_sha256_source as a
// string, so backfill stands for production's insert), as a stack boot would within its 30 s bound,
// and production's boots have. A document whose latest review production hashed
// (facts.approval.latest.sha256) and whose latest review still holds no hash fails the step, named:
// the version that review names was not written.
func (w *issueReadsWriter) writeReviewHashes(ctx context.Context) error {
	refs := map[string]artifactRef{}
	for ref, a := range w.artifacts {
		if a.Facts == nil || a.Facts.Approval == nil || a.Facts.Approval.Latest == nil || !a.Facts.Approval.Latest.SHA256 {
			continue
		}
		id, ok := w.ids[ref]
		if !ok {
			return fmt.Errorf("%s: no such artifact on the stack", ref.refKey())
		}
		refs[id] = ref
	}
	if len(refs) == 0 {
		return nil
	}
	ids := slices.Collect(maps.Keys(refs))
	fill, err := docs.FillReviewContentHashes(ctx, w.pool)
	if err != nil {
		return err
	}
	w.counts["reviews given the hash of the version they name (backfill)"] += fill.Filled
	rows, err := w.pool.Query(ctx, unhashedLatestReviewStatement, ids)
	if err != nil {
		return err
	}
	var unhashed []string
	var id string
	if _, err := pgx.ForEachRow(rows, []any{&id}, func() error {
		unhashed = append(unhashed, refs[id].refKey())
		return nil
	}); err != nil {
		return err
	}
	if len(unhashed) > 0 {
		slices.Sort(unhashed)
		return fmt.Errorf("the latest review of %s, which production hashed, holds no hash: the version it names was not written",
			strings.Join(unhashed, ", "))
	}
	return nil
}

// writeAskStates gives each ask of an uploaded document's ask block (asked) the state the capture
// read of the ask block at its place, in the stack's database
// (dispatch://INFRA-7290/artifact/facts-contract-md §6). The settlement makes those asks after the
// upload commits (docs' createAskBlock), so it reads the database each second, askWait in all,
// until a document holds an ask of each of its ask blocks (block_artifact_id the document,
// block_id the block's), and then sets its asks (setAskStates). A document whose asks are not all
// made in time fails the step, naming it.
func (w *issueReadsWriter) writeAskStates(ctx context.Context) error {
	pending := w.asked
	deadline := time.Now().Add(w.askWait)
	for len(pending) > 0 {
		made, err := w.blockAsksMade(ctx, pending)
		if err != nil {
			return err
		}
		var waiting []askedDocument
		for _, d := range pending {
			if slices.ContainsFunc(d.blocks, func(block string) bool { return !made[d.id][block] }) {
				waiting = append(waiting, d)
				continue
			}
			if err := w.setAskStates(ctx, d); err != nil {
				return fmt.Errorf("%s: %w", d.ref.refKey(), err)
			}
		}
		if pending = waiting; len(pending) == 0 {
			break
		}
		if !time.Now().Before(deadline) {
			names := make([]string, len(pending))
			for index, d := range pending {
				names[index] = d.ref.refKey()
			}
			return fmt.Errorf("after %s the settlement has made no ask of some ask block of %s", w.askWait, strings.Join(names, ", "))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return nil
}

// blockAsksMade is, by document id, the ids of the blocks of documents an ask names.
func (w *issueReadsWriter) blockAsksMade(ctx context.Context, documents []askedDocument) (map[string]map[string]bool, error) {
	ids := make([]string, len(documents))
	for index, d := range documents {
		ids[index] = d.id
	}
	rows, err := w.pool.Query(ctx, `select block_artifact_id::text, block_id from public.asks
		where block_artifact_id = any($1::text[]::uuid[]) and block_id is not null`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	made := map[string]map[string]bool{}
	for rows.Next() {
		var document, block string
		if err := rows.Scan(&document, &block); err != nil {
			return nil, err
		}
		if made[document] == nil {
			made[document] = map[string]bool{}
		}
		made[document][block] = true
	}
	return made, rows.Err()
}

// answerAskStatement answers the ask of block $2 of document $1 as $3, selecting its first $4
// options, with the words $5 (null for none), at $6, clearing its node so the row decides.
const answerAskStatement = `
	update public.asks a set state = 'answered', resolution = null, node_kind = null, node_address = null,
		answer = jsonb_build_object('user', $3::text, 'text', $5::text, 'at', $6::text, 'selected', (
			select coalesce(jsonb_agg(o.option->'label' order by o.place), '[]'::jsonb)
			from jsonb_array_elements(case jsonb_typeof(a.options) when 'array' then a.options else '[]'::jsonb end)
				with ordinality o(option, place)
			where o.place <= $4))
	where a.block_artifact_id = $1::uuid and a.block_id = $2`

// resolveAskStatement resolves the ask of block $2 of document $1 for the reason $3, by the actor
// $4, at $5, clearing its node so the row decides.
const resolveAskStatement = `
	update public.asks set state = 'resolved', answer = null, node_kind = null, node_address = null,
		resolution = jsonb_build_object('kind', 'resolved', 'reason', $3::text, 'actor', $4::jsonb, 'at', $5::text)
	where block_artifact_id = $1::uuid and block_id = $2`

// setAskStates sets, in one transaction, the ask of each of d's ask blocks to the state the
// capture read of the ask block at its place: answered, its answer by person-<n>@example.com
// selecting the first of the ask's options, as many as production's answer selected, with words
// where it had words; or resolved, its resolution of kind resolved by the writes' session. Each
// one set has its node_kind and node_address cleared, so its row decides what every read answers
// of it (api's askNodeStateOf, docs' loadAskBlocks). An open one, one of no state (a block no ask
// indexed in production) and one the capture read none of stay open. Each state set is counted.
func (w *issueReadsWriter) setAskStates(ctx context.Context, d askedDocument) error {
	at := time.Now().UTC().Format(time.RFC3339Nano)
	resolver, err := json.Marshal(sessionActor(writesActor))
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		for place, block := range d.blocks[:min(len(d.blocks), len(d.asks))] {
			ask := d.asks[place]
			counted := "uploaded ask blocks' asks set " + ask.State
			var statement string
			var args []any
			switch ask.State {
			case "answered":
				var words *string
				if ask.Answer {
					words = new("The answer of the load run's writes.")
				}
				statement, args = answerAskStatement, []any{d.id, block, fmt.Sprintf("person-%d@example.com", w.counts[counted]+1), ask.Selected, words, at}
			case "resolved":
				statement, args = resolveAskStatement, []any{d.id, block, "Resolved by the load run's writes.", string(resolver), at}
			default:
				continue
			}
			tag, err := tx.Exec(ctx, statement, args...)
			if err != nil {
				return fmt.Errorf("the ask of block %s: %w", block, err)
			}
			if tag.RowsAffected() != 1 {
				return fmt.Errorf("%d asks of block %s, want 1", tag.RowsAffected(), block)
			}
			w.counts[counted]++
		}
		return nil
	})
}

// writeBlockAskFacts gives each ask of an uploaded ask block whose block took a census ask group
// (asked, the shape's block_asks) what the group holds of production's ask and no upload can set,
// in the stack's database, in one transaction for each document
// (dispatch://INFRA-7290/artifact/facts-contract-md §6): its author, the group's author actor (the
// upload's, the writes' session, stays where the group's is null); where the group is edited, an
// edit a minute after the ask's creation; and the group's replies in its thread, comments of its
// issue naming it, a minute apart after its creation, the last by the group's last reply actor in
// the group's last turn and the rest by the writes' session in no turn, as the seed writes a
// thread (seed-issue-shape's replyThread and queueReplies). So the read answers the ask's author,
// its edited_at and its last_reply as production's. The census counted those replies among the
// issue's own comments, which the seed wrote as comments of their own, since it wrote no ask to
// hold them (own_comments less its asks' replies): each reply is one of those comments, the oldest
// first, made the ask's, so the issue's comment count stays the census's, and a reply past them is
// written anew. Each fact written is counted.
func (w *issueReadsWriter) writeBlockAskFacts(ctx context.Context) error {
	writer, err := json.Marshal(sessionActor(writesActor))
	if err != nil {
		return err
	}
	for _, d := range w.asked {
		if !slices.ContainsFunc(d.groups, func(g *seedAskGroup) bool { return g != nil }) {
			continue
		}
		if err := pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
			for place, block := range d.blocks[:min(len(d.blocks), len(d.groups))] {
				if g := d.groups[place]; g != nil {
					if err := w.writeBlockAskFactsOf(ctx, tx, d.id, block, g, string(writer)); err != nil {
						return fmt.Errorf("the ask of block %s: %w", block, err)
					}
				}
			}
			return nil
		}); err != nil {
			return fmt.Errorf("%s: %w", d.ref.refKey(), err)
		}
	}
	return nil
}

// writeBlockAskFactsOf writes, in tx, what g gives the ask of block of document (writeBlockAskFacts),
// writer the writes' session as an actor's JSON.
func (w *issueReadsWriter) writeBlockAskFactsOf(ctx context.Context, tx pgx.Tx, document, block string, g *seedAskGroup, writer string) error {
	var author *string
	if g.Author != nil {
		encoded, err := json.Marshal(g.Author)
		if err != nil {
			return err
		}
		author = new(string(encoded))
	}
	var ask string
	var issue *string
	var created time.Time
	if err := tx.QueryRow(ctx, `
		update public.asks set author = coalesce($3::jsonb, author),
			edited_at = case when $4 then created_at + interval '1 minute' else edited_at end
		where block_artifact_id = $1::uuid and block_id = $2
		returning id::text, issue_key, created_at`, document, block, author, g.Edited).Scan(&ask, &issue, &created); err != nil {
		return err
	}
	if author != nil {
		w.counts["uploaded ask blocks' asks given their group's author"]++
	}
	if g.Edited {
		w.counts["uploaded ask blocks' asks given their group's edit"]++
	}
	if g.Replies <= 0 {
		return nil
	}
	if issue == nil {
		return errors.New("the ask is no issue's, so its group's replies have no issue to be comments of")
	}
	authors, bodies, turns, ats := make([]string, g.Replies), make([]string, g.Replies), make([]*string, g.Replies), make([]time.Time, g.Replies)
	for k := range g.Replies {
		authors[k], bodies[k], ats[k] = writer, fmt.Sprintf("Reply %d to the ask of block %s.", k+1, block), created.Add(time.Duration(k+1)*time.Minute)
	}
	last := g.Replies - 1
	turns[last] = g.LastTurn
	if g.LastReply != nil {
		encoded, err := json.Marshal(g.LastReply)
		if err != nil {
			return err
		}
		authors[last] = string(encoded)
	}
	rows, err := tx.Query(ctx, `
		select id::text from public.comments
		where issue_key = $1 and ask_id is null and reply_to is null and anchor is null and deleted_at is null
		order by created_at, id limit $2`, *issue, g.Replies)
	if err != nil {
		return err
	}
	own, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	made := len(own)
	if made > 0 {
		if _, err := tx.Exec(ctx, `
			update public.comments c set ask_id = $1::uuid, author = r.author::jsonb, body = r.body, turn = r.turn, created_at = r.at
			from unnest($2::text[], $3::text[], $4::text[], $5::text[], $6::timestamptz[]) r(id, author, body, turn, at)
			where c.id = r.id::uuid`, ask, own, authors[:made], bodies[:made], turns[:made], ats[:made]); err != nil {
			return fmt.Errorf("make the issue's own comments its replies: %w", err)
		}
	}
	if made < g.Replies {
		if _, err := tx.Exec(ctx, `
			insert into public.comments (issue_key, author, body, ask_id, turn, created_at)
			select $1, r.author::jsonb, r.body, $2::uuid, r.turn, r.at
			from unnest($3::text[], $4::text[], $5::text[], $6::timestamptz[]) r(author, body, turn, at)`,
			*issue, ask, authors[made:], bodies[made:], turns[made:], ats[made:]); err != nil {
			return fmt.Errorf("write its replies past the issue's own comments: %w", err)
		}
	}
	w.counts["uploaded ask blocks' asks' replies made of their issue's own comments"] += made
	w.counts["uploaded ask blocks' asks' replies written past their issue's own comments"] += g.Replies - made
	return nil
}

// itemIndexWorkers is how many items writeItemIndex indexes at a time, and itemIndexPasses how
// many times at most it lists the items of a kind still owed their index.
const (
	itemIndexWorkers = 8
	itemIndexPasses  = 3
)

// itemIndexKinds is each item kind writeItemIndex indexes, with its block-state table and that
// table's item column (refs' itemTables).
var itemIndexKinds = []struct {
	kind          refs.ItemKind
	state, column string
}{
	{refs.ItemComment, "comment_block_state", "comment_id"},
	{refs.ItemMessage, "message_block_state", "message_id"},
	{refs.ItemAsk, "ask_block_state", "ask_id"},
}

// writeItemIndex indexes the blocks of every comment, message and ask of the stack still owed
// that index, by the writer production's server indexes such an item with: its block-index duty's
// (docs' ReconcileBlockIndex, refs.IndexOwedItemBlocks, each item in a transaction of its own
// under its owner's lock). Every item of production's is indexed. A read answers an ask's
// revision, and the id of each of its options and of its answer, only once its parts are indexed
// (api's attachAskPartIDs; model.Ask.Revision is zero, and left out, before). The seed writes an
// item's row alone, which the insert triggers (comments_, messages_ and asks_item_blocks_owed)
// leave owed, and loadgen seed-finish waits for no item's index, so the stack's duty, 200 items a
// tick oldest first, still owed 137,572 comments, messages and asks at rehearsal 9's read-back, a
// seeded open ask of PRJD-4 among them, and would index the rest inside the timed windows; and
// setAskStates' answers owe the asks they answer again. It indexes, itemIndexWorkers at a time,
// every item of each kind owed when it lists them, and lists them again until none is owed; an
// item still owed after itemIndexPasses lists fails the step. The items it indexed, and those the
// stack's duty indexed first, are counted by kind.
func (w *issueReadsWriter) writeItemIndex(ctx context.Context) error {
	origins := text.NewOrigins(w.api.base)
	for _, k := range itemIndexKinds {
		for pass := 0; ; pass++ {
			rows, err := w.pool.Query(ctx, `select `+k.column+`::text from public.`+k.state+` where owed_at is not null order by owed_at, `+k.column)
			if err != nil {
				return err
			}
			owed, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			if len(owed) == 0 {
				break
			}
			if pass == itemIndexPasses {
				return fmt.Errorf("%d %ss are still owed their blocks' index after %d passes, %s among them", len(owed), k.kind, itemIndexPasses, owed[0])
			}
			var indexed, before atomic.Int64
			g, gctx := errgroup.WithContext(ctx)
			g.SetLimit(itemIndexWorkers)
			for _, id := range owed {
				g.Go(func() error {
					done, err := refs.IndexOwedItemBlocks(gctx, w.pool, refs.OwedItemBlock{Kind: k.kind, ID: id}, origins)
					if err != nil {
						return fmt.Errorf("index the blocks of %s %s: %w", k.kind, id, err)
					}
					if done {
						indexed.Add(1)
					} else {
						before.Add(1)
					}
					return nil
				})
			}
			err = g.Wait()
			w.counts[string(k.kind)+"s whose blocks the writes indexed"] += int(indexed.Load())
			w.counts[string(k.kind)+"s owed their blocks' index that the stack indexed first"] += int(before.Load())
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// writeSteps writes each steps target's plan and step rows through the daemon's routes, as the
// project's Legion daemon writes them under the shared token: one plan of the tasks production's
// plan holds, in order, each with exactly the steps that plan gives it (planned) and its needs, and
// none for an issue whose plan holds no task; and each step row of every task, with its answers and
// its report text of its size; a rated step's rating, with a reason of its rating_reason's size
// (words, at most the reason's limit, contracts.PlanReasonMax), through the rating route (api's
// putIssueStepRating). A task the steps read answers no planned of is one production's plan does
// not hold (model.StepTask), so it has step rows alone.
func (w *issueReadsWriter) writeSteps(ctx context.Context) error {
	for _, s := range w.writes.Steps {
		project, _, _ := strings.Cut(s.Issue, "-")
		actor := sessionActor(replayDaemonPrefix + project)
		generation := int64(1)
		tasks := make([]map[string]any, 0, len(s.Tasks))
		for _, t := range s.Tasks {
			if t.Plan != nil {
				generation = t.Plan.Generation
			}
			if len(t.Planned) == 0 {
				w.counts["tasks production's plan does not hold (step rows alone)"]++
				continue
			}
			task := map[string]any{"id": t.Task, "steps": t.Planned}
			if t.Needs != nil {
				task["needs"] = *t.Needs
			}
			tasks = append(tasks, task)
		}
		if len(tasks) > 0 {
			plan := uuid.NewSHA1(uuid.NameSpaceURL, []byte("issue-reads-plan/"+s.Issue)).String()
			res := w.api.callRetry(ctx, "PUT", "/api/v1/issues/"+url.PathEscape(s.Issue)+"/plans/"+plan, who{},
				map[string]any{"actor": actor, "generation": generation, "source": "default", "tasks": tasks})
			if !res.ok() {
				return fmt.Errorf("the plan of %s: %d %s", s.Issue, res.status, trunc(res.body))
			}
		}
		for _, t := range s.Tasks {
			for index, step := range t.Steps {
				body := map[string]any{"actor": actor, "task": t.Task, "step": step.Step, "kind": step.Kind, "role": step.Role,
					"generation": step.Generation}
				for name, value := range map[string]string{"type": step.Type, "agent": step.Agent, "session": step.Session,
					"model": step.Model, "result": step.Result} {
					if value != "" {
						body[name] = value
					}
				}
				if step.StartedAt != nil {
					body["started_at"] = step.StartedAt
				}
				if step.EndedAt != nil {
					body["ended_at"] = step.EndedAt
				}
				if step.ReturnedTo != nil {
					body["returned_to"] = *step.ReturnedTo
				}
				if step.Report != nil && step.Report.Bytes > 0 {
					// A step's report is the id of the handoff its run's completion named (a uuid,
					// the 36 bytes production's held): one of the run's own, as its id is.
					body["report"] = uuid.NewSHA1(uuid.NameSpaceURL, []byte(fmt.Sprintf("issue-reads-report/%s/%s/%d", s.Issue, t.Task, index))).String()
				}
				if step.Answers != nil {
					answers := make([]map[string]any, len(*step.Answers))
					for at, answer := range *step.Answers {
						answers[at] = map[string]any{"model": answer.Model, "calls": answer.Calls}
					}
					body["answers"] = answers
				}
				id := uuid.NewSHA1(uuid.NameSpaceURL, []byte(fmt.Sprintf("issue-reads-step/%s/%s/%d", s.Issue, t.Task, index))).String()
				res := w.api.callRetry(ctx, "PUT", "/api/v1/issues/"+url.PathEscape(s.Issue)+"/steps/"+id, who{}, body)
				if !res.ok() {
					return fmt.Errorf("step %d of task %s of %s: %d %s", step.Step, t.Task, s.Issue, res.status, trunc(res.body))
				}
				w.counts["step rows written"]++
				if step.Rating == nil {
					continue
				}
				reason := 1
				if step.RatingReason != nil {
					reason = min(max(step.RatingReason.Bytes, 1), contracts.PlanReasonMax)
				}
				body["rating"] = *step.Rating
				body["rating_reason"] = newFillerWords(fmt.Sprintf("issue-reads-rating/%s/%s/%d", s.Issue, t.Task, index)).text(reason)
				res = w.api.callRetry(ctx, "PUT", "/api/v1/issues/"+url.PathEscape(s.Issue)+"/steps/"+id+"/rating", who{}, body)
				if !res.ok() {
					return fmt.Errorf("the rating of step %d of task %s of %s: %d %s", step.Step, t.Task, s.Issue, res.status, trunc(res.body))
				}
				w.counts["step ratings written"]++
			}
		}
	}
	return nil
}

// scratchProject holds the documents whose stored history a live state is made from.
const scratchProject = sourcesProject

// writeLive stores, for each text target whose live text production answered as an older
// version or as none, a live state of text of the live structure (runIssueReadsWrites says how),
// a coverage target's spec's with its requirement blocks as its newest's (documentAttrs), and then
// moves the asks its newest's upload made to the live text's ask blocks (liveAsks).
func (w *issueReadsWriter) writeLive(ctx context.Context) error {
	if err := w.ensureScratchProject(ctx); err != nil {
		return err
	}
	coverage := coverageByIssue(w.writes)
	asked := make(map[artifactRef]askedDocument, len(w.asked))
	for _, d := range w.asked {
		asked[d.ref] = d
	}
	for _, d := range w.writes.Documents {
		if !d.storesLive() {
			continue
		}
		ref := artifactRef{d.OwnerKind, d.Owner, d.Artifact}
		target := w.ids[ref]
		var older int
		switch d.Live.Matches {
		case "older":
			older = d.Newest.Number - d.Live.Distance
			if d.Live.Distance < 1 || older < 1 {
				return fmt.Errorf("%s: live text %d versions below the newest, %d", ref.refKey(), d.Live.Distance, d.Newest.Number)
			}
		case "none":
		default:
			return fmt.Errorf("%s: live text matches %q, not newest, older or none", ref.refKey(), d.Live.Matches)
		}
		size, blocks := d.Live.Bytes, d.Live.Blocks
		if size == 0 {
			size, blocks = d.Newest.Bytes, d.Newest.Blocks
		}
		text, err := structuredMarkdown(ref.refKey()+" live", size, blocks, documentAttrs(coverage, d, w.artifacts[ref], "l"))
		if err != nil {
			return fmt.Errorf("%s: %w", ref.refKey(), err)
		}
		scratch := d.liveScratch()
		if err := w.upload(ctx, scratch, text, 0); err != nil {
			return err
		}
		if newest, held := asked[ref]; held {
			if err := w.liveAsks(ctx, newest, askBlockIDs(text)); err != nil {
				return fmt.Errorf("%s: %w", ref.refKey(), err)
			}
		}
		if err := w.copyLiveState(ctx, scratch.refKey(), target, older); err != nil {
			return fmt.Errorf("%s: %w", ref.refKey(), err)
		}
		w.counts["live states stored directly ("+d.Live.Matches+")"]++
	}
	return nil
}

// liveAsks points the asks the upload of d's newest made of its ask blocks (d.blocks, in document
// order, set by writeAskStates) at live, the ask blocks of the live text writeLive stored, in
// document order: the k'th ask at the k'th block. Docs' text read reads an ask block's ask by the
// ask's (block_artifact_id, block_id) (readBlockAsks), so a live ask block no ask names reads no
// state, and on a closed issue reads resolved. An ask block of the live text past the asks stays
// unindexed, and an ask past the live text's ask blocks stays on its block. asks_block_id_unique
// keeps (block_artifact_id, block_id) unique, so in one transaction each ask first takes an id
// of its own block's that no ask block holds, then its live block's, and a live block another ask
// already names fails the move.
func (w *issueReadsWriter) liveAsks(ctx context.Context, d askedDocument, live []string) error {
	n := min(len(d.blocks), len(live))
	if n > 0 {
		const moving = "loadgen-moving:"
		if err := pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `update public.asks set block_id = $3::text || block_id where block_artifact_id = $1::uuid and block_id = any($2::text[])`,
				d.id, d.blocks[:n], moving)
			if err != nil {
				return fmt.Errorf("take the asks off the newest's ask blocks: %w", err)
			}
			if int(tag.RowsAffected()) != n {
				return fmt.Errorf("%d asks of the newest's %d first ask blocks, want one of each", tag.RowsAffected(), n)
			}
			tag, err = tx.Exec(ctx, `update public.asks a set block_id = m.live from unnest($2::text[], $3::text[]) as m(newest, live)
				where a.block_artifact_id = $1::uuid and a.block_id = $4::text || m.newest`, d.id, d.blocks[:n], live[:n], moving)
			if err != nil {
				return fmt.Errorf("point the asks at the live text's ask blocks: %w", err)
			}
			if int(tag.RowsAffected()) != n {
				return fmt.Errorf("%d asks pointed at the live text's %d first ask blocks, want one of each", tag.RowsAffected(), n)
			}
			return nil
		}); err != nil {
			return err
		}
		w.counts["live texts' ask blocks given the newest's asks"] += n
	}
	if past := len(live) - n; past > 0 {
		w.counts["live texts' ask blocks past the newest's asks (unindexed)"] += past
	}
	return nil
}

// ensureScratchProject creates the scratch documents' project where the seed made none.
func (w *issueReadsWriter) ensureScratchProject(ctx context.Context) error {
	var held bool
	if err := w.pool.QueryRow(ctx, `select exists (select 1 from public.projects where key = $1)`, scratchProject).Scan(&held); err != nil {
		return err
	}
	if held {
		return nil
	}
	res := w.api.callRetry(ctx, "POST", "/api/v1/projects", who{person: seedPerson},
		map[string]any{"key": scratchProject, "name": "Issue-read run sources"})
	if !res.ok() {
		return fmt.Errorf("create project %s: %d %s", scratchProject, res.status, trunc(res.body))
	}
	return nil
}

// copyLiveState gives the document target the stored history of the document at scratch, under
// target's advisory lock (docs' lockDocumentRoom), and announces the change as docs announces a
// rebuild's. Where older is a version number, that version's row first takes the markdown the
// scratch document's upload stored, the text its live state renders. Replacement updates are
// numbered above the target's old head, as docs' RebuildTx numbers its seed, so resident rooms
// detect a replaced history even when the two histories originally had the same update numbers.
// The same transaction owes the target its canonical document index (oweLiveStateIndexStatement),
// which indexLive then writes.
func (w *issueReadsWriter) copyLiveState(ctx context.Context, scratch, target string, older int) error {
	tx, err := w.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var source, stored string
	if err := tx.QueryRow(ctx, `
		select a.id::text, v.markdown from public.artifacts a
		join public.artifact_versions v on v.artifact_id = a.id
		where a.ref_key = $1 order by v.number desc limit 1`, scratch).Scan(&source, &stored); err != nil {
		return fmt.Errorf("read the scratch document %s: %w", scratch, err)
	}
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext($1))`, target); err != nil {
		return err
	}
	var head int64
	if err := tx.QueryRow(ctx, `select greatest(
		coalesce((select max(version) from public.doc_updates where artifact_id = $1), 0),
		coalesce((select ceiling from public.doc_checkpoints where artifact_id = $1), 0))`, target).Scan(&head); err != nil {
		return err
	}
	if older > 0 {
		tag, err := tx.Exec(ctx, `update public.artifact_versions set markdown = $3 where artifact_id = $1 and number = $2 and markdown is not null`,
			target, older, stored)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("version %d holds no Markdown to make the live text", older)
		}
	}
	batch := &pgx.Batch{}
	for _, table := range []string{"doc_updates", "doc_checkpoints", "doc_snapshots", "doc_compaction_owed"} {
		batch.Queue(`delete from public.`+table+` where artifact_id = $1`, target)
	}
	batch.Queue(`insert into public.doc_updates (artifact_id, version, update, content_changed)
		select $1, $3::bigint + row_number() over (order by version), update, content_changed
		from public.doc_updates where artifact_id = $2`, target, source, head)
	batch.Queue(`select pg_notify('dispatch_doc_head', json_build_object('r', $1::text, 'v',
		(select coalesce(max(version), 0) from public.doc_updates where artifact_id = $1::uuid), 'p', 'loadgen')::text),
		pg_notify('dispatch_doc_changed', $1::text)`, target)
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, oweLiveStateIndexStatement, target, refs.BlockIndexMarkingRule); err != nil {
		return fmt.Errorf("owe document %s a block index: %w", target, err)
	}
	return tx.Commit(ctx)
}

// oweLiveStateIndexStatement is docs' oweDocumentIndexStatement, which docs keeps unexported and a
// measured head's server must not change: on document $1, at the marking rule $2, a null version
// and the server's own mark (store_owed_at, store_owed_rule), a mark already standing keeping its
// time and the higher of its rule and $2 (refs.OwedRuleKept).
var oweLiveStateIndexStatement = `
	insert into document_block_versions (artifact_id, store_owed_at, store_owed_rule)
	select id, now(), $2::integer from artifacts where id = $1::uuid
	on conflict (artifact_id) do update set version = null,
		store_owed_at = coalesce(document_block_versions.store_owed_at, excluded.store_owed_at),
		store_owed_rule = ` + refs.OwedRuleKept("document_block_versions", "excluded.store_owed_rule") + `
`

// indexLive writes the block index of each live state writeLive stored (indexLiveState), which
// drains the debt copyLiveState owed. The server's block-index duty indexes a document only from
// text its latest version holds (docs' indexOwedDocument), and a live state that is an older
// version or none is not that text, so the duty leaves such a document owed.
func (w *issueReadsWriter) indexLive(ctx context.Context) error {
	for _, d := range w.writes.Documents {
		if !d.storesLive() {
			continue
		}
		ref := artifactRef{d.OwnerKind, d.Owner, d.Artifact}
		if err := w.indexLiveState(ctx, d.liveScratch().refKey(), w.ids[ref]); err != nil {
			return fmt.Errorf("%s: %w", ref.refKey(), err)
		}
		w.counts["live states' block index written"]++
	}
	return nil
}

// indexLiveState indexes the live state of document target at its latest version, as docs'
// block-index pass indexes a document's live rendering (indexStoredVersion), with the pieces refs
// exports. Its text and blocks are the text read's with blocks=true, one tree, held to the
// markdown the upload of scratch stored, so they are the rendering of the copied state and the
// blocks whose ids that state holds. Under the owner's lock it reads what the pass reads beside
// them (the version's record, its mentions, its block pointers and its typed facts), indexes
// them through refs.IndexBlocks, whose revision fence clears the debt, reconciles the document's
// references with their excerpts, settling the forms queues, and states what the index states
// under the event that recorded the version. No write of target introduced a block of a history
// copied into it and no index stated one there, so docs' blockAuthors names no author of its
// typed blocks, and neither does this. A live state that holds a mention is refused: the
// references.published event a pass appends for one is the server's to append.
func (w *issueReadsWriter) indexLiveState(ctx context.Context, scratch, target string) error {
	res := w.api.callRetry(ctx, "GET", "/api/v1/artifacts/"+url.PathEscape(target)+"/text?blocks=true", who{}, nil)
	if !res.ok() {
		return fmt.Errorf("read the live text: %d %s", res.status, trunc(res.body))
	}
	var live struct {
		Markdown string                `json:"markdown"`
		Blocks   []model.ArtifactBlock `json:"blocks"`
	}
	if err := json.Unmarshal(res.body, &live); err != nil {
		return fmt.Errorf("read the live text: %w", err)
	}
	tx, err := w.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var issueKey *string
	if err := tx.QueryRow(ctx, `select issue_key from public.artifacts where id = $1`, target).Scan(&issueKey); err != nil {
		return fmt.Errorf("read the document's owner: %w", err)
	}
	if err := store.LockOwner(ctx, tx, *store.OwnerOf(issueKey, &target)); err != nil {
		return err
	}
	var stored string
	if err := tx.QueryRow(ctx, `
		select v.markdown from public.artifacts a
		join public.artifact_versions v on v.artifact_id = a.id
		where a.ref_key = $1 order by v.number desc limit 1`, scratch).Scan(&stored); err != nil {
		return fmt.Errorf("read the scratch document %s: %w", scratch, err)
	}
	if live.Markdown != stored {
		return fmt.Errorf("the text read answers %d bytes, not the %d bytes of the live state %s stored", len(live.Markdown), len(stored), scratch)
	}
	var version int
	var versionAt time.Time
	var owed bool
	if err := tx.QueryRow(ctx, `
		select v.number, v.created_at, b.version is null from public.document_block_versions b
		join lateral (
			select number, created_at from public.artifact_versions
			where artifact_id = b.artifact_id and markdown is not null
			order by number desc limit 1
		) v on true
		where b.artifact_id = $1`, target).Scan(&version, &versionAt, &owed); err != nil {
		return fmt.Errorf("read the block index the live state owes: %w", err)
	}
	if !owed {
		return errors.New("the live state owes no block index: another writer indexed the document after writeLive stored it")
	}
	origins := text.NewOrigins(w.api.base)
	record, err := refs.ReadIndexedVersion(ctx, tx, target, version)
	if err != nil {
		return err
	}
	located := refs.NewReader(ctx, tx, record.Writer, "artifact", target, origins).Mentions(live.Markdown)
	if len(located) > 0 {
		return fmt.Errorf("the live state holds %d mentions, whose references.published event only the server appends", len(located))
	}
	var tree *pmdoc.Node
	var pointers []refs.Pointer
	if len(live.Blocks) > 0 && (pmdoc.HasLinkKinds() || refs.HoldsTypedBlocks(live.Blocks)) {
		if tree, err = pmdoc.ParseRendering(live.Markdown); err != nil {
			return fmt.Errorf("read the live text back: %w", err)
		}
		for _, p := range pmdoc.BlockPointers(tree) {
			pointers = append(pointers, refs.Pointer{Block: p.Block, BlockType: p.BlockType, Kind: p.Attribute, Target: p.Target, Targets: p.Targets})
		}
	}
	typed, err := refs.DecisionFacts(ctx, tx, target, record, live.Blocks, tree, pointers, refs.TypedSources{
		Authors: func([]string) (map[string]model.Actor, error) { return nil, nil },
		Shown: func(ids []string) (map[string]refs.ShownAsk, error) {
			return nil, fmt.Errorf("the live state holds a reading in the ask blocks %q, which the writes never write", ids)
		},
	})
	if err != nil {
		return err
	}
	form, err := versions.ReadFormIn(ctx, tx, "public")
	if err != nil {
		return fmt.Errorf("read the version form of the database: %w", err)
	}
	_, won, stated, err := refs.IndexBlocks(ctx, tx, form, target, version, versionAt, live.Markdown, live.Blocks, located, pointers, origins, typed)
	if err != nil {
		return fmt.Errorf("index version %d's live state: %w", version, err)
	}
	if !won {
		return fmt.Errorf("the revision fence refused version %d's live state", version)
	}
	replacement, err := refs.PlanReplace(ctx, tx, "artifact", target, text.Refs(located), &versionAt)
	if err != nil {
		return err
	}
	excerpts := refs.MentionExcerpts(live.Markdown, live.Blocks, located, origins)
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		replacement.SettlingForms().QueueWithExcerpts(b, version, excerpts)
		refs.QueueRecordExcerpts(b, target, version, excerpts)
		return nil
	}); err != nil {
		return err
	}
	event := graphstore.NoEvent
	switch err := tx.QueryRow(ctx, versionEventStatement, issueKey, target, target, strconv.Itoa(version), version == 1).Scan(&event); {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return fmt.Errorf("read the event that recorded version %d: %w", version, err)
	}
	if err := graphstore.Caused(ctx, tx, stated, event); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// versionEventStatement is docs' versionEventID, which docs keeps unexported: the newest event
// that recorded version $4 of document $2 (by its text, $3) of issue $1, its artifact.version
// event, or for the first version ($5) its artifact.created event or, for an issue's primary
// document, the issue.created event.
const versionEventStatement = `
	select id from public.events
	where (issue_key = $1 or artifact_id = $2::uuid)
	  and (type = 'artifact.version' and payload->>'artifact_id' = $3 and payload->'version'->>'number' = $4
	       or $5 and type = 'artifact.created' and payload->'artifact'->>'id' = $3
	       or $5 and type = 'issue.created' and issue_key = $1
	          and exists (select 1 from public.artifacts a where a.id = $2::uuid and a.is_primary))
	order by id desc
	limit 1`

// readTargets reads every seeded issue and artifact back from the stack's API: each issue the
// shapes name, and each owner's artifacts from its v2 list, page by page, under a person's
// credential for a session's, which its list needs; and lists each document the writes created
// that no shape holds (added), as its upload answered it.
func (w *issueReadsWriter) readTargets(ctx context.Context) (issueReadsTargets, error) {
	targets := issueReadsTargets{Issues: map[string]seededIssue{}, Artifacts: map[string]seededArtifact{},
		Added: append([]addedArtifact{}, w.added...)}
	owners := map[artifactRef]bool{}
	for _, shape := range w.shapes {
		if shape.Key != "" {
			project, _, _ := strings.Cut(shape.Key, "-")
			targets.Issues[shape.Key] = seededIssue{Project: project}
			owners[artifactRef{"issue", shape.Key, ""}] = true
		}
	}
	for ref := range w.artifacts {
		owners[artifactRef{ref.ownerKind, ref.owner, ""}] = true
		if ref.ownerKind == "issue" {
			project, _, _ := strings.Cut(ref.owner, "-")
			targets.Issues[ref.owner] = seededIssue{Project: project}
		}
	}
	type row struct {
		ID            string `json:"id"`
		Slug          string `json:"slug"`
		Name          string `json:"name"`
		Kind          string `json:"kind"`
		LatestVersion *int   `json:"latest_version"`
	}
	keys := make([]artifactRef, 0, len(owners))
	for owner := range owners {
		keys = append(keys, owner)
	}
	slices.SortFunc(keys, func(x, y artifactRef) int { return strings.Compare(x.ownerKind+x.owner, y.ownerKind+y.owner) })
	for _, owner := range keys {
		path, as := "/api/v2/issues/"+url.PathEscape(owner.owner)+"/artifacts", who{}
		switch owner.ownerKind {
		case "project":
			path = "/api/v2/projects/" + url.PathEscape(owner.owner) + "/artifacts?issue=none"
		case "session":
			path, as = "/api/v2/agents/"+url.PathEscape(owner.owner)+"/artifacts", who{person: issueReadsPerson}
		}
		separator := "?"
		if strings.Contains(path, "?") {
			separator = "&"
		}
		for offset := 0; ; offset += 200 {
			res := w.api.callRetry(ctx, "GET", path+separator+"limit=200&offset="+strconv.Itoa(offset), as, nil)
			if !res.ok() {
				return targets, fmt.Errorf("GET %s: %d %s", path, res.status, trunc(res.body))
			}
			var page struct {
				Items []row `json:"items"`
				Total int   `json:"total"`
			}
			if err := json.Unmarshal(res.body, &page); err != nil {
				return targets, fmt.Errorf("GET %s: %w", path, err)
			}
			for _, item := range page.Items {
				newest := 0
				if item.LatestVersion != nil {
					newest = *item.LatestVersion
				}
				targets.Artifacts[item.Slug] = seededArtifact{ID: item.ID, OwnerKind: owner.ownerKind, Owner: owner.owner,
					Slug: item.Slug, Filename: item.Name, Newest: newest, Kind: item.Kind}
			}
			if offset+len(page.Items) >= page.Total || len(page.Items) == 0 {
				break
			}
		}
	}
	return targets, nil
}
