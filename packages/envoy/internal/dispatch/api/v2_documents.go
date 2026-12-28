package api

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

var (
	documentMissingRefusal = apicode.Refusal{Condition: apicode.DocumentMissing, Code: apicode.ArtifactNotFound}
	blockMissingRefusal    = apicode.Refusal{Condition: apicode.BlockMissing, Code: apicode.BlockNotFound}
	versionMissingRefusal  = apicode.Refusal{Condition: apicode.VersionMissing, Code: apicode.VersionNotFound}
	issueMissingRefusal    = apicode.Refusal{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound}
	projectMissingRefusal  = apicode.Refusal{Condition: apicode.ProjectMissing, Code: apicode.ProjectNotFound}
)

var (
	roleDocumentNameRefusal     = apicode.Refusal{Condition: apicode.RoleDocumentName, Code: apicode.ArtifactRoleName}
	noSettledVersionRefusal     = apicode.Refusal{Condition: apicode.NoSettledVersion, Code: apicode.NoVersion}
	reviewInvalidRefusal        = apicode.Refusal{Condition: apicode.ReviewInvalid, Code: apicode.InvalidReview}
	fileStoreDownRefusal        = apicode.Refusal{Condition: apicode.FileStoreDown, Code: apicode.FileStoreUnavailable}
	documentPreconditionRefusal = apicode.Refusal{Condition: apicode.DocumentPreconditionUnmet, Code: apicode.PreconditionFailed}
	specFormBrokenRefusal       = apicode.Refusal{Condition: apicode.SpecFormBroken, Code: apicode.SpecForm}
)

var (
	deletedKindRefusal  = apicode.Refusal{Condition: apicode.DeletedNotDocument, Code: apicode.ArtifactKindMismatch}
	notDeletableRefusal = apicode.Refusal{Condition: apicode.DocumentNotDeletable, Code: apicode.ArtifactNotDeletable}
)

const artifactMarkActorDescription = "Any writer of the document's project may mark or restore a document. " +
	"A session supplies actor when its credential does not identify it. " +
	"A person acting with a browser cookie or a personal token with the person scope omits actor."

const artifactWriteBoundDescription = "The transaction has a 5 s bound. " +
	"If it reaches the bound before commit, it answers 503 TRANSACTION_TIMEOUT and writes nothing. " +
	"If the bound ends during commit, it answers 503 TRANSACTION_OUTCOME_UNKNOWN. " +
	"Read the document to see whether the write took effect. Retrying the request is safe."

const artifactDeleteRouteDescription = "Delete a document {actor?}. When marked deletion is enabled for the project, " +
	"this applies to project documents and to documents of open or closed issues, with or without written content. " +
	artifactMarkActorDescription + " Dispatch keeps the document and its history, records who deleted it and when, " +
	"increments delete_count and appends artifact.removed to the issue's history or the project document's events. " +
	"Delete withdraws its open block asks and approval requests with resolution kind document_deleted. " +
	"It also changes asks withdrawn when the issue closed to document_deleted without notifying anyone. " +
	"An answered ask stays answered. A second delete answers 204 without changing the mark or appending an event. " +
	"A text read of a marked document answers 410 ARTIFACT_DELETED. " +
	"Issue and project artifact lists omit the document unless the request sets include_deleted=true. " +
	"POST /api/v2/artifacts/{id}/restores clears the mark. " +
	"The issue's primary document, a role document or a decisions document awaiting conversion gets 409 ARTIFACT_NOT_DELETABLE. " +
	"A file, image or agent conversation attachment gets 400 ARTIFACT_KIND_MISMATCH.\n\n" +
	"When marked deletion is disabled for the project, only a credential with the person scope can remove a document. " +
	"A writer without that scope gets 403 OAUTH_SCOPE_REQUIRED. The body does not select the actor in this mode. " +
	"Removal applies only to an untouched document of an open issue. It permanently removes the document and " +
	"marks its lenses and their descendants gone in the same transaction. It appends artifact.removed to the issue. " +
	"The document's name can be reused and restore cannot recover the document. " +
	"Writing, later versions, unsettled edits, comments, asks, reviews, approval requests, check results, read marks " +
	"or links prevent removal with 409 ARTIFACT_NOT_UNTOUCHED. The issue's spec, a role document and a non-document " +
	"artifact get the same refusal. A project document gets 400 ARTIFACT_PROJECT_DOCUMENT. " +
	"A closed issue's document gets 409 ISSUE_CLOSED. If the document is already marked deleted, removal changes nothing.\n\n" +
	"A successful delete or removal answers 204 with no body. A read-only token gets 403 READ_ONLY_TOKEN. " +
	"A token that does not cover the project gets 403 PROJECT_SCOPE. " +
	"An artifact the caller cannot see or that does not exist answers 404 ARTIFACT_NOT_FOUND. " +
	artifactWriteBoundDescription

const artifactRowText = "Each artifact is one row: its own fields " +
	"(kind doc, image or file), latest_version, the number of its newest " +
	"version, latest_version_at, when that version was written, and latest_version_size, the bytes it stores (each " +
	"null for an artifact with no version, and the size null for a version that records none), version_count, how " +
	"many versions it holds, and a document's approval; " +
	"its versions are GET /api/v2/artifacts/{id}/versions."

const artifactIncludeText = "include=text adds to each document its canonical markdown, its whole-document token, " +
	"its version, the newest version whose stored markdown is that markdown, and unsettled, false there; " +
	unsettledText + " (unsettled is null on a row read without include=text); and asks, one entry per ask block in " +
	"document order, its state and answer read from its ask. A reader that sends Dispatch-Asks: 1 is served markdown " +
	"with none of an ask block's eight server-owned attributes, which it can upload back unchanged; a request without " +
	"that header is served the form kept for one release, with selected, answer and invalid taken off every ask block " +
	"and state, answered_by, answered_at, copied_from and copied_from_document as the document holds them; both forms " +
	"answer the same token. include=blocks adds its blocks; " +
	"include=text,blocks " +
	"reads all of them from one tree, so another session's write cannot split the blocks' ranges from the markdown " +
	"they index. A file or an image carries neither."

var artifactIncludeRead = readNoHistoryNoted("include=text or blocks reads live document text or blocks. " + docsCompactionNote)

const artifactSlugText = "slug=<slug or file name> keeps the artifacts at that slug and the documents of that exact " +
	"file name, as dispatch://<owner>/artifact/<slug> names one: one row, or more where one document's file name is " +
	"another's slug or documents share a file name."

const artifactUploadText = "JSON stores a markdown document, or " +
	"multipart with a file part stores the file: a text/markdown " +
	"file is a document, any other an image only when its bytes are a PNG, JPEG, GIF or WebP, stored under the type its " +
	"bytes are, and otherwise a file under its declared type. An upload under a name or slug the owner already holds is " +
	"that artifact's next version."

const fileReplacementText = "To replace a file or a picture, precondition {document} names the latest version's " +
	"token, which GET /api/v2/artifacts/{id}/versions?sort=-number&limit=1 answers on that version; a replacement " +
	"naming none is taken unchecked."

const uploadPreconditionRefusalText = "A stale token is 409 PRECONDITION_FAILED with the token and version that " +
	"stand; a first upload or a version with no token also refuses a named token. A precondition naming blocks is " +
	"400 INVALID_PRECONDITION."

const fileUploadPreconditionText = fileReplacementText + " " + uploadPreconditionRefusalText

const artifactUploadPreconditionText = "To replace a document, precondition {document} names the token " +
	"GET /api/v2/artifacts/{id}?include=text answers (multipart takes the same JSON in the precondition field), " +
	"which Dispatch checks under the write lock; a replacement naming none is taken for now and counted " +
	"(envoy_dispatch_document_replacements_unguarded_total on /metrics). A repair of a document outside the " +
	"Proof schema has no token to name and is counted apart (envoy_dispatch_document_repairs_total). " +
	fileReplacementText + " " + uploadPreconditionRefusalText

const artifactUploadRoleText = "An issue's plan and Verification document are always documents: " +
	"a file or an image under the name or the slug of one of them (plan.md, verification.md; plan-md, " +
	"verification-md) is 400 ARTIFACT_ROLE_NAME, and a Markdown upload under such a name where an " +
	"earlier upload stored a file or an image makes it that document as its next version, its earlier versions still " +
	"served as the files they are. A new artifact whose name gives the slug of the issue's decisions document " +
	"is 409 DECISIONS_ARE_NODES: a decision is a `decision` block in the spec."

const artifactUploadAnswerText = "Answers 201, artifact the artifact's row as it stands once the " +
	"upload is stored and version the version the upload wrote, for a new artifact and for a new version alike."

func artifactUploadRefusals(moreInput string) string {
	return "A body that is neither JSON nor multipart is 415 JSON_CONTENT_TYPE, and an empty JSON body 400 " +
		"INVALID_JSON; 400 ARTIFACT_INPUT (primary given, content beside a file, blank content under an existing " +
		"document's name" + moreInput + "), ARTIFACT_KIND_MISMATCH, INVALID_ARTIFACT (no name, no " +
		"file, a new name or key over 2692 bytes), 413 REQUEST_TOO_LARGE past 25 MB or a markdown document past 1 MiB."
}

func uploadBodyRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append([]apicode.Refusal{
		undeclaredKeyRefusal,
		{Condition: apicode.UploadInvalid, Code: apicode.InvalidArtifact},
		{Condition: apicode.UploadInputRefused, Code: apicode.ArtifactInput},
		{Condition: apicode.UploadKindMismatch, Code: apicode.ArtifactKindMismatch},
		{Condition: apicode.PreconditionMalformed, Code: apicode.InvalidPrecondition},
		fileStoreDownRefusal,
	}, more...)
}

const artifactChangesText = "both versions read " +
	"from their stored markdown with every ask block cut out, so the block index's deferred pass is never waited for. " +
	"Exactly one of three holds: decision_only, true when the two stored texts differ and cut to the same text; " +
	"unchanged, true when the two differ in nothing any section or block holds (the stored texts are the same, or the " +
	"cut texts name nothing and are not decision-only); or sections and blocks name at least one item. sections and " +
	"blocks are empty when decision_only or unchanged is true. sections is each top-level unit whose text differs, " +
	"that moved, or that one version alone holds: a `##` section by heading and occurrence (the heading's text as a " +
	"heading anchor reads it, without markdown's syntax and with a line break in it as a line feed; 0 for the first " +
	"section of that heading, so a `##` heading with no words counts from occurrence 1), and a run of the text outside " +
	"every `##` section (the title and what stands above the first `##`, or what follows a `#` heading up to the next " +
	"`##`) under heading \"\" and occurrence 0 with its place: place before_first_section, or place after_section " +
	"with after_heading and after_occurrence naming the `##` section directly before the run, in the later version for " +
	"a changed, added or moved run and in the earlier for a removed one. A `#` or `##` heading that holds a line " +
	"break, which is stored in setext form with no `#`, cuts the document as any heading of its level does. blocks is " +
	"each typed block but an ask whose text or any attribute differs, by id and type. Each unit and block is marked " +
	"changed, added or removed, and a unit whose text is the same is marked moved when its place among the " +
	"document's top-level units is another: it stands outside one longest common subsequence of the two versions' " +
	"orders of the units both hold, and of several that long the one kept holds the later version's earliest units, " +
	"so of two units that swapped places the later version's second is moved. Both versions hold a run when both hold " +
	"its text at the same place, and then, among the runs left in each version, the n-th run of one text in each is " +
	"one run in both, so adding or removing one copy of a repeated run moves no other copy's match; a run the other " +
	"version does not hold pairs with that version's unpaired run at the same place and is marked changed, and a run " +
	"left unpaired is added or removed. A block is never marked moved. Each list holds the later version's items in " +
	"its document order, a moved unit where the later version holds it, then what only the earlier holds, in its " +
	"order."

func v2DocumentIDs() *idRoute {
	return &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound}
}

var v2ArtifactList = listBounds{}

type artifactV2 struct {
	ID                string                                 `json:"id"`
	IssueKey          *string                                `json:"issue_key"`
	Project           string                                 `json:"project"`
	SessionID         *string                                `json:"session_id"`
	RefKey            string                                 `json:"ref_key"`
	Slug              string                                 `json:"slug"`
	Name              string                                 `json:"name"`
	Kind              string                                 `json:"kind"`
	Primary           bool                                   `json:"primary"`
	Role              string                                 `json:"role,omitempty"`
	CreatedBy         model.Actor                            `json:"created_by"`
	CreatedAt         time.Time                              `json:"created_at"`
	DeletedAt         *time.Time                             `json:"deleted_at,omitempty"`
	DeletedBy         *model.Actor                           `json:"deleted_by,omitempty"`
	LatestVersion     *int                                   `json:"latest_version"`
	LatestVersionAt   *time.Time                             `json:"latest_version_at"`
	LatestVersionSize *int                                   `json:"latest_version_size"`
	VersionCount      int                                    `json:"version_count"`
	Approval          *displaymodel.ArtifactApprovalWithTree `json:"approval,omitempty"`
	Markdown          *string                                `json:"markdown,omitempty"`
	MarkdownTree      displaymodel.DisplayTree               `json:"markdown_tree,omitempty"`
	Token             *string                                `json:"token,omitempty"`
	Version           *int                                   `json:"version,omitempty"`
	Unsettled         *bool                                  `json:"unsettled"`
	Asks              []displaymodel.TextAskWithTrees        `json:"asks,omitzero"`
	Blocks            *[]model.ArtifactBlock                 `json:"blocks,omitempty"`
}

type artifactV2Include struct {
	text, blocks bool
}

func artifactIncludeOf(include []string) artifactV2Include {
	return artifactV2Include{text: slices.Contains(include, "text"), blocks: slices.Contains(include, "blocks")}
}

func newArtifactV2(ctx context.Context, artifact model.Artifact, head artifactHead) artifactV2 {
	artifact = visibleArtifactAttribution(ctx, artifact)
	row := artifactV2{
		ID: artifact.ID, IssueKey: artifact.IssueKey, Project: artifact.Project, SessionID: artifact.SessionID,
		RefKey: artifact.RefKey, Slug: artifact.Slug, Name: artifact.Name, Kind: artifact.Kind,
		Primary: artifact.Primary, Role: artifact.Role, CreatedBy: artifact.CreatedBy, CreatedAt: artifact.CreatedAt,
		DeletedAt: artifact.DeletedAt, DeletedBy: artifact.DeletedBy,
		LatestVersion: head.number, LatestVersionAt: head.writtenAt, LatestVersionSize: head.size, VersionCount: head.count,
	}
	row.Approval = artifactApprovalWithTree(artifact.Approval)
	return row
}

func (s *server) artifactRowsV2(ctx context.Context, r *http.Request, artifacts []model.Artifact, heads map[string]artifactHead, include artifactV2Include) ([]artifactV2, error) {
	rows := make([]artifactV2, len(artifacts))
	var textRows []int
	var ids []string
	if include.text {
		textRows = make([]int, 0, len(artifacts))
		ids = make([]string, 0, len(artifacts))
	}
	for index := range artifacts {
		row := &rows[index]
		*row = newArtifactV2(ctx, artifacts[index], heads[artifacts[index].ID])
		if row.Kind != "doc" || row.DeletedAt != nil {
			continue
		}
		switch {
		case include.text:
			textRows = append(textRows, index)
			ids = append(ids, row.ID)
		case include.blocks:
			blocks, err := s.documentBlocks(ctx, row.ID)
			if err != nil {
				return nil, err
			}
			row.Blocks = textBlocks(blocks)
		}
	}
	if len(textRows) > 0 {
		// kept for one release: stored-ask-state
		texts, err := s.documentTexts(ctx, ids, include.blocks, !readsAsks(r))
		if err != nil {
			return nil, err
		}
		for position, index := range textRows {
			row, text := &rows[index], &texts[position]
			row.Markdown, row.Token, row.Version, row.Unsettled, row.Blocks = &text.Markdown, &text.Token, text.Version, &text.Unsettled, text.Blocks
			row.Asks = text.Asks
		}
	}
	reader := s.readDisplayTrees(ctx, wantsDisplayTrees(r))
	for index := range rows {
		if approval := rows[index].Approval; approval != nil {
			reader.textOf(&approval.ReasonTree, approval.Reason)
		}
		if rows[index].Markdown != nil {
			reader.text(&rows[index].MarkdownTree, *rows[index].Markdown)
		}
		shapeTextAsks(reader, rows[index].Asks)
	}
	reader.resolve()
	return rows, nil
}

type artifactReadV2Query struct {
	Include []string `query:"include,comma" enum:"text,blocks"`
}

type artifactListV2Query struct {
	pageQuery
	Slug           string   `query:"slug"`
	IncludeDeleted bool     `query:"include_deleted"`
	Include        []string `query:"include,comma" enum:"text,blocks" renders:"text,blocks"`
}

type projectArtifactsV2Query struct {
	pageQuery
	Issue          QueryFilter[string] `query:"issue"`
	Slug           string              `query:"slug"`
	Reference      *string             `query:"reference"`
	IncludeDeleted bool                `query:"include_deleted"`
	Include        []string            `query:"include,comma" enum:"text,blocks" renders:"text,blocks"`
}

type agentArtifactsV2Query struct {
	pageQuery
	Slug string `query:"slug"`
}

type artifactList struct {
	conditions []string
	arguments  []any
}

func (list *artifactList) argument(value any) string {
	list.arguments = append(list.arguments, value)
	return "$" + strconv.Itoa(len(list.arguments))
}

func (list *artifactList) where(condition string) {
	list.conditions = append(list.conditions, condition)
}

func (list *artifactList) standing() {
	list.where("not exists (select 1 from artifact_retirements r where r.artifact_id = artifacts.id)")
}

func (list *artifactList) bySlugOrStanding(slug string) {
	if slug == "" {
		list.standing()
		return
	}
	placeholder := list.argument(slug)
	list.where("(slug = " + placeholder + " or (kind = 'doc' and name = " + placeholder + "))")
}

func (list *artifactList) live() {
	list.where("not exists (select 1 from artifact_deletions d where d.artifact_id = artifacts.id and d.deleted_at is not null)")
}

func (s *server) answerArtifactList(w http.ResponseWriter, r *http.Request, list artifactList, query pageQuery, include []string) {
	ctx, pool := r.Context(), s.deps.Store.Pool
	clause := strings.Join(list.conditions, " and ")
	var total int
	if err := pool.QueryRow(ctx, `select count(*) from artifacts where `+clause, list.arguments...).Scan(&total); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("count the artifacts: %w", err))
		return
	}
	limit, offset := list.argument(query.Limit), list.argument(query.Offset)
	rows, err := pool.Query(ctx, `
		select `+docs.ArtifactColumns+`
		from artifacts`+docs.ArtifactDeletionJoin+` where `+clause+`
		order by created_at, id limit `+limit+` offset `+offset, list.arguments...)
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read the artifacts: %w", err))
		return
	}
	artifacts, err := collectArtifacts(rows)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	heads, err := loadArtifactHeads(ctx, pool, artifactPointers(artifacts))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	items, err := s.artifactRowsV2(ctx, r, artifacts, heads, artifactIncludeOf(include))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, newPage(items, total, query))
}

func (s *server) requireArtifactV2(w http.ResponseWriter, r *http.Request, id string) bool {
	if _, err := loadLiveArtifactRowByID(r.Context(), s.deps.Store.Pool, id); err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	return true
}

var agentArtifactListAuthority = authorityRule{
	Where: authorityWhere{In: partQuery, Name: "slug"}, Absent: true, Scopes: routeScopeSet{model.ScopePerson},
}

func (s *server) listAgentArtifactsV2(w http.ResponseWriter, r *http.Request) {
	query := v2Query[agentArtifactsV2Query](r)
	var shape readShape
	shape.given("slug", query.Slug != "")
	shape.page(query.pageQuery)
	noteReadShape(r.Context(), shape)
	if query.Slug == "" {
		if _, ok := s.actingPersonWithCredential(w, r); !ok {
			return
		}
	}
	session, err := requestSessionID(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var list artifactList
	list.where("session_id = " + list.argument(session))
	if query.Slug != "" {
		list.where("slug = " + list.argument(query.Slug))
	}
	s.answerArtifactList(w, r, list, query.pageQuery, nil)
}

func (s *server) listIssueArtifactsV2(w http.ResponseWriter, r *http.Request) {
	query := v2Query[artifactListV2Query](r)
	var shape readShape
	shape.list("include", query.Include)
	shape.flag("include_deleted", query.IncludeDeleted)
	shape.given("slug", query.Slug != "")
	shape.page(query.pageQuery)
	noteReadShape(r.Context(), shape)
	key := r.PathValue("key")
	if !s.requireIssueV2(w, r, key) {
		return
	}
	var list artifactList
	list.where("issue_key = " + list.argument(key))
	list.bySlugOrStanding(query.Slug)
	if !query.IncludeDeleted {
		list.live()
	}
	s.answerArtifactList(w, r, list, query.pageQuery, query.Include)
}

func (s *server) listProjectArtifactsV2(w http.ResponseWriter, r *http.Request) {
	query := v2Query[projectArtifactsV2Query](r)
	var shape readShape
	shape.list("include", query.Include)
	shape.flag("include_deleted", query.IncludeDeleted)
	shape.given("issue", query.Issue.Set)
	shape.given("reference", query.Reference != nil)
	shape.given("slug", query.Slug != "")
	shape.page(query.pageQuery)
	noteReadShape(r.Context(), shape)
	key := r.PathValue("key")
	if _, err := s.loadProject(r.Context(), s.deps.Store.Pool, key); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var list artifactList
	list.where("project_key = " + list.argument(key))
	list.where("not is_primary")
	switch {
	case query.Issue.None:
		list.where("issue_key is null")
		list.where("session_id is null")
	case query.Issue.Set:
		list.where("issue_key = " + list.argument(query.Issue.Value))
	}
	if query.Reference == nil {
		list.bySlugOrStanding(query.Slug)
	} else {
		list.standing()
		placeholder := list.argument(*query.Reference)
		list.where("(id::text = " + placeholder + " or slug = " + placeholder + " or name = " + placeholder + ")")
		if query.Slug != "" {
			list.bySlugOrStanding(query.Slug)
		}
	}
	if !query.IncludeDeleted {
		list.live()
	}
	s.answerArtifactList(w, r, list, query.pageQuery, query.Include)
}

func (s *server) getArtifactV2(w http.ResponseWriter, r *http.Request) {
	include := v2Query[artifactReadV2Query](r).Include
	var shape readShape
	shape.list("include", include)
	noteReadShape(r.Context(), shape)
	ctx, pool := r.Context(), s.deps.Store.Pool
	artifact, err := loadLiveArtifactRowByID(ctx, pool, r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	heads, err := loadArtifactHeads(ctx, pool, []*model.Artifact{&artifact})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	rows, err := s.artifactRowsV2(ctx, r, []model.Artifact{artifact}, heads, artifactIncludeOf(include))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, rows[0])
}

func (s *server) renameArtifactV2(w http.ResponseWriter, r *http.Request) {
	input := v2Body[renameArtifactInput](r)
	actor, ok := s.correctionActor(w, r, input.Actor)
	if !ok {
		return
	}
	renamed, ok := s.renameArtifactTo(w, r, actor, input)
	if !ok {
		return
	}
	heads, err := readArtifactHeads(r.Context(), s.deps.Store.Pool, []string{renamed.ID})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	rows, err := s.artifactRowsV2(r.Context(), r, []model.Artifact{renamed}, heads, artifactV2Include{})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, rows[0])
}

func (s *server) requestArtifactApprovalV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireArtifactV2(w, r, r.PathValue("id")) {
		return
	}
	written := s.newWrittenAskV2(r)
	status, answer, answered := s.requestApproval(w, r, v2Body[approvalRequestInput](r), written.readBack)
	if !answered {
		return
	}
	reply := approvalRequestV2{
		ArtifactID: answer.ArtifactID, Version: answer.Version, Approval: answer.Approval,
		Coverage: answer.Coverage, CoverageUnread: answer.CoverageUnread,
	}
	if answer.Ask != nil {
		ask, err := written.answer(r)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		reply.Ask = &ask
	}
	WriteJSON(w, status, reply)
}

type approvalRequestV2 struct {
	Ask            *askWriteV2                           `json:"ask"`
	ArtifactID     string                                `json:"artifact_id"`
	Version        int                                   `json:"version"`
	Approval       displaymodel.ArtifactApprovalWithTree `json:"approval"`
	Coverage       []string                              `json:"coverage"`
	CoverageUnread bool                                  `json:"coverage_unread,omitempty"`
}

type artifactAsksV2Query = issueAsksV2Query

func (s *server) listArtifactAsksV2(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	var b pgx.Batch
	id, err := queueDocumentAskOwner(&b, r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	query := v2Query[artifactAsksV2Query](r)
	if slices.Contains(query.Include, "mark") {
		if err := s.deps.Store.Pool.SendBatchInOneTrip(ctx, &b).Close(); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		b = pgx.Batch{}
	}
	include, ok := s.askIncludeOf(w, r, query.Include)
	if !ok {
		return
	}
	read := askV2Read{order: "a.created_at, a.id", markOf: include.markOf, scopeFor: &who}
	read.where("a.artifact_id = " + read.argument(id))
	if condition := askStateCondition(query.State, false); condition != "" {
		read.where(condition)
	}
	var total int
	b.Queue(read.ownerCountQuery(), read.arguments...).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(&total); err != nil {
			return fmt.Errorf("count the document's asks: %w", err)
		}
		return nil
	})
	var rows []askV2
	queueAskV2Rows(&b, read, &query.pageQuery, &rows)
	if err := s.deps.Store.Pool.SendBatchInOneTrip(ctx, &b).Close(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := s.completeAsksV2(ctx, r, who, rows, include.thread); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, newPage(rows, total, query.pageQuery))
}

func (s *server) createArtifactAskV2(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.documentOwnerForHandler(w, r, refusesDeleted)
	if !ok {
		return
	}
	written := s.newWrittenAskV2(r)
	_, advice, suggestions, ok := s.openAsk(w, r, owner, v2Body[createAskInput](r), written.readBack, &written.people)
	if !ok {
		return
	}
	row, err := written.answer(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusCreated, withSuggestions(row, advice, suggestions))
}

func (s *server) getArtifactBlockPathV2(w http.ResponseWriter, r *http.Request) {
	artifact, err := loadLiveArtifactRowByID(r.Context(), s.deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if artifact.Kind != "doc" {
		writeError(w, r, apicode.NotDocument, "artifact is not a document")
		return
	}
	blockID := r.PathValue("block_id")
	path, err := s.deps.Docs.BlockPath(r.Context(), artifact.ID, blockID)
	if errors.Is(err, pmdoc.ErrTargetNotFound) {
		s.writeHandlerError(w, r, errorf(apicode.BlockNotFound, "the document holds no block %q", blockID))
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, path)
}

type artifactCommentsV2Query struct {
	pageQuery
}

const artifactCommentsV2Route = http.MethodGet + " /api/v2/artifacts/{id}/comments"

func (s *server) artifactCommentsV2ETag(who model.Actor, artifactID string, basis commentListBasis, query pageQuery, trees bool) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "version=v2\nartifact=%s\nwatermark=%d\nraised_by=%d@%d\nstorage=%s\nlast_seq=%d\nlimit=%d\noffset=%d\n",
		artifactID, basis.watermark, basis.raisedBy, basis.epoch, basis.storage, basis.lastSeq, query.Limit, query.Offset)
	writeReader(hash, who)
	return s.listETag(hash, trees)
}

func (s *server) listArtifactCommentsV2(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	artifact, owner, err := s.documentOwnerFromRequest(r.Context(), s.deps.Store.Pool, r, readsDeleted)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	query := v2Query[artifactCommentsV2Query](r).pageQuery
	basis, err := s.readCommentListBasis(r.Context(), owner)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	trees := wantsDisplayTrees(r)
	etag := s.artifactCommentsV2ETag(who, artifact.ID, basis, query, trees)
	if answerNotModified(w, r, etag) {
		return
	}
	kept := listAnswerKeyFor(r, artifactCommentsV2Route, artifact.ID, etag)
	if s.listAnswers.answer(w, kept) {
		return
	}
	listed, err := s.commentPageV2(r.Context(), everyReader, who, owner, "", query)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader := s.readDisplayTrees(r.Context(), trees)
	reads := shapedComments(listed.Items, reader)
	reader.resolve()
	encoded, err := encodeListAnswer(newPage(reads, listed.Total, query))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeListAnswer(w, kept, encoded, basis.keeps())
}

func (s *server) createArtifactCommentV2(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.documentOwnerForHandler(w, r, refusesDeleted)
	if !ok {
		return
	}
	s.validateAndWriteComment(w, r, owner, v2Body[commentInput](r))
}

func (s *server) editArtifactV2(w http.ResponseWriter, r *http.Request) {
	s.applyEdits(w, r, v2Body[editArtifactInput](r), v2BodyBytes(r))
}

func (s *server) createArtifactPlanReviewV2(w http.ResponseWriter, r *http.Request) {
	s.recordPlanReview(w, r, v2Body[createPlanReviewInput](r))
}

func (s *server) rebuildArtifactV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	s.rebuildDocument(w, r, actor, v2Body[rebuildArtifactInput](r))
}

type artifactReferencesV2Query struct {
	pageQuery
	Direction string `query:"direction" enum:"in,out" default:"in"`
}

type artifactReferenceV2 struct {
	Kind        string                   `json:"kind"`
	ID          string                   `json:"id,omitempty"`
	IssueKey    *string                  `json:"issue_key,omitempty"`
	Project     string                   `json:"project,omitempty"`
	Excerpt     string                   `json:"excerpt,omitempty"`
	ExcerptTree displaymodel.DisplayTree `json:"excerpt_tree,omitempty"`
	RefKey      string                   `json:"ref_key,omitempty"`
	ToID        string                   `json:"to_id,omitempty"`
	Artifact    *artifactV2              `json:"artifact,omitempty"`
}

func (s *server) listArtifactReferencesV2(w http.ResponseWriter, r *http.Request) {
	artifact, err := loadArtifactRowByID(r.Context(), s.deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	query := v2Query[artifactReferencesV2Query](r)
	var items []artifactReferenceV2
	if query.Direction == "out" {
		outgoing, err := refs.OutgoingRows(r.Context(), s.deps.Store.Pool, s.requestReader(r), artifact.ID)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		cited := make([]string, 0, len(outgoing))
		for _, edge := range outgoing {
			if edge.Artifact != nil {
				cited = append(cited, edge.Artifact.ID)
			}
		}
		heads, err := readArtifactHeads(r.Context(), s.deps.Store.Pool, cited)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		outgoing = seenOutgoing(r.Context(), outgoing)
		items = make([]artifactReferenceV2, len(outgoing))
		for index, edge := range outgoing {
			items[index] = artifactReferenceV2{Kind: edge.Kind, ToID: edge.ToID}
			if edge.Artifact != nil {
				row := newArtifactV2(r.Context(), *edge.Artifact, heads[edge.Artifact.ID])
				items[index].Artifact = &row
			}
		}
	} else {
		reader, err := s.graphReader(r.Context(), s.requestReader(r))
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		referencedBy, err := refs.ReferencedBy(r.Context(), s.deps.Store.Pool, reader, artifact.RefKey, s.deps.Origins)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		referencedBy = seenReferencedBy(r.Context(), referencedBy)
		items = make([]artifactReferenceV2, len(referencedBy))
		for index, edge := range referencedBy {
			items[index] = artifactReferenceV2{
				Kind: edge.Kind, ID: edge.ID, IssueKey: edge.IssueKey, Project: edge.Project, Excerpt: edge.Excerpt, RefKey: edge.RefKey,
			}
		}
	}
	listed := pageOf(items, query.pageQuery)
	shapeBuilt(wantsDisplayTrees(r), func(reader *displayTreeReader) {
		for index := range listed.Items {
			row := &listed.Items[index]
			reader.textIn(texttrees.ModeOfKind(row.Kind), &row.ExcerptTree, row.Excerpt)
		}
	})
	WriteJSON(w, http.StatusOK, listed)
}

type artifactReviewsV2Query struct {
	pageQuery
}

func (s *server) listArtifactReviewsV2(w http.ResponseWriter, r *http.Request) {
	artifact, err := loadArtifactRowByID(r.Context(), s.deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reviews, err := s.loadReviews(r.Context(), s.deps.Store.Pool, artifact.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	query := v2Query[artifactReviewsV2Query](r).pageQuery
	listed := pageOf(reviews, query)
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	reads := artifactReviewReads(listed.Items, reader)
	reader.resolve()
	WriteJSON(w, http.StatusOK, newPage(reads, listed.Total, query))
}

type artifactReviewV2Input struct {
	createArtifactReviewInput
	Version *int `json:"version"`
}

func (s *server) createArtifactReviewV2(w http.ResponseWriter, r *http.Request) {
	input := v2Body[artifactReviewV2Input](r)
	actor, ok := s.actingPerson(w, r)
	if !ok || !s.requireArtifactV2(w, r, r.PathValue("id")) {
		return
	}
	actor, ok = s.actSessionFromBody(w, r, actor, input.Actor)
	if !ok {
		return
	}
	if input.Version != nil && *input.Version < 1 {
		writeError(w, r, apicode.InvalidReview, "version must name a version of the document, 1 or more")
		return
	}
	s.recordReview(w, r, actor, input.createArtifactReviewInput, input.Version)
}

type artifactSubscribersV2Query struct {
	pageQuery
}

func (s *server) listArtifactSubscribersV2(w http.ResponseWriter, r *http.Request) {
	artifact, ok := s.pathDocument(w, r)
	if !ok || !s.requireProjectDocument(w, r, artifact) {
		return
	}
	subscribers, ok := s.ownerSubscribers(w, r, documentOwner(artifact.ID), documentSubscriberBase(artifact.Project, artifact.Slug))
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, pageOf(subscribers, v2Query[artifactSubscribersV2Query](r).pageQuery))
}

func (s *server) unsubscribeArtifactSessionV2(w http.ResponseWriter, r *http.Request) {
	artifact, ok := s.pathDocument(w, r)
	if !ok {
		return
	}
	actor, ok := s.subscriptionRemover(w, r, v2Body[actorInput](r).Actor)
	if !ok || !s.requireProjectDocument(w, r, artifact) {
		return
	}
	s.unsubscribeSession(w, r, actor, documentOwner(artifact.ID), documentSubscriberBase(artifact.Project, artifact.Slug))
}

type artifactVersionsV2Query struct {
	pageQuery
	Sort QuerySort `query:"sort" enum:"number" default:"number"`
}

func (s *server) listArtifactVersionsV2(w http.ResponseWriter, r *http.Request) {
	ctx, pool := r.Context(), s.deps.Store.Pool
	var total int
	artifact, err := liveArtifact(loadArtifactRowByIDWith(ctx, pool, r.PathValue("id"), model.KeptVersionCount, &total))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	query := v2Query[artifactVersionsV2Query](r)
	rows, err := pool.Query(ctx, `
		select `+versionColumns+`
		from artifact_versions v where v.artifact_id = $1
		order by v.number `+sqlDirection(query.Sort)+` limit $2 offset $3`,
		artifact.ID, query.Limit, query.Offset)
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read the artifact's versions: %w", err))
		return
	}
	defer rows.Close()
	versions := []model.Version{}
	authors := versionAuthors{}
	for rows.Next() {
		version, err := scanVersion(rows, authors)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		versions = append(versions, version)
	}
	if err := rows.Err(); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read the artifact's versions: %w", err))
		return
	}
	for i := range versions {
		versions[i].Authors = visibleVersionAuthors(ctx, artifact.Project, versions[i].Authors)
	}
	model.StateFileTokens(artifact.Kind, versions)
	WriteJSON(w, http.StatusOK, newPage(versions, total, query.pageQuery))
}

func (s *server) createNamedVersionV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireArtifactV2(w, r, r.PathValue("id")) {
		return
	}
	s.nameVersion(w, r, v2Body[createVersionInput](r))
}

type artifactVersionV2Query struct {
	Download       bool     `query:"download"`
	Include        []string `query:"include,comma" enum:"blocks"`
	TaskIdentities bool     `query:"task-identities"`
}

func (s *server) getArtifactVersionV2(w http.ResponseWriter, r *http.Request) {
	query := v2Query[artifactVersionV2Query](r)
	var shape readShape
	shape.flag("download", query.Download)
	shape.list("include", query.Include)
	shape.flag("task-identities", query.TaskIdentities)
	noteReadShape(r.Context(), shape)
	artifact, err := loadLiveArtifactRowByID(r.Context(), s.deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	missing := errorf(apicode.VersionNotFound, "%s has no version %s", artifact.Name, r.PathValue("number"))
	number, valid := parseVersionNumber(r.PathValue("number"))
	if !valid {
		s.writeHandlerError(w, r, missing)
		return
	}
	s.serveArtifactVersion(w, r, artifact, number, artifactVersionOptions{
		download:       query.Download,
		blocks:         slices.Contains(query.Include, "blocks"),
		taskIdentities: query.TaskIdentities,
	}, missing)
}

type artifactChangesV2Query struct {
	VersionFrom *int `query:"version_from" min:"1" max:"2147483647"`
	VersionTo   *int `query:"version_to" min:"1" max:"2147483647"`
}

func (s *server) getArtifactChangesV2(w http.ResponseWriter, r *http.Request) {
	artifact, ok := s.changedDocument(w, r)
	if !ok {
		return
	}
	query := v2Query[artifactChangesV2Query](r)
	switch {
	case query.VersionFrom == nil || query.VersionTo == nil:
		writeError(w, r, apicode.InvalidQuery, "version_from and version_to name the two versions compared; both are required")
		return
	case *query.VersionFrom >= *query.VersionTo:
		writeError(w, r, apicode.InvalidQuery, fmt.Sprintf("version_from (%d) must be below version_to (%d)", *query.VersionFrom, *query.VersionTo))
		return
	}
	s.writeArtifactChanges(w, r, artifact.ID, *query.VersionFrom, *query.VersionTo)
}

// body was read (refuseUploadToAClosedIssue, the row's RefusesClosedOwner).
func (s *server) uploadIssueArtifactV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	s.uploadArtifactV2(w, r, artifactTarget{IssueKey: &key})
}

func (s *server) uploadProjectArtifactV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if _, err := s.loadProject(r.Context(), s.deps.Store.Pool, key); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.uploadArtifactV2(w, r, artifactTarget{Project: key})
}

func (s *server) uploadAgentArtifactV2(w http.ResponseWriter, r *http.Request) {
	session, err := requestSessionID(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.uploadArtifactV2(w, r, artifactTarget{Session: session})
}

func (s *server) uploadArtifactV2(w http.ResponseWriter, r *http.Request, target artifactTarget) {
	var body jsonArtifactUpload
	if agent, ok := v2BodyArm(r).(jsonAgentArtifactUpload); ok {
		body = agent.upload()
	} else {
		body = v2Body[jsonArtifactUpload](r)
	}
	warnOfALoneCR(r, "name", body.Name)
	var input artifactUploadInput
	var err error
	if mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mediaType == "multipart/form-data" {
		input, err = formUploadInput(body, v2Upload(r))
	} else {
		input, err = jsonUploadInput(body)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.storeUpload(w, r, input, target, s.answerUploadV2(r))
}

func (s *server) answerUploadV2(r *http.Request) uploadAnswer {
	return func(ctx context.Context, tx queryer, stored model.Artifact, version model.Version) (any, error) {
		artifact, err := loadArtifactRowByID(ctx, tx, stored.ID)
		if err != nil {
			return nil, err
		}
		return s.uploadRowV2(ctx, tx, r, artifact, version)
	}
}

func (s *server) replayedUploadV2(ctx context.Context, r *http.Request, point uploadRecovery) (any, error) {
	pool := s.deps.Store.Pool
	artifact, err := loadArtifactRowByID(ctx, pool, point.ArtifactID)
	if err != nil {
		return nil, err
	}
	version, err := loadVersionRow(ctx, pool, artifact, point.Version)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errorf(apicode.VersionNotFound, "%s has no version %d", artifact.Name, point.Version)
	}
	if err != nil {
		return nil, err
	}
	return s.uploadRowV2(ctx, pool, r, artifact, version)
}

func (s *server) uploadRowV2(ctx context.Context, q queryer, r *http.Request, artifact model.Artifact, version model.Version) (any, error) {
	heads, err := loadArtifactHeads(ctx, q, []*model.Artifact{&artifact})
	if err != nil {
		return nil, err
	}
	rows, err := s.artifactRowsV2(ctx, r, []model.Artifact{artifact}, heads, artifactV2Include{})
	if err != nil {
		return nil, err
	}
	return artifactUploadV2{Artifact: rows[0], Version: version}, nil
}

type artifactUploadV2 struct {
	Artifact artifactV2    `json:"artifact"`
	Version  model.Version `json:"version"`
}

func formUploadInput(body jsonArtifactUpload, file *uploadFile) (artifactUploadInput, error) {
	switch {
	case body.Primary != nil:
		return artifactUploadInput{}, errorf(apicode.ArtifactInput, "primary is fixed at issue creation")
	case body.Content != nil:
		return artifactUploadInput{}, errorf(apicode.ArtifactInput, "provide either a file or inline JSON content")
	case file == nil:
		return artifactUploadInput{}, errorf(apicode.InvalidArtifact, "artifact file is required")
	}
	name := strings.TrimSpace(body.Name)
	return artifactUploadInput{
		name:         name,
		content:      file.Content,
		precondition: body.Precondition,
		deleteCount:  body.DeleteCount,
		contentType:  uploadContentType(file.ContentType, name),
		summary:      strings.TrimSpace(body.Summary),
		supplied:     body.Actor,
		file:         true,
	}, nil
}
