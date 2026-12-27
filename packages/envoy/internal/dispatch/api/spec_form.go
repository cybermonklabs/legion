package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// refuseSpecForm refuses, at its two call sites: the opening or hand-back of an approval request

const specFormFindingsHeld = 500

const termsSlug = "terms-md"

const (
	specScopeCovered = "covered"
	specScopeList    = "list"
	specScopeNoRoot  = "no_root"
	specScopeRoot    = "root"
	specScopeOutside = "outside"
	specScopeNotSpec = "not_spec"
)

const actRead specform.Act = "read"

type SpecForm struct {
	roots   []string
	origins text.Origins
}

func NewSpecForm(specRoots string, origins text.Origins, documents docs.API) (SpecForm, error) {
	roots, err := parseSpecRoots(specRoots)
	if err != nil {
		return SpecForm{}, err
	}
	form := SpecForm{roots: roots, origins: origins}
	documents.SetFormGate(form.carryBreaksForm)
	return form, nil
}

func parseSpecRoots(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var roots []string
	for item := range strings.SplitSeq(raw, ",") {
		key := strings.TrimSpace(item)
		if !text.IsIssueKey(key) {
			return nil, fmt.Errorf("invalid DISPATCH_SPEC_ROOTS %q (expected issue keys separated by commas)", raw)
		}
		if !slices.Contains(roots, key) {
			roots = append(roots, key)
		}
	}
	return roots, nil
}

type specScope struct {
	scope string
	root  *string
}

func (s specScope) inScope() bool {
	return s.scope == specScopeCovered || s.scope == specScopeList
}

func (f SpecForm) specScopeOf(ctx context.Context, q queryer, artifact model.Artifact) (specScope, error) {
	if len(f.roots) == 0 {
		return specScope{scope: specScopeNoRoot}, nil
	}
	if artifact.IssueKey == nil {
		return specScope{scope: specScopeOutside}, nil
	}
	issue := *artifact.IssueKey
	root, err := f.nearestSpecRoot(ctx, q, &issue)
	switch {
	case err != nil:
		return specScope{}, err
	case root == "":
		return specScope{scope: specScopeOutside}, nil
	case root == issue && artifact.Kind == "doc" && artifact.Slug == termsSlug:
		return specScope{scope: specScopeList, root: &root}, nil
	case root == issue:
		return specScope{scope: specScopeRoot, root: &root}, nil
	case artifact.Kind == "doc" && (isSpecDocument(artifact) || documentPlays(artifact, model.ArtifactRoleVerification)):
		return specScope{scope: specScopeCovered, root: &root}, nil
	}
	return specScope{scope: specScopeNotSpec, root: &root}, nil
}

type specFormFinding struct {
	Document   string `json:"document"`
	ArtifactID string `json:"artifact_id"`
	Version    int    `json:"version"`
	specform.Finding
}

type specFormError struct {
	Code          string            `json:"code"`
	Error         string            `json:"error"`
	Refusal       string            `json:"refusal"`
	NextStep      string            `json:"next_step"`
	ChangesReason string            `json:"changes_reason,omitempty"`
	Findings      []specFormFinding `json:"findings"`
	FindingsTotal int               `json:"findings_total"`
}

type specFormTerm struct {
	Term       string `json:"term"`
	Definition string `json:"definition"`
	Document   string `json:"document"`
	Version    int    `json:"version"`
	Issue      string `json:"issue"`
}

type specFormUnread struct {
	Document   string `json:"document"`
	ArtifactID string `json:"artifact_id"`
	Issue      string `json:"issue"`
	Version    int    `json:"version"`
	Line       string `json:"line"`
	cause      string
	orders     bool
}

type specFormList struct {
	Terms  []specFormTerm   `json:"terms"`
	Unread []specFormUnread `json:"unread"`
}

type specFormSummary struct {
	Root   string                `json:"root"`
	Texts  map[specform.Kind]int `json:"texts"`
	Terms  int                   `json:"terms"`
	Unread []specFormUnread      `json:"unread"`
}

type specFormRead struct {
	ArtifactID    string                `json:"artifact_id"`
	Name          string                `json:"name"`
	Version       int                   `json:"version"`
	InScope       bool                  `json:"in_scope"`
	Scope         string                `json:"scope"`
	Plays         string                `json:"plays"`
	Root          *string               `json:"root"`
	Texts         map[specform.Kind]int `json:"texts"`
	Findings      []specFormFinding     `json:"findings"`
	FindingsTotal int                   `json:"findings_total"`
	FindingLines  []string              `json:"finding_lines"`
	specFormList
	RefusesApproval bool `json:"refuses_approval"`
}

type specFormDocument struct {
	artifact model.Artifact
	version  int
	specScope
	texts      map[specform.Kind]int
	findings   []specFormFinding
	list       specFormList
	unreadable *specFormFinding
}

type specFormResult struct {
	documents []specFormDocument
}

func (r specFormResult) refusing() []specFormFinding {
	var findings []specFormFinding
	for _, document := range r.documents {
		if document.inScope() {
			findings = append(findings, document.findings...)
		}
	}
	return findings
}

func (r specFormResult) unread() []specFormUnread {
	type version struct {
		artifactID string
		version    int
		orders     bool
	}
	var lists [][]specFormUnread
	total := 0
	for _, document := range r.documents {
		if document.inScope() {
			lists = append(lists, document.list.Unread)
			total += len(document.list.Unread)
		}
	}
	unread := make([]specFormUnread, 0, total)
	kept := make(map[version]bool, total)
	for _, list := range lists {
		for _, each := range list {
			if key := (version{each.ArtifactID, each.Version, each.orders}); !kept[key] {
				kept[key] = true
				unread = append(unread, each)
			}
		}
	}
	return unread
}

func (r specFormResult) refusal(act specform.Act) *specFormRefusal {
	findings := r.refusing()
	if len(findings) == 0 {
		return nil
	}
	refusal := &specFormRefusal{act: act, findings: findings, unread: r.unread()}
	lists := "lists them all."
	if len(findings) > specFormFindingsHeld {
		lists = fmt.Sprintf("lists the first %d of them.", specFormFindingsHeld)
	}
	for _, document := range r.documents {
		if document.artifact.ID == findings[0].ArtifactID && document.artifact.IssueKey != nil {
			refusal.more = fmt.Sprintf("dispatch spec-form --issue %s --artifact %s --version %d %s",
				*document.artifact.IssueKey, document.artifact.Name, document.version, lists)
			refusal.moreIssue = *document.artifact.IssueKey
			break
		}
	}
	return refusal
}

func (r specFormResult) summary(artifactID string) *specFormSummary {
	var summary *specFormSummary
	for _, document := range r.documents {
		if document.artifact.ID == artifactID && document.inScope() {
			summary = &specFormSummary{Root: *document.root, Texts: map[specform.Kind]int{}, Terms: len(document.list.Terms), Unread: r.unread()}
		}
	}
	if summary == nil {
		return nil
	}
	for _, document := range r.documents {
		if document.inScope() {
			for kind, count := range document.texts {
				summary.Texts[kind] += count
			}
		}
	}
	return summary
}

func (r specFormResult) summaryFor(ctx context.Context, q queryer, artifactID string) (*specFormSummary, error) {
	summary := r.summary(artifactID)
	if summary == nil || !viewerHidesRows(ctx) {
		return summary, nil
	}
	var list specFormList
	for _, document := range r.documents {
		if document.artifact.ID == artifactID && document.inScope() {
			list = document.list
		}
	}
	list.Unread = summary.Unread
	root, _, held, err := specFormAnswerFor(ctx, q, artifactID, &summary.Root, nil, list)
	if err != nil {
		return nil, err
	}
	if root == nil {
		summary.Root = ""
	}
	summary.Terms, summary.Unread = len(held.Terms), held.Unread
	return summary, nil
}

// specFormRefusal is the error refuseSpecForm answers: writeHandlerError writes its body whole,
type specFormRefusal struct {
	act       specform.Act
	findings  []specFormFinding
	more      string
	moreIssue string
	unread    []specFormUnread
}

func (r *specFormRefusal) heldTo(ctx context.Context, q queryer) (*specFormRefusal, error) {
	return r.heldFrom(ctx, q, "you")
}

func (r *specFormRefusal) heldFrom(ctx context.Context, q queryer, reader string) (*specFormRefusal, error) {
	_, findings, list, err := specFormHeldFrom(ctx, q, "", nil, r.findings, specFormList{Unread: r.unread}, reader)
	if err != nil {
		return nil, err
	}
	held := *r
	held.findings, held.unread = findings, list.Unread
	if r.moreIssue != "" {
		hidden, err := hiddenIssueKeys(ctx, q, []string{r.moreIssue})
		if err != nil {
			return nil, err
		}
		if hidden[r.moreIssue] {
			held.more, held.moreIssue = "", ""
		}
	}
	return &held, nil
}

const askReaders = "some readers of this request"

func (r *specFormRefusal) heldToAskReaders(ctx context.Context, q queryer, askID string) (*specFormRefusal, error) {
	var project *string
	if err := q.QueryRow(ctx, `select coalesce(i.project_key, d.project_key) from asks a
		left join issues i on i.key = a.issue_key
		left join artifacts d on d.id = a.artifact_id
		where a.id = $1`, askID).Scan(&project); err != nil {
		return nil, fmt.Errorf("read the project of ask %s: %w", askID, err)
	}
	reader := model.Viewer{Restricted: true, AnyPrivate: true}
	if project != nil {
		reader.Sees = []string{*project}
	}
	return r.heldFrom(withHeldViewer(ctx, reader), q, askReaders)
}

func (r *specFormRefusal) notes() []string {
	notes := make([]string, len(r.unread))
	for index, unread := range r.unread {
		notes[index] = unread.Line
	}
	return notes
}

func (r *specFormRefusal) plain() []specform.Finding {
	return plainFindings(r.findings)
}

func plainFindings(findings []specFormFinding) []specform.Finding {
	plain := make([]specform.Finding, len(findings))
	for index, finding := range findings {
		plain[index] = finding.Finding
	}
	return plain
}

func (r *specFormRefusal) words() specform.Words {
	return specform.Message(r.act, r.plain(), len(r.findings), r.more, r.notes()...)
}

func (r *specFormRefusal) Error() string {
	return r.words().String()
}

func (r *specFormRefusal) body(code string) specFormError {
	words := r.words()
	body := specFormError{
		Code:          code,
		Error:         words.String(),
		Refusal:       words.Refusal,
		NextStep:      words.NextStep,
		Findings:      r.findings[:min(len(r.findings), specFormFindingsHeld)],
		FindingsTotal: len(r.findings),
	}
	if r.act == specform.ActApproval {
		body.ChangesReason = specform.ChangesReason(r.plain(), len(r.findings), r.more, r.notes()...)
	}
	return body
}

func (f SpecForm) specFormOf(ctx context.Context, q queryer, documents []model.AskApprovalDocument, act specform.Act) (specFormResult, error) {
	judge, result, read, err := f.readSpecForm(ctx, q, documents, act)
	if err != nil || judge == nil {
		return result, err
	}
	if err := judge.judgeRead(ctx, &result, read); err != nil {
		return specFormResult{}, err
	}
	return result, nil
}

func (f SpecForm) lockedSpecFormOf(ctx context.Context, q queryer, documents []model.AskApprovalDocument, act specform.Act) (specFormResult, error) {
	judge, result, read, err := f.readSpecForm(ctx, q, documents, act)
	if err != nil || judge == nil {
		return result, err
	}
	if err := lockSpecTermsOf(ctx, q, result.documents, read); err != nil {
		return specFormResult{}, err
	}
	if err := judge.judgeRead(ctx, &result, read); err != nil {
		return specFormResult{}, err
	}
	return result, nil
}

func (f SpecForm) readSpecForm(ctx context.Context, q queryer, documents []model.AskApprovalDocument, act specform.Act) (*specFormJudge, specFormResult, []*specform.Extracted, error) {
	var result specFormResult
	if len(f.roots) == 0 && act != actRead {
		return nil, result, nil, nil
	}
	judge := &specFormJudge{
		form: f, q: q,
		skip: map[string]bool{}, approved: map[string]approvedSpec{},
		defined: map[string][]requestTerm{}, governing: map[string][]requestTerm{},
	}
	for _, document := range documents {
		judge.skip[document.ArtifactID] = true
	}
	var read []*specform.Extracted
	for _, named := range documents {
		artifact, err := artifactMetadata(ctx, q, named.ArtifactID)
		if err != nil {
			return nil, specFormResult{}, nil, err
		}
		scope, err := f.specScopeOf(ctx, q, artifact)
		if err != nil {
			return nil, specFormResult{}, nil, err
		}
		document := specFormDocument{artifact: artifact, version: named.Version, specScope: scope}
		var extracted *specform.Extracted
		if scope.inScope() || act == actRead {
			texts, err := judge.read(ctx, &document)
			if err != nil {
				return nil, specFormResult{}, nil, err
			}
			extracted = &texts
		}
		result.documents = append(result.documents, document)
		read = append(read, extracted)
	}
	return judge, result, read, nil
}

func (j *specFormJudge) judgeRead(ctx context.Context, result *specFormResult, read []*specform.Extracted) error {
	for index, extracted := range read {
		if extracted != nil {
			if err := j.judge(ctx, &result.documents[index], *extracted); err != nil {
				return err
			}
		}
	}
	return nil
}

// refuseSpecForm judges documents (specFormOf) and answers the judgment, with a *specFormRefusal
func (f SpecForm) refuseSpecForm(ctx context.Context, q queryer, documents []model.AskApprovalDocument, act specform.Act) (specFormResult, error) {
	result, err := f.specFormOf(ctx, q, documents, act)
	return refusedSpecForm(ctx, q, result, err, act)
}

func (f SpecForm) lockedRefuseSpecForm(ctx context.Context, q queryer, documents []model.AskApprovalDocument, act specform.Act) (specFormResult, error) {
	result, err := f.lockedSpecFormOf(ctx, q, documents, act)
	return refusedSpecForm(ctx, q, result, err, act)
}

func refusedSpecForm(ctx context.Context, q queryer, result specFormResult, err error, act specform.Act) (specFormResult, error) {
	if err != nil {
		return specFormResult{}, err
	}
	if refusal := result.refusal(act); refusal != nil {
		held, err := refusal.heldTo(ctx, q)
		if err != nil {
			return specFormResult{}, err
		}
		return result, held
	}
	return result, nil
}

// (refuseSpecForm at ActApproval): a text of one of those documents that breaks the form refuses
func (f SpecForm) approvalDocuments(ctx context.Context, q queryer, request *model.AskApproval, document model.AskApprovalDocument, state string) ([]model.AskApprovalDocument, error) {
	documents := approvalDocumentsOf(request, document)
	if state == "approved" {
		if _, err := f.refuseSpecForm(ctx, q, documents, specform.ActApproval); err != nil {
			return nil, err
		}
	}
	return documents, nil
}

func (f SpecForm) lockedApprovalDocuments(ctx context.Context, q queryer, request *model.AskApproval, document model.AskApprovalDocument, state string) ([]model.AskApprovalDocument, error) {
	documents := approvalDocumentsOf(request, document)
	if state == "approved" {
		if _, err := f.lockedRefuseSpecForm(ctx, q, documents, specform.ActApproval); err != nil {
			return nil, err
		}
	}
	return documents, nil
}

func approvalDocumentsOf(request *model.AskApproval, document model.AskApprovalDocument) []model.AskApprovalDocument {
	documents := []model.AskApprovalDocument{document}
	if request != nil {
		documents = make([]model.AskApprovalDocument, 0, len(request.Documents)+1)
		named := false
		for _, other := range request.Documents {
			if other.ArtifactID == document.ArtifactID {
				other.Version, named = document.Version, true
			}
			documents = append(documents, other)
		}
		if !named {
			documents = append(documents, document)
		}
	}
	return documents
}

func (f SpecForm) carryBreaksForm(ctx context.Context, tx pgx.Tx, request *model.AskApproval, document model.AskApprovalDocument) (bool, error) {
	if _, read := cachedViewerFrom(ctx, false); !read && len(f.roots) != 0 {
		var err error
		ctx, err = deferredCarryViewer(ctx, tx, document)
		if err != nil {
			return false, err
		}
	}
	_, err := f.lockedApprovalDocuments(ctx, tx, request, document, "approved")
	var refusal *specFormRefusal
	if errors.As(err, &refusal) {
		return true, nil
	}
	return false, err
}

type specFormJudge struct {
	form           SpecForm
	q              queryer
	skip           map[string]bool
	base           *specform.Context
	namesByProject map[string][]string
	approved       map[string]approvedSpec
	defined        map[string][]requestTerm
	governing      map[string][]requestTerm
}

type requestTerm struct {
	artifactID string
	specform.Term
}

func (j *specFormJudge) read(ctx context.Context, document *specFormDocument) (specform.Extracted, error) {
	markdown, declared, err := specFormMarkdown(ctx, j.q, document.artifact, document.version)
	if err != nil {
		return specform.Extracted{}, err
	}
	extracted, err := specform.ExtractStoredDocument(document.artifact.Name, document.version, markdown, declared)
	if unreadable := (*specform.UnreadableError)(nil); errors.As(err, &unreadable) {
		document.unreadable = &specFormFinding{
			Document: document.artifact.Name, ArtifactID: document.artifact.ID, Version: document.version, Finding: unreadable.Finding(),
		}
		return specform.Extracted{Counts: map[specform.Kind]int{}}, nil
	}
	if err != nil {
		return specform.Extracted{}, err
	}
	if document.root != nil {
		where := listedWhere(document.artifact.Name, document.version, *document.artifact.IssueKey)
		for _, term := range extracted.Terms {
			term.Where, term.Issue = where, *document.artifact.IssueKey
			j.defined[*document.root] = append(j.defined[*document.root], requestTerm{artifactID: document.artifact.ID, Term: term})
		}
	}
	return extracted, nil
}

func (j *specFormJudge) judge(ctx context.Context, document *specFormDocument, extracted specform.Extracted) error {
	context, err := j.baseContext(ctx, document.artifact.Project)
	if err != nil {
		return err
	}
	context.Pages = documentPages(document.artifact)
	document.list = specFormList{Terms: []specFormTerm{}, Unread: []specFormUnread{}}
	var (
		compared, defined []specform.Term
		refusing          []specFormUnread
	)
	if document.root != nil {
		approved, err := j.approvedUnder(ctx, *document.root)
		if err != nil {
			return err
		}
		context.SystemNames = approved.systemNames(j.skip)
		for _, governing := range j.governingUnder(*document.root, approved) {
			if governing.artifactID != document.artifact.ID {
				compared = append(compared, governing.Term)
			}
		}
		for _, other := range j.defined[*document.root] {
			if other.artifactID != document.artifact.ID {
				defined = append(defined, other.Term)
			}
		}
		document.list = approved.read()
		refusing = approved.refusingDefinitions(j.skip)
	}
	document.texts = extracted.Counts
	document.findings = []specFormFinding{}
	if document.unreadable != nil {
		document.findings = append(document.findings, *document.unreadable)
		return nil
	}
	found, err := specform.Check(ctx, context, specform.Input{Texts: extracted.Texts, Proposed: extracted.Terms, List: compared, Defined: defined})
	if err != nil {
		return err
	}
	for _, finding := range found {
		document.findings = append(document.findings, specFormFinding{
			Document: document.artifact.Name, ArtifactID: document.artifact.ID, Version: document.version, Finding: finding,
		})
	}
	if len(extracted.Terms) > 0 {
		for _, unread := range refusing {
			document.findings = append(document.findings, specFormFinding{
				Document: document.artifact.Name, ArtifactID: document.artifact.ID, Version: document.version,
				Finding: specform.UnreadListFinding(unread.Document, unread.Version, unread.Issue, unread.cause),
			})
		}
	}
	return nil
}

func documentPages(artifact model.Artifact) []string {
	owner := text.DocumentOwner{Project: artifact.Project, Slug: artifact.Slug, Role: artifact.Role, Primary: artifact.Primary}
	switch {
	case artifact.IssueKey != nil:
		owner.IssueKey = *artifact.IssueKey
	case artifact.SessionID != nil:
		owner.Session = *artifact.SessionID
	}
	return text.DocumentPages(owner)
}

func (j *specFormJudge) baseContext(ctx context.Context, project string) (specform.Context, error) {
	viewer, restricted := restrictedPersonViewer(ctx)
	if j.base == nil {
		projects := viewer.Sees
		if !restricted {
			var err error
			projects, err = specFormStrings(ctx, j.q, `select key from projects`)
			if err != nil {
				return specform.Context{}, fmt.Errorf("read the project keys: %w", err)
			}
		}
		j.base = &specform.Context{
			IsProjectKey: func(key string) bool { return slices.Contains(projects, key) },
			Origins:      j.form.origins,
		}
		if !restricted {
			people, err := specFormStrings(ctx, j.q, `select email from people`)
			if err != nil {
				return specform.Context{}, fmt.Errorf("read the people: %w", err)
			}
			j.base.PersonNames = people
		}
	}
	base := *j.base
	if restricted {
		names, read := j.namesByProject[project]
		if !read {
			var err error
			names, err = projectNamedPeople(ctx, j.q, viewer, project, nil)
			if err != nil {
				return specform.Context{}, err
			}
			if j.namesByProject == nil {
				j.namesByProject = make(map[string][]string)
			}
			j.namesByProject[project] = names
		}
		base.PersonNames = names
	}
	return base, nil
}

func specFormMarkdown(ctx context.Context, q queryer, artifact model.Artifact, version int) (string, int, error) {
	if tx, ok := q.(pgx.Tx); ok {
		if markdown, queued := docs.QueuedVersionMarkdown(ctx, tx, artifact.ID, version); queued {
			return markdown, 0, nil
		}
	}
	stored, err := versions.Text(ctx, q, artifact.ID, version)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, errorf(apicode.VersionNotFound, "%s has no version %d", artifact.Name, version)
	}
	if err != nil {
		return "", 0, fmt.Errorf("read version %d of %s: %w", version, artifact.Name, err)
	}
	return stored.Text, stored.SchemaVersion, nil
}

func specFormStrings(ctx context.Context, q queryer, query string) ([]string, error) {
	rows, err := q.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
