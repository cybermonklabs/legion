package usecases

import (
	"context"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/requirements-as-nodes", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Mark the issue to hold its requirements and checks as nodes alone (POST " +
			"/api/v2/issues/{key}/node-operations writes them), a person's own act: a credential that does not hold approve, " +
			"which a signed-in browser's does, is 403 SETTLE_NOT_PERMITTED. The mark is a value of the issue's node, and no route " +
			"takes it away. While a current document of the issue, one that is neither deleted nor retired, holds a " +
			"`:::requirement` or `:::check` block, the mark is 409 ISSUE_HOLDS_REQUIREMENT_BLOCKS naming each block, and nothing " +
			"is written. A marked issue is not marked again: that call writes nothing. Either way it answers 200 with the issue " +
			"as GET /api/v2/issues/{key} answers it, requirements_as_nodes true. The write appends no event. On a marked issue " +
			"a document write that adds a requirement or a check block is 400 REQUIREMENT_IS_A_NODE, and a block a person adds " +
			"in the browser editor stays as text, which GET /api/v2/issues/{key}/coverage names as a gap.",
		Handler:  (&Server{Server: s}).markRequirementsAsNodes,
		Resource: "requirements-as-nodes", Kind: routing.KindSingleton, Key: "{key}",
		Shape: core.RouteShape{Status: http.StatusOK, Response: apiissues.IssueReadV2{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal,
			{Condition: apicode.RequirementsAsNodesWithoutApprove, Code: apicode.SettleNotPermitted},
			{Condition: apicode.RequirementBlocksLeft, Code: apicode.IssueHoldsRequirementBlocks},
		},
	}
})

func (s *Server) markRequirementsAsNodes(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	credential, ok := s.AdmittedCredential(w, r)
	if !ok {
		return
	}
	if !credential.Holds(model.ScopeApprove) {
		core.WriteError(w, r, apicode.SettleNotPermitted, "marking "+key+" requirements_as_nodes is a person's own act: it needs a credential that holds approve")
		return
	}
	writer, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwners(ctx, tx, store.IssueOwner(key))
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	marked, err := graphstore.RequirementsAsNodes(ctx, tx, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !marked {
		blocks, err := documentkit.Of(s.Server).RequirementBlocksOf(ctx, tx, key)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if len(blocks) > 0 {
			named := make([]string, len(blocks))
			for index, block := range blocks {
				named[index] = block.Ref + " (" + block.Type + ")"
			}
			core.WriteError(w, r, apicode.IssueHoldsRequirementBlocks, key+" still holds "+strings.Join(named, ", ")+
				": write each as a node with dispatch requirement or dispatch check, take the block out of its document, then mark the issue")
			return
		}
		at, err := issuekit.TransactionNow(ctx, tx)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := graphstore.Write(ctx, tx, nil, []graphstore.Tuple{{
			FromKind: graphstore.KindIssue, FromID: key, Attribute: graphstore.AttributeRequirementsAsNodes,
			ToKind: graphstore.KindValue, ToID: "true", At: at, Who: writer, SourceEvent: graphstore.NoEvent, Asserted: true,
		}}); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer, err := s.issueReadV2(r, key, apiissues.IssueReadV2Query{})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}
