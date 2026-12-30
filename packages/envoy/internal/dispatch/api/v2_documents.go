package api

import (
	"crypto/sha256"
	"errors"
	"fmt"

	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

var (
	roleDocumentNameRefusal = apicode.Refusal{Condition: apicode.RoleDocumentName, Code: apicode.ArtifactRoleName}
	noSettledVersionRefusal = apicode.Refusal{Condition: apicode.NoSettledVersion, Code: apicode.NoVersion}
	reviewInvalidRefusal    = apicode.Refusal{Condition: apicode.ReviewInvalid, Code: apicode.InvalidReview}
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

const artifactSlugText = "slug=<slug or file name> keeps the artifacts at that slug and the documents of that exact " +
	"file name, as dispatch://<owner>/artifact/<slug> names one: one row, or more where one document's file name is " +
	"another's slug or documents share a file name."

const fileUploadPreconditionText = core.FileReplacementText + " " + core.UploadPreconditionRefusalText

const artifactUploadRoleText = "An issue's plan and Verification document are always documents: " +
	"a file or an image under the name or the slug of one of them (plan.md, verification.md; plan-md, " +
	"verification-md) is 400 ARTIFACT_ROLE_NAME, and a Markdown upload under such a name where an " +
	"earlier upload stored a file or an image makes it that document as its next version, its earlier versions still " +
	"served as the files they are. A new artifact whose name gives the slug of the issue's decisions document " +
	"is 409 DECISIONS_ARE_NODES: a decision is a `decision` block in the spec."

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

func v2DocumentIDs() *core.IdRoute {
	return &core.IdRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound}
}

type artifactReadV2Query struct {
	Include []string `query:"include,comma" enum:"text,blocks"`
}

type artifactListV2Query struct {
	core.PageQuery `dispatch:"private"`
	Slug           string   `query:"slug"`
	IncludeDeleted bool     `query:"include_deleted"`
	Include        []string `query:"include,comma" enum:"text,blocks" renders:"text,blocks"`
}

type projectArtifactsV2Query struct {
	core.PageQuery `dispatch:"private"`
	Issue          core.QueryFilter[string] `query:"issue"`
	Slug           string                   `query:"slug"`
	Reference      *string                  `query:"reference"`
	IncludeDeleted bool                     `query:"include_deleted"`
	Include        []string                 `query:"include,comma" enum:"text,blocks" renders:"text,blocks"`
}

type agentArtifactsV2Query struct {
	core.PageQuery `dispatch:"private"`
	Slug           string `query:"slug"`
}

var agentArtifactListAuthority = core.AuthorityRuleForAPI{
	Where: core.AuthorityWhereForAPI{In: core.PartQueryForAPI, Name: "slug"}, Absent: true, Scopes: core.RouteScopeSet{model.ScopePerson},
}

func (s *server) listAgentArtifactsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[agentArtifactsV2Query](r)
	var shape core.ReadShape
	shape.Given("slug", query.Slug != "")
	shape.Page(query.PageQuery)
	core.NoteReadShape(r.Context(), shape)
	if query.Slug == "" {
		if _, ok := s.ActingPersonWithCredential(w, r); !ok {
			return
		}
	}
	session, err := core.RequestSessionID(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var list core.ArtifactList
	list.Where("session_id = " + list.Argument(session))
	if query.Slug != "" {
		list.Where("slug = " + list.Argument(query.Slug))
	}
	s.AnswerArtifactList(w, r, list, query.PageQuery, nil)
}

func (s *server) listIssueArtifactsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[artifactListV2Query](r)
	var shape core.ReadShape
	shape.List("include", query.Include)
	shape.Flag("include_deleted", query.IncludeDeleted)
	shape.Given("slug", query.Slug != "")
	shape.Page(query.PageQuery)
	core.NoteReadShape(r.Context(), shape)
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	var list core.ArtifactList
	list.Where("issue_key = " + list.Argument(key))
	list.BySlugOrStanding(query.Slug)
	if !query.IncludeDeleted {
		list.Live()
	}
	s.AnswerArtifactList(w, r, list, query.PageQuery, query.Include)
}

func (s *server) listProjectArtifactsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[projectArtifactsV2Query](r)
	var shape core.ReadShape
	shape.List("include", query.Include)
	shape.Flag("include_deleted", query.IncludeDeleted)
	shape.Given("issue", query.Issue.Set)
	shape.Given("reference", query.Reference != nil)
	shape.Given("slug", query.Slug != "")
	shape.Page(query.PageQuery)
	core.NoteReadShape(r.Context(), shape)
	key := r.PathValue("key")
	if _, err := s.LoadProject(r.Context(), s.Deps.Store.Pool, key); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var list core.ArtifactList
	list.Where("project_key = " + list.Argument(key))
	list.Where("not is_primary")
	switch {
	case query.Issue.None:
		list.Where("issue_key is null")
		list.Where("session_id is null")
	case query.Issue.Set:
		list.Where("issue_key = " + list.Argument(query.Issue.Value))
	}
	if query.Reference == nil {
		list.BySlugOrStanding(query.Slug)
	} else {
		list.Standing()
		placeholder := list.Argument(*query.Reference)
		list.Where("(id::text = " + placeholder + " or slug = " + placeholder + " or name = " + placeholder + ")")
		if query.Slug != "" {
			list.BySlugOrStanding(query.Slug)
		}
	}
	if !query.IncludeDeleted {
		list.Live()
	}
	s.AnswerArtifactList(w, r, list, query.PageQuery, query.Include)
}

func (s *server) getArtifactV2(w http.ResponseWriter, r *http.Request) {
	include := core.V2Query[artifactReadV2Query](r).Include
	var shape core.ReadShape
	shape.List("include", include)
	core.NoteReadShape(r.Context(), shape)
	ctx, pool := r.Context(), s.Deps.Store.Pool
	artifact, err := core.LoadLiveArtifactRowByID(ctx, pool, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	heads, err := core.LoadArtifactHeads(ctx, pool, []*model.Artifact{&artifact})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	rows, err := s.ArtifactRowsV2(ctx, r, []model.Artifact{artifact}, heads, core.ArtifactIncludeOf(include))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, rows[0])
}

func (s *server) renameArtifactV2(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[renameArtifactInput](r)
	actor, ok := s.CorrectionActor(w, r, input.Actor)
	if !ok {
		return
	}
	renamed, ok := s.renameArtifactTo(w, r, actor, input)
	if !ok {
		return
	}
	heads, err := core.ReadArtifactHeads(r.Context(), s.Deps.Store.Pool, []string{renamed.ID})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	rows, err := s.ArtifactRowsV2(r.Context(), r, []model.Artifact{renamed}, heads, core.ArtifactV2Include{})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, rows[0])
}

func (s *server) requestArtifactApprovalV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireArtifactV2(w, r, r.PathValue("id")) {
		return
	}
	written := s.NewWrittenAskV2(r)
	status, answer, answered := s.requestApproval(w, r, core.V2Body[approvalRequestInput](r), written.ReadBack)
	if !answered {
		return
	}
	reply := approvalRequestV2{
		ArtifactID: answer.ArtifactID, Version: answer.Version, Approval: answer.Approval,
		Coverage: answer.Coverage, CoverageUnread: answer.CoverageUnread,
	}
	if answer.Ask != nil {
		ask, err := written.Answer(r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		reply.Ask = &ask
	}
	core.WriteJSON(w, status, reply)
}

type approvalRequestV2 struct {
	Ask            *core.AskWriteV2                      `json:"ask"`
	ArtifactID     string                                `json:"artifact_id"`
	Version        int                                   `json:"version"`
	Approval       displaymodel.ArtifactApprovalWithTree `json:"approval"`
	Coverage       []string                              `json:"coverage"`
	CoverageUnread bool                                  `json:"coverage_unread,omitempty"`
}

type artifactAsksV2Query = core.IssueAsksV2Query

func (s *server) listArtifactAsksV2(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	var b pgx.Batch
	id, err := queueDocumentAskOwner(&b, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	query := core.V2Query[artifactAsksV2Query](r)
	if slices.Contains(query.Include, "mark") {
		if err := s.Deps.Store.Pool.SendBatchInOneTrip(ctx, &b).Close(); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		b = pgx.Batch{}
	}
	include, ok := s.AskIncludeOf(w, r, query.Include)
	if !ok {
		return
	}
	read := core.AskV2Read{Order: "a.created_at, a.id", MarkOf: include.MarkOf, ScopeFor: &who}
	read.Where("a.artifact_id = " + read.Argument(id))
	if condition := core.AskStateCondition(query.State, false); condition != "" {
		read.Where(condition)
	}
	var total int
	b.Queue(read.OwnerCountQuery(), read.Arguments...).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(&total); err != nil {
			return fmt.Errorf("count the document's asks: %w", err)
		}
		return nil
	})
	var rows []core.AskV2
	core.QueueAskV2Rows(&b, read, &query.PageQuery, &rows)
	if err := s.Deps.Store.Pool.SendBatchInOneTrip(ctx, &b).Close(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := s.CompleteAsksV2(ctx, r, who, rows, include.Thread); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, core.NewPage(rows, total, query.PageQuery))
}

func (s *server) createArtifactAskV2(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.documentOwnerForHandler(w, r, core.RefusesDeleted)
	if !ok {
		return
	}
	written := s.NewWrittenAskV2(r)
	_, advice, suggestions, ok := s.OpenAsk(w, r, owner, core.V2Body[core.CreateAskInput](r), written.ReadBack, &written.People)
	if !ok {
		return
	}
	row, err := written.Answer(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusCreated, core.WithSuggestions(row, advice, suggestions))
}

func (s *server) getArtifactBlockPathV2(w http.ResponseWriter, r *http.Request) {
	artifact, err := core.LoadLiveArtifactRowByID(r.Context(), s.Deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if artifact.Kind != "doc" {
		core.WriteError(w, r, apicode.NotDocument, "artifact is not a document")
		return
	}
	blockID := r.PathValue("block_id")
	path, err := s.Deps.Docs.BlockPath(r.Context(), artifact.ID, blockID)
	if errors.Is(err, pmdoc.ErrTargetNotFound) {
		s.WriteHandlerError(w, r, core.Errorf(apicode.BlockNotFound, "the document holds no block %q", blockID))
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, path)
}

type artifactCommentsV2Query struct {
	core.PageQuery `dispatch:"private"`
}

const artifactCommentsV2Route = http.MethodGet + " /api/v2/artifacts/{id}/comments"

func (s *server) artifactCommentsV2ETag(who model.Actor, artifactID string, basis core.CommentListBasis, query core.PageQuery, trees bool) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "version=v2\nartifact=%s\nwatermark=%d\nraised_by=%d@%d\nstorage=%s\nlast_seq=%d\nlimit=%d\noffset=%d\n",
		artifactID, basis.Watermark, basis.RaisedBy, basis.Epoch, basis.Storage, basis.LastSeq, query.Limit, query.Offset)
	core.WriteReader(hash, who)
	return s.ListETag(hash, trees)
}

func (s *server) listArtifactCommentsV2(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	artifact, owner, err := s.documentOwnerFromRequest(r.Context(), s.Deps.Store.Pool, r, core.ReadsDeleted)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	query := core.V2Query[artifactCommentsV2Query](r).PageQuery
	basis, err := s.ReadCommentListBasis(r.Context(), owner)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	trees := core.WantsDisplayTrees(r)
	etag := s.artifactCommentsV2ETag(who, artifact.ID, basis, query, trees)
	if core.AnswerNotModified(w, r, etag) {
		return
	}
	kept := core.ListAnswerKeyFor(r, artifactCommentsV2Route, artifact.ID, etag)
	if s.ListAnswers.Answer(w, kept) {
		return
	}
	listed, err := s.CommentPageV2(r.Context(), core.EveryReader, who, owner, "", query)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), trees)
	reads := core.ShapedComments(listed.Items, reader)
	reader.Resolve()
	encoded, err := core.EncodeListAnswer(core.NewPage(reads, listed.Total, query))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WriteListAnswer(w, kept, encoded, basis.Keeps())
}

func (s *server) createArtifactCommentV2(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.documentOwnerForHandler(w, r, core.RefusesDeleted)
	if !ok {
		return
	}
	s.ValidateAndWriteComment(w, r, owner, core.V2Body[core.CommentInput](r))
}

func (s *server) editArtifactV2(w http.ResponseWriter, r *http.Request) {
	s.ApplyEdits(w, r, core.V2Body[core.EditArtifactInput](r), core.V2BodyBytes(r))
}

func (s *server) createArtifactPlanReviewV2(w http.ResponseWriter, r *http.Request) {
	s.recordPlanReview(w, r, core.V2Body[createPlanReviewInput](r))
}

func (s *server) rebuildArtifactV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	s.rebuildDocument(w, r, actor, core.V2Body[rebuildArtifactInput](r))
}

type artifactReferencesV2Query struct {
	core.PageQuery `dispatch:"private"`
	Direction      string `query:"direction" enum:"in,out" default:"in"`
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
	Artifact    *core.ArtifactV2         `json:"artifact,omitempty"`
}

func (s *server) listArtifactReferencesV2(w http.ResponseWriter, r *http.Request) {
	artifact, err := core.LoadArtifactRowByID(r.Context(), s.Deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	query := core.V2Query[artifactReferencesV2Query](r)
	var items []artifactReferenceV2
	if query.Direction == "out" {
		outgoing, err := refs.OutgoingRows(r.Context(), s.Deps.Store.Pool, s.RequestReader(r), artifact.ID)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		cited := make([]string, 0, len(outgoing))
		for _, edge := range outgoing {
			if edge.Artifact != nil {
				cited = append(cited, edge.Artifact.ID)
			}
		}
		heads, err := core.ReadArtifactHeads(r.Context(), s.Deps.Store.Pool, cited)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		outgoing = seenOutgoing(r.Context(), outgoing)
		items = make([]artifactReferenceV2, len(outgoing))
		for index, edge := range outgoing {
			items[index] = artifactReferenceV2{Kind: edge.Kind, ToID: edge.ToID}
			if edge.Artifact != nil {
				row := core.NewArtifactV2(r.Context(), *edge.Artifact, heads[edge.Artifact.ID])
				items[index].Artifact = &row
			}
		}
	} else {
		reader, err := s.GraphReader(r.Context(), s.RequestReader(r))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		referencedBy, err := refs.ReferencedBy(r.Context(), s.Deps.Store.Pool, reader, artifact.RefKey, s.Deps.Origins)
		if err != nil {
			s.WriteHandlerError(w, r, err)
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
	listed := core.PageOf(items, query.PageQuery)
	core.ShapeBuilt(core.WantsDisplayTrees(r), func(reader *core.DisplayTreeReader) {
		for index := range listed.Items {
			row := &listed.Items[index]
			reader.TextIn(texttrees.ModeOfKind(row.Kind), &row.ExcerptTree, row.Excerpt)
		}
	})
	core.WriteJSON(w, http.StatusOK, listed)
}

type artifactReviewsV2Query struct {
	core.PageQuery `dispatch:"private"`
}

func (s *server) listArtifactReviewsV2(w http.ResponseWriter, r *http.Request) {
	artifact, err := core.LoadArtifactRowByID(r.Context(), s.Deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reviews, err := s.loadReviews(r.Context(), s.Deps.Store.Pool, artifact.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	query := core.V2Query[artifactReviewsV2Query](r).PageQuery
	listed := core.PageOf(reviews, query)
	reader := s.ReadDisplayTrees(r.Context(), core.WantsDisplayTrees(r))
	reads := artifactReviewReads(listed.Items, reader)
	reader.Resolve()
	core.WriteJSON(w, http.StatusOK, core.NewPage(reads, listed.Total, query))
}

type artifactReviewV2Input struct {
	createArtifactReviewInput
	Version *int `json:"version"`
}

func (s *server) createArtifactReviewV2(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[artifactReviewV2Input](r)
	actor, ok := s.ActingPerson(w, r)
	if !ok || !s.RequireArtifactV2(w, r, r.PathValue("id")) {
		return
	}
	actor, ok = s.ActSessionFromBody(w, r, actor, input.Actor)
	if !ok {
		return
	}
	if input.Version != nil && *input.Version < 1 {
		core.WriteError(w, r, apicode.InvalidReview, "version must name a version of the document, 1 or more")
		return
	}
	s.recordReview(w, r, actor, input.createArtifactReviewInput, input.Version)
}

type artifactSubscribersV2Query struct {
	core.PageQuery `dispatch:"private"`
}

func (s *server) listArtifactSubscribersV2(w http.ResponseWriter, r *http.Request) {
	artifact, ok := s.PathDocument(w, r)
	if !ok || !s.requireProjectDocument(w, r, artifact) {
		return
	}
	subscribers, ok := s.ownerSubscribers(w, r, core.DocumentOwner(artifact.ID), documentSubscriberBase(artifact.Project, artifact.Slug))
	if !ok {
		return
	}
	core.WriteJSON(w, http.StatusOK, core.PageOf(subscribers, core.V2Query[artifactSubscribersV2Query](r).PageQuery))
}

func (s *server) unsubscribeArtifactSessionV2(w http.ResponseWriter, r *http.Request) {
	artifact, ok := s.PathDocument(w, r)
	if !ok {
		return
	}
	actor, ok := s.SubscriptionRemover(w, r, core.V2Body[core.ActorInput](r).Actor)
	if !ok || !s.requireProjectDocument(w, r, artifact) {
		return
	}
	s.UnsubscribeSession(w, r, actor, core.DocumentOwner(artifact.ID), documentSubscriberBase(artifact.Project, artifact.Slug))
}

type artifactVersionsV2Query struct {
	core.PageQuery `dispatch:"private"`
	Sort           core.QuerySort `query:"sort" enum:"number" default:"number"`
}

func (s *server) listArtifactVersionsV2(w http.ResponseWriter, r *http.Request) {
	ctx, pool := r.Context(), s.Deps.Store.Pool
	var total int
	artifact, err := core.LiveArtifact(core.LoadArtifactRowByIDWith(ctx, pool, r.PathValue("id"), model.KeptVersionCount, &total))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	query := core.V2Query[artifactVersionsV2Query](r)
	rows, err := pool.Query(ctx, `
		select `+core.VersionColumns+`
		from artifact_versions v where v.artifact_id = $1
		order by v.number `+core.SqlDirection(query.Sort)+` limit $2 offset $3`,
		artifact.ID, query.Limit, query.Offset)
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the artifact's versions: %w", err))
		return
	}
	defer rows.Close()
	versions := []model.Version{}
	authors := core.VersionAuthors{}
	for rows.Next() {
		version, err := core.ScanVersion(rows, authors)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		versions = append(versions, version)
	}
	if err := rows.Err(); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the artifact's versions: %w", err))
		return
	}
	for i := range versions {
		versions[i].Authors = core.VisibleVersionAuthors(ctx, artifact.Project, versions[i].Authors)
	}
	model.StateFileTokens(artifact.Kind, versions)
	core.WriteJSON(w, http.StatusOK, core.NewPage(versions, total, query.PageQuery))
}

func (s *server) createNamedVersionV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireArtifactV2(w, r, r.PathValue("id")) {
		return
	}
	s.NameVersion(w, r, core.V2Body[core.CreateVersionInput](r))
}

type artifactVersionV2Query struct {
	Download       bool     `query:"download"`
	Include        []string `query:"include,comma" enum:"blocks"`
	TaskIdentities bool     `query:"task-identities"`
}

func (s *server) getArtifactVersionV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[artifactVersionV2Query](r)
	var shape core.ReadShape
	shape.Flag("download", query.Download)
	shape.List("include", query.Include)
	shape.Flag("task-identities", query.TaskIdentities)
	core.NoteReadShape(r.Context(), shape)
	artifact, err := core.LoadLiveArtifactRowByID(r.Context(), s.Deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	missing := core.Errorf(apicode.VersionNotFound, "%s has no version %s", artifact.Name, r.PathValue("number"))
	number, valid := core.ParseVersionNumber(r.PathValue("number"))
	if !valid {
		s.WriteHandlerError(w, r, missing)
		return
	}
	s.ServeArtifactVersion(w, r, artifact, number, core.ArtifactVersionOptions{
		Download:       query.Download,
		Blocks:         slices.Contains(query.Include, "blocks"),
		TaskIdentities: query.TaskIdentities,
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
	query := core.V2Query[artifactChangesV2Query](r)
	switch {
	case query.VersionFrom == nil || query.VersionTo == nil:
		core.WriteError(w, r, apicode.InvalidQuery, "version_from and version_to name the two versions compared; both are required")
		return
	case *query.VersionFrom >= *query.VersionTo:
		core.WriteError(w, r, apicode.InvalidQuery, fmt.Sprintf("version_from (%d) must be below version_to (%d)", *query.VersionFrom, *query.VersionTo))
		return
	}
	s.writeArtifactChanges(w, r, artifact.ID, *query.VersionFrom, *query.VersionTo)
}

// body was read (refuseUploadToAClosedIssue, the row's RefusesClosedOwner).
func (s *server) uploadIssueArtifactV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	s.UploadArtifactV2(w, r, core.ArtifactTarget{IssueKey: &key})
}

func (s *server) uploadProjectArtifactV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if _, err := s.LoadProject(r.Context(), s.Deps.Store.Pool, key); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.UploadArtifactV2(w, r, core.ArtifactTarget{Project: key})
}

func (s *server) uploadAgentArtifactV2(w http.ResponseWriter, r *http.Request) {
	session, err := core.RequestSessionID(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.UploadArtifactV2(w, r, core.ArtifactTarget{Session: session})
}
