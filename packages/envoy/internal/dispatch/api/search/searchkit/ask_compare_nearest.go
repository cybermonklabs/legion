package searchkit

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks/compare"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// NearestAsks finds the answered questions whose copies in meaning_vectors are nearest to a new
// question's vectors. It groups the distances before it orders them, so Postgres cannot take the
// order from a graph of meaning_vectors: that walk is not exact, and a question that the viewer may not
// read could take the place of another in it. It picks the questions of the project before it reads
// their copies, so the questions of other projects cost no read of the graph.
type NearestAsks struct{ server *Server }

var _ compare.Finder = NearestAsks{}

// NewNearestAsks returns a NearestAsks that reads the store of server and embeds with its embedder.
func NewNearestAsks(server *core.Server) NearestAsks { return NearestAsks{server: Of(server)} }

const (
	nearestLimit = 1
	nearestWait  = 3 * time.Second
)

func (s *Server) nearestTurn(ctx context.Context) (done func(), err error) {
	s.NearestTurnsOnce.Do(func() { s.NearestTurns = semaphore.NewWeighted(nearestLimit) })
	waiting, stop := s.Clock().WithTimeout(ctx, nearestWait)
	defer stop()
	if err := s.NearestTurns.Acquire(waiting, 1); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, compare.ErrBusy
	}
	return func() { s.NearestTurns.Release(1) }, nil
}

var (
	errNoEmbedder             = errors.New("find the nearest answered questions: the server has no embedder")
	errMeaningVectorsUnfilled = errors.New("find the nearest answered questions: no read says that the fill of meaning_vectors has ended, so a question can lack its copy")
)

var nearestAsksSQL = `
with sought as materialized (
  select literal::vector::halfvec(1536) as vector from unnest($1::text[]) literal
),
placed as materialized (
  select k.id, k.project_key
    from ` + askrows.Judged(askrows.ID, askrows.IssueKey, askrows.Kind, askrows.ProjectKey) + ` k
    join projects p on p.key = k.project_key
   where (k.project_key = $2 or k.issue_key = $3) and k.kind = 'question'
     and p.visibility <> 'private'
     and exists (select from projects home where home.key = $2 and home.visibility <> 'private')
     and ` + searchPlanNeutral(access.ProjectClause("k.project_key", "$7")) + `
),
answered as materialized (
  select k.id, placed.project_key
    from placed
    join ` + askrows.Judged(askrows.ID, askrows.AnsweredAt) + ` k on k.id = placed.id
   where k.answered_at < $4
     and ` + searchPlanNeutral(refs.VisibleKind("ask", "k.id::text", "$6")) + `
)
select answered.id::text
  from answered
  join meaning_vectors v on v.project_key = answered.project_key and v.kind = 'ask_part'
   and v.owner_id = answered.id::text and v.model = $5
 cross join sought
 group by answered.id
 order by min(v.embedding <=> sought.vector), answered.id
 limit $8
`

func nearestAsksArguments(vectors [][]float32, identity string, sought compare.Sought) []any {
	literals := make([]string, len(vectors))
	for index, vector := range vectors {
		literals[index] = embed.Literal(vector)
	}
	return []any{literals, sought.Project, sought.Parent, sought.AnsweredBefore, identity,
		refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(sought.Viewer), sought.Limit}
}

var nearestAsksScan = []string{searchClientConnectionCheck, core.SearchCustomPlans}

// Vectors gives one vector for each window of the sought question, as its stored vectors are made.
func (n NearestAsks) Vectors(ctx context.Context, sought compare.Sought) ([][]float32, error) {
	if n.server.Deps.Embedder == nil {
		return nil, errNoEmbedder
	}
	windows := refs.ItemWindows(sought.Question, refs.AskParts(model.Ask{Question: sought.Question, Options: sought.Options}), nil)
	texts := make([]string, len(windows))
	for index, window := range windows {
		texts[index] = window.Text
	}
	vectors, err := embed.FirstOf(n.server.queryEmbedders()...).Embed(ctx, texts, embed.InputDocument)
	if err != nil {
		return nil, fmt.Errorf("embed the new question: %w", err)
	}
	return vectors, nil
}

// Nearest gives the ids of the questions nearest to the vectors of the sought one, nearest first, and
// those equally near by id. A private project gives none, and neither does any project to a question of
// a private one. It answers an error while no read says that the fill of meaning_vectors has ended,
// so that a comparison that could miss a question is not made.
func (n NearestAsks) Nearest(ctx context.Context, sought compare.Sought, vectors [][]float32) ([]string, error) {
	s := n.server
	if err := requireSearchViewer(sought.Viewer); err != nil {
		return nil, err
	}
	if s.meaningVectorsFillOn(ctx, s.Deps.Store.Pool) != core.FillDone {
		return nil, errMeaningVectorsUnfilled
	}
	done, err := s.nearestTurn(ctx)
	if err != nil {
		return nil, fmt.Errorf("wait to read the nearest answered questions: %w", err)
	}
	defer done()
	tx, err := s.BeginSearchScan(ctx, nearestAsksScan, s.StatementBound())
	if err != nil {
		return nil, fmt.Errorf("begin the read of the nearest answered questions: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	rows, err := tx.Query(ctx, nearestAsksSQL, nearestAsksArguments(vectors, s.Deps.Embedder.Identity(), sought)...)
	if err != nil {
		return nil, fmt.Errorf("read the nearest answered questions: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the nearest answered questions: %w", err)
	}
	return found, nil
}
