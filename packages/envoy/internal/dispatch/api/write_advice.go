package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type adviceAsk struct {
	ID       string `json:"id"`
	Question string `json:"question"`
}

type adviceDeclinedAsk struct {
	ID       string `json:"id"`
	Question string `json:"question"`
	Note     string `json:"note"`
}

type writeAdvice struct {
	IssueStatus             string      `json:"issue_status"`
	SessionWritesSinceHuman *int        `json:"session_writes_since_human,omitempty" description:"The calling session's messages, comments and asks on this issue since the issue's newest event by a person, counted up to 100: 100 means 100 or more. Merge train acceptance records are excluded, and this field is omitted on a record itself."`
	YourOpenAsks            []adviceAsk `json:"your_open_asks"`
	LegionManagedStatus     *bool       `json:"legion_managed_status,omitempty"`
	*documentBlocks
	*editBlocks
	SupersededApproval   *supersededApproval       `json:"superseded_approval,omitempty"`
	MovedApprovalRequest *movedApprovalRequest     `json:"moved_approval_request,omitempty"`
	DeclinedAsks         []adviceDeclinedAsk       `json:"declined_asks,omitempty"`
	Suggestions          *displaymodel.Suggestions `json:"suggestions,omitempty"`
}

type suggestionsOnlyAdvice struct {
	Suggestions *displaymodel.Suggestions `json:"suggestions"`
}

type adviceQueryError struct {
	query string
	err   error
}

func (e *adviceQueryError) Error() string {
	return fmt.Sprintf("%s: %v", e.query, e.err)
}

func (e *adviceQueryError) Unwrap() error {
	return e.err
}

var sessionWriteTypes = []string{"message.created", "comment.created", "ask.opened"}

var cadenceRecordLineForms = []string{
	`^Accepted for the merge train: [A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+#[0-9]+ at [0-9a-fA-F]{40}$`,
}

var cadenceRecordLinePattern = regexp.MustCompile(strings.Join(cadenceRecordLineForms, "|"))

func isCadenceRecord(body string) bool {
	firstLine, _, _ := strings.Cut(body, "\n")
	return cadenceRecordLinePattern.MatchString(firstLine)
}

var sessionWritesSinceHumanQuery = `
	select count(*) from (
		select from events
		where issue_key = $1 and actor->>'kind' = 'session' and actor->>'id' = $2
		  and type in (` + store.QuoteLiterals(sessionWriteTypes) + `)
		  and (type <> 'comment.created' or not coalesce(
			split_part(payload->>'body', E'\n', 1) ~ any(array[` + store.QuoteLiterals(cadenceRecordLineForms) + `]), false
		  ))
		  and id > (
			select coalesce(max(id), 0) from events
			where issue_key = $1 and actor->>'kind' = 'user'
		  )
		order by id desc
		limit ` + strconv.Itoa(contracts.SessionWritesSinceHumanMax) + `
	) writes
`

const adviceOpenAskLimit = 2

type adviceAsks struct {
	excluded []string
	opened   []string
}

func (s *server) computeWriteAdvice(
	ctx context.Context,
	tx pgx.Tx,
	route string,
	issueKey string,
	actor model.Actor,
	moved adviceAsks,
	status string,
	appending string,
	opensAQuestion bool,
	row *adviceIssueRow,
) (*writeAdvice, error) {
	advice := &writeAdvice{YourOpenAsks: []adviceAsk{}, IssueStatus: status}
	if err := s.runAdviceQueryHook(ctx, tx, "session_writes_since_human"); err != nil {
		return nil, &adviceQueryError{query: "session_writes_since_human", err: err}
	}
	count := 0
	if err := tx.QueryRow(ctx, sessionWritesSinceHumanQuery, issueKey, actor.ID).Scan(&count); err != nil {
		return nil, &adviceQueryError{query: "session_writes_since_human", err: err}
	}
	if slices.Contains(sessionWriteTypes, appending) {
		count = min(count+1, contracts.SessionWritesSinceHumanMax)
	}
	advice.SessionWritesSinceHuman = &count
	if err := s.runAdviceQueryHook(ctx, tx, "your_open_asks"); err != nil {
		return nil, &adviceQueryError{query: "your_open_asks", err: err}
	}
	rows, err := tx.Query(ctx, `
		select id::text, question from asks a
		where issue_key = $1
		  and author->>'kind' = 'session' and author->>'id' = $2
		  and ((`+asks.NodeStateOf("a")+` = 'open' and id::text <> all(coalesce($3::text[], '{}')))
		    or id::text = any(coalesce($5::text[], '{}')))
		order by created_at, id
		limit $4
	`, issueKey, actor.ID, moved.excluded, adviceOpenAskLimit, moved.opened)
	if err != nil {
		return nil, &adviceQueryError{query: "your_open_asks", err: err}
	}
	defer rows.Close()
	for rows.Next() {
		var ask adviceAsk
		if err := rows.Scan(&ask.ID, &ask.Question); err != nil {
			return nil, &adviceQueryError{query: "your_open_asks", err: err}
		}
		advice.YourOpenAsks = append(advice.YourOpenAsks, ask)
	}
	if err := rows.Err(); err != nil {
		return nil, &adviceQueryError{query: "your_open_asks", err: err}
	}
	if opensAQuestion {
		if advice.DeclinedAsks, err = s.declinedAsksAdvice(ctx, tx, route, issueKey); err != nil {
			return nil, err
		}
	}
	if status == model.IssueStatusTriage {
		if advice.LegionManagedStatus, err = s.legionManagedStatusAdvice(ctx, tx, route, issueKey, row); err != nil {
			return nil, err
		}
	}
	return advice, nil
}

func (s *server) legionManagedStatusAdvice(ctx context.Context, tx pgx.Tx, route, issueKey string, row *adviceIssueRow) (*bool, error) {
	var managed bool
	readErr, lostErr := readOnSavepoint(ctx, tx, func(walk pgx.Tx) error {
		if err := s.runAdviceQueryHook(ctx, walk, "legion_managed_status"); err != nil {
			return err
		}
		var err error
		if row != nil {
			managed, err = legionManagedStatusOfRow(ctx, walk, issueKey, row.project, row.parent, row.labels)
		} else {
			managed, err = legionManagedStatus(ctx, walk, issueKey)
		}
		return err
	})
	if lostErr != nil {
		return nil, &adviceQueryError{query: "legion_managed_status", err: errors.Join(readErr, lostErr)}
	}
	if readErr != nil {
		s.logAdviceError(route, issueKey, "legion_managed_status", readErr)
		return nil, nil
	}
	return &managed, nil
}

func (s *server) declinedAsksAdvice(ctx context.Context, tx pgx.Tx, route, issueKey string) ([]adviceDeclinedAsk, error) {
	var declined []adviceDeclinedAsk
	readErr, lostErr := readOnSavepoint(ctx, tx, func(read pgx.Tx) error {
		var err error
		declined, err = s.readDeclinedAsks(ctx, read, issueKey)
		return err
	})
	if lostErr != nil {
		return nil, &adviceQueryError{query: "declined_asks", err: errors.Join(readErr, lostErr)}
	}
	if readErr != nil {
		s.logAdviceError(route, issueKey, "declined_asks", readErr)
		return nil, nil
	}
	return declined, nil
}

const declinedAskHeadUnits = 200

func declinedAskHead(body string) string {
	head, cut := text.HeadUnits16(strings.Join(strings.Fields(body), " "), declinedAskHeadUnits)
	if cut {
		return head + "…"
	}
	return head
}

const declinedResolution = `resolution->>'kind' = '` + model.AskResolutionDeclined + `'`

func (s *server) readDeclinedAsks(ctx context.Context, tx pgx.Tx, issueKey string) ([]adviceDeclinedAsk, error) {
	if err := s.runAdviceQueryHook(ctx, tx, "declined_asks"); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `
		select a.id::text, a.question, coalesce(r.resolution->>'reason', '')
		from asks a
		cross join lateral (select `+asks.NodeResolutionOf("a")+` as resolution) r
		where a.issue_key = $1 and r.`+declinedResolution+`
		order by a.created_at, a.id
	`, issueKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var declined []adviceDeclinedAsk
	for rows.Next() {
		var ask adviceDeclinedAsk
		if err := rows.Scan(&ask.ID, &ask.Question, &ask.Note); err != nil {
			return nil, err
		}
		ask.Question = declinedAskHead(ask.Question)
		ask.Note = declinedAskHead(ask.Note)
		declined = append(declined, ask)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return declined, nil
}

func (s *server) runAdviceQueryHook(ctx context.Context, tx pgx.Tx, query string) error {
	if s.adviceQueryHook == nil {
		return nil
	}
	return s.adviceQueryHook(ctx, tx, query)
}

func (s *server) writeAdvice(
	ctx context.Context,
	tx pgx.Tx,
	route string,
	issueKey string,
	actor model.Actor,
	asks adviceAsks,
	status string,
	appending string,
	opensAQuestion bool,
) *writeAdvice {
	return s.adviseWrite(ctx, tx, route, issueKey, actor, asks, status, appending, opensAQuestion, nil)
}

type adviceIssueRow struct {
	project string
	parent  *string
	labels  []string
}

func (s *server) writeAdviceBefore(
	ctx context.Context,
	tx pgx.Tx,
	route string,
	issueKey string,
	actor model.Actor,
	status string,
	row adviceIssueRow,
	asks adviceAsks,
) *writeAdvice {
	return s.adviseWrite(ctx, tx, route, issueKey, actor, asks, status, "", false, &row)
}

func (s *server) adviseWrite(
	ctx context.Context,
	tx pgx.Tx,
	route string,
	issueKey string,
	actor model.Actor,
	asks adviceAsks,
	status string,
	appending string,
	opensAQuestion bool,
	row *adviceIssueRow,
) *writeAdvice {
	if actor.Kind != "session" {
		return &writeAdvice{YourOpenAsks: []adviceAsk{}, IssueStatus: status, SessionWritesSinceHuman: new(int)}
	}
	var advice *writeAdvice
	readErr, lostErr := readOnSavepoint(ctx, tx, readUnderBound(ctx, adviceTimeoutSetting, func(adviceTx pgx.Tx) error {
		var err error
		advice, err = s.computeWriteAdvice(ctx, adviceTx, route, issueKey, actor, asks, status, appending, opensAQuestion, row)
		return err
	}))
	if err := errors.Join(readErr, lostErr); err != nil {
		query := "savepoint"
		if queryErr := (*adviceQueryError)(nil); lostErr == nil && errors.As(readErr, &queryErr) {
			query = queryErr.query
		}
		s.logAdviceError(route, issueKey, query, err)
		return nil
	}
	return advice
}

func (s *server) logAdviceError(route, issueKey, query string, err error) {
	s.log().Warn("dispatch: write advice omitted", "route", route, "issue", issueKey, "query", query, "error", docs.LoggedError(err))
}

const adviceTimeoutSetting = "set local statement_timeout = '500ms'"

var readSavepoints atomic.Uint64

func readOnSavepoint(ctx context.Context, tx pgx.Tx, read func(pgx.Tx) error) (readErr, lostErr error) {
	savepoint := "read_on_savepoint_" + strconv.FormatUint(readSavepoints.Add(1), 10)
	if _, err := tx.Exec(ctx, "savepoint "+savepoint); err != nil {
		return nil, err
	}
	readErr = read(tx)
	end := "rollback to savepoint " + savepoint + "; release savepoint " + savepoint
	_, err := tx.Exec(ctx, end)
	if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) && pgErr.Code == "57014" {
		if readErr == nil {
			readErr = fmt.Errorf("the rollback to the read's savepoint was cancelled, so it ran again: %w", err)
		}
		_, err = tx.Exec(ctx, end)
	}
	return readErr, err
}

func readUnderBound(ctx context.Context, bound string, read func(pgx.Tx) error) func(pgx.Tx) error {
	return func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, bound); err != nil {
			return &adviceQueryError{query: "statement_timeout", err: err}
		}
		err := read(tx)
		if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) {
			return err
		}
		if _, resetErr := tx.Exec(ctx, "set local statement_timeout = default"); resetErr != nil && err == nil {
			return &adviceQueryError{query: "statement_timeout_reset", err: resetErr}
		}
		return err
	}
}

type documentBlocks struct {
	DecisionBlocks  int              `json:"decision_blocks"`
	UnparsedOpeners *unparsedOpeners `json:"unparsed_openers,omitempty"`
}

type unparsedOpeners struct {
	Count    int      `json:"count"`
	Examples []string `json:"examples"`
}

type editBlocks struct {
	DecisionBlocksAdded int                  `json:"decision_blocks_added"`
	DecisionBlockChecks []decisionBlockCheck `json:"decision_block_checks,omitempty"`
}

type decisionBlockCheck struct {
	BlockID     string                    `json:"block_id"`
	Question    string                    `json:"question"`
	Suggestions *displaymodel.Suggestions `json:"suggestions"`
}

type supersededApproval struct {
	ApprovedVersion int    `json:"approved_version"`
	CarriesVersion  *int   `json:"carries_version"`
	Version         int    `json:"version"`
	ApprovedBy      string `json:"approved_by"`
	// The review's kind, so a reader can tell a person's approval, which a later version can carry,
	// from a parent architect's, which names its versions and never carries (docs.ReviewKinds).
	Kind        string                   `json:"kind,omitempty" enum:"person,plan_review,parent_owner"`
	DesignGates []supersededApprovalGate `json:"design_gates,omitempty"`
}

type supersededApprovalGate struct {
	Issue string `json:"issue"`
	// kept for one release: steps-write-admits
	Step string `json:"step" enum:"decisions,criteria,spec"`
}

func (s *server) supersededApprovalAdvice(
	ctx context.Context,
	tx pgx.Tx,
	ledger *docs.Ledger,
	route string,
	issueKey string,
	artifactID string,
	version int,
) *supersededApproval {
	if review, queued := ledger.PendingReview(artifactID); queued {
		return supersededBy(&review, version)
	}
	var approval *supersededApproval
	var gates []supersededApprovalGate
	readErr, lostErr := readOnSavepoint(ctx, tx, readUnderBound(ctx, adviceTimeoutSetting, func(adviceTx pgx.Tx) error {
		var err error
		if approval, err = newestReviewAsApproval(ctx, adviceTx, artifactID, version); err != nil || approval == nil {
			return err
		}
		gates, err = supersededApprovalGates(ctx, adviceTx, artifactID)
		return err
	}))
	if err := errors.Join(readErr, lostErr); err != nil {
		s.logAdviceError(route, issueKey, "superseded_approval", err)
	}
	if lostErr != nil || approval == nil {
		return nil
	}
	if readErr == nil {
		approval.DesignGates = gates
	}
	return approval
}

func supersededApprovalGates(ctx context.Context, q store.Queryer, artifactID string) ([]supersededApprovalGate, error) {
	rows, err := q.Query(ctx, `
		select g.issue, g.step
		from design_gates g
		join issues i on i.key = g.issue
		join projects p on p.key = i.project_key
		where g.artifact_id = $1 and i.status <> 'done'
		  and g.step = any($2::text[]) -- kept for one release: design-gate-rows
		  and coalesce(g.holds, g.step = any(p.gated_steps) or (g.step = $3 and p.gated_steps = array[$4]::text[])) -- kept for one release: check-narrowings
		order by g.issue, array_position($2::text[], g.step)
	`, artifactID, model.GatedStepsKnown,
		// kept for one release: check-narrowings
		model.GatedStepSpec, inboxsql.RetiredDecisionsStep)
	if err != nil {
		return nil, fmt.Errorf("read the design gates this document records: %w", err)
	}
	defer rows.Close()
	var gates []supersededApprovalGate
	for rows.Next() {
		var gate supersededApprovalGate
		if err := rows.Scan(&gate.Issue, &gate.Step); err != nil {
			return nil, err
		}
		gates = append(gates, gate)
	}
	return gates, rows.Err()
}

func newestReviewAsApproval(ctx context.Context, q store.Queryer, artifactID string, version int) (*supersededApproval, error) {
	review, err := docs.NewestReview(ctx, q, artifactID)
	if err != nil {
		return nil, fmt.Errorf("read the document's newest review: %w", err)
	}
	return supersededBy(review, version), nil
}

func supersededBy(review *model.ArtifactReview, version int) *supersededApproval {
	if review == nil || review.State != "approved" || review.Version != version-1 {
		return nil
	}
	return &supersededApproval{
		ApprovedVersion: review.Version,
		CarriesVersion:  review.CarriesVersion,
		Version:         version,
		ApprovedBy:      review.Actor.ID,
		Kind:            review.Kind,
	}
}

type movedApprovalRequest struct {
	AskID     string                  `json:"ask_id"`
	Issue     string                  `json:"issue,omitempty"`
	Project   string                  `json:"project,omitempty"`
	Documents []movedApprovalDocument `json:"documents"`
}

type movedApprovalDocument struct {
	ArtifactID       string `json:"artifact_id"`
	Name             string `json:"name"`
	Primary          bool   `json:"primary"`
	Role             string `json:"role,omitempty"`
	RequestedVersion int    `json:"requested_version"`
	Version          int    `json:"version"`
}

func (s *server) movedApprovalRequestAdvice(
	ctx context.Context,
	tx pgx.Tx,
	ledger *docs.Ledger,
	route string,
	issueKey string,
	artifactID string,
) *movedApprovalRequest {
	var moved *movedApprovalRequest
	readErr, lostErr := readOnSavepoint(ctx, tx, readUnderBound(ctx, adviceTimeoutSetting, func(adviceTx pgx.Tx) error {
		var err error
		moved, err = readMovedApprovalRequest(ctx, adviceTx, ledger, artifactID)
		return err
	}))
	if err := errors.Join(readErr, lostErr); err != nil {
		s.logAdviceError(route, issueKey, "moved_approval_request", err)
		return nil
	}
	return moved
}

func readMovedApprovalRequest(ctx context.Context, q pgx.Tx, ledger *docs.Ledger, artifactID string) (*movedApprovalRequest, error) {
	ask := ledger.Asks.Approval(artifactID)
	if ask == nil {
		var err error
		if ask, err = docs.OpenApprovalAsk(ctx, q, artifactID); err != nil || ask == nil {
			return nil, err
		}
	}
	if ask.State != "open" || ask.Approval == nil {
		return nil, nil
	}
	if !docs.ApprovalAwaitsHandBack(ask.Approval.Documents) {
		return nil, nil
	}
	rows, err := movedApprovalArtifacts(ctx, q, ask.Approval.Documents)
	if err != nil {
		return nil, err
	}
	moved := &movedApprovalRequest{
		AskID:     ask.ID,
		Documents: make([]movedApprovalDocument, 0, len(ask.Approval.Documents)),
	}
	if lead, ok := rows[ask.Approval.Documents[0].ArtifactID]; ok {
		if lead.IssueKey != nil {
			moved.Issue = *lead.IssueKey
		} else {
			moved.Project = lead.Project
		}
	}
	for _, document := range ask.Approval.Documents {
		entry := movedApprovalDocument{
			ArtifactID:       document.ArtifactID,
			Name:             document.Name,
			RequestedVersion: document.RequestedVersion,
			Version:          document.Version,
		}
		if artifact, ok := rows[document.ArtifactID]; ok {
			entry.Name = artifact.Name
			entry.Primary = artifact.Primary
			entry.Role = documentRoleOf(artifact)
		}
		moved.Documents = append(moved.Documents, entry)
	}
	return moved, nil
}

func movedApprovalArtifacts(
	ctx context.Context,
	q store.Queryer,
	documents []model.AskApprovalDocument,
) (map[string]model.Artifact, error) {
	ids := make([]string, len(documents))
	for index, document := range documents {
		ids[index] = document.ArtifactID
	}
	rows, err := q.Query(ctx, `
		select `+docs.ArtifactColumns+`
		from artifacts`+docs.ArtifactDeletionJoin+` where id::text = any($1::text[])
	`, ids)
	if err != nil {
		return nil, fmt.Errorf("read the documents an approval request names: %w", err)
	}
	artifacts, err := collectArtifacts(rows)
	if err != nil {
		return nil, fmt.Errorf("read the documents an approval request names: %w", err)
	}
	byID := make(map[string]model.Artifact, len(artifacts))
	for _, artifact := range artifacts {
		byID[artifact.ID] = artifact
	}
	return byID, nil
}

type documentWriteAdvice struct {
	*documentBlocks
	*editBlocks
	SupersededApproval   *supersededApproval   `json:"superseded_approval,omitempty"`
	MovedApprovalRequest *movedApprovalRequest `json:"moved_approval_request,omitempty"`
}

const (
	unparsedOpenerExamples = 3
	unparsedOpenerContext  = 16
	unparsedOpenerSpan     = 80
)

var typedOpening = regexp.MustCompile(`:{3,}[A-Za-z0-9_-]+\{`)

func readDocumentBlocks(markdown string) *documentBlocks {
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		slog.Warn("dispatch: ask block count failed", "error", docs.LoggedError(err))
		return nil
	}
	return documentBlocksOf(tree)
}

func documentBlocksOf(tree *pmdoc.Node) *documentBlocks {
	blocks := &documentBlocks{}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		switch {
		case pmdoc.TypeWaitsOnPerson(node.Type):
			blocks.DecisionBlocks++
		case node.Type == "code_block":
			return true
		}
		blocks.readOpenersAsText(node)
		return true
	})
	return blocks
}

func documentBlocksFor(readBack *pmdoc.Node, markdown string) *documentBlocks {
	if readBack != nil {
		return documentBlocksOf(readBack)
	}
	return readDocumentBlocks(markdown)
}

func (blocks *documentBlocks) readOpenersAsText(node *pmdoc.Node) {
	var run strings.Builder
	flush := func() {
		text := run.String()
		run.Reset()
		for _, match := range typedOpening.FindAllStringIndex(text, -1) {
			if blocks.UnparsedOpeners == nil {
				blocks.UnparsedOpeners = &unparsedOpeners{Examples: []string{}}
			}
			blocks.UnparsedOpeners.Count++
			if len(blocks.UnparsedOpeners.Examples) < unparsedOpenerExamples {
				blocks.UnparsedOpeners.Examples = append(blocks.UnparsedOpeners.Examples, openerExample(text, match[0], match[1]))
			}
		}
	}
	for _, child := range node.Children {
		if child.Type == "text" && !slices.ContainsFunc(child.Marks, func(mark pmdoc.Mark) bool { return mark.Type == "inlineCode" }) {
			run.WriteString(child.Text)
			continue
		}
		flush()
	}
	flush()
}

func openerExample(text string, start, end int) string {
	from := max(0, start-unparsedOpenerContext)
	for from > 0 && !utf8.RuneStart(text[from]) {
		from--
	}
	to := min(len(text), max(end, start+unparsedOpenerSpan))
	if brace := strings.IndexByte(text[end:to], '}'); brace >= 0 {
		to = end + brace + 1
	}
	for to < len(text) && !utf8.RuneStart(text[to]) {
		to++
	}
	example := text[from:to]
	if from > 0 {
		example = "…" + example
	}
	return example
}

type advisedResponse struct {
	payload any
	advice  any
}

func (response advisedResponse) MarshalJSON() ([]byte, error) {
	payload, err := json.Marshal(response.payload)
	if err != nil {
		return nil, err
	}
	if len(payload) < 2 || payload[0] != '{' || payload[len(payload)-1] != '}' {
		return nil, fmt.Errorf("write advice payload must be a JSON object")
	}
	advice, err := json.Marshal(response.advice)
	if err != nil {
		return nil, err
	}
	key := `"advice":`
	if len(payload) > 2 {
		key = "," + key
	}
	return slices.Concat(payload[:len(payload)-1], []byte(key), advice, []byte("}")), nil
}

func withAdvice(payload any, advice *writeAdvice) any {
	if advice == nil {
		return payload
	}
	return advisedResponse{payload: payload, advice: advice}
}

func withRawAdvice(payload any, advice any) any {
	return advisedResponse{payload: payload, advice: advice}
}
