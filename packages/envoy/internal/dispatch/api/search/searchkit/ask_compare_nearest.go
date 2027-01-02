package searchkit

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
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

// NearestAsks finds the answered questions whose stored vectors are nearest to a new question's. It
// walks the project's own index of questions, once for each vector of the new one, so a question of
// another project takes no place in it. It keeps a question whose text changed since its vector was
// made, which a search leaves out: one that was answered a moment ago is the likeliest repeat.
//
// Before each project's vectors stand in meaning_vectors, where a walk cannot answer whole, and for a
// parent issue of another project, it compares every answered question. That statement groups the
// distances before it orders them, so Postgres cannot take the order from the index that all projects
// share, where a hidden question can take the place of another. It does not join the new question's
// vectors, because each row that Postgres sorts would hold a copy of them.
type NearestAsks struct{ server *Server }

var _ compare.Finder = NearestAsks{}

// NewNearestAsks returns a NearestAsks that reads the store of server and embeds with its embedder.
func NewNearestAsks(server *core.Server) NearestAsks { return NearestAsks{server: Of(server)} }

const (
	nearestLimit = 2
	nearestWait  = 3 * time.Second
)

const (
	nearestReadIndex       = "index"
	nearestReadSmall       = "small"
	nearestReadFillNotDone = "fill_not_done"
	nearestReadFillUnread  = "fill_unread"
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

var errNoEmbedder = errors.New("find the nearest answered questions: the server has no embedder")

var (
	nearestAsksSQL         = nearestAsksIn(`(k.project_key = $2 or k.issue_key = $3)`)
	nearestAsksOfParentSQL = nearestAsksIn(`k.issue_key = $3 and k.project_key <> $2`)
)

func nearestAsksIn(place string) string {
	return `
with sought as materialized (
  select literal::vector as vector from unnest($1::text[]) literal
),
placed as materialized (
  select k.id
    from ` + askrows.Judged(askrows.ID, askrows.IssueKey, askrows.Kind, askrows.ProjectKey) + ` k
    join projects p on p.key = k.project_key
   where ` + place + ` and k.kind = 'question'
     and p.visibility <> 'private'
     and exists (select from projects home where home.key = $2 and home.visibility <> 'private')
     and ` + searchPlanNeutral(access.ProjectClause("k.project_key", "$7")) + `
),
answered as materialized (
  select k.id
    from placed
    join ` + askrows.Judged(askrows.ID, askrows.AnsweredAt) + ` k on k.id = placed.id
   where k.answered_at < $4
     and ` + searchPlanNeutral(refs.VisibleKind("ask", "k.id::text", "$6")) + `
)
select answered.id::text, min((select min(e.embedding <=> sought.vector) from sought)) as distance
  from answered
  join embeddings e on e.kind = 'ask_part' and split_part(e.id, '#', 1) = 'ask/' || answered.id::text
   and e.embedding is not null and e.model = $5
 group by answered.id
 order by distance, answered.id
 limit $8
`
}

func nearestAsksArguments(vectors [][]float32, identity string, sought compare.Sought) []any {
	literals := make([]string, len(vectors))
	for index, vector := range vectors {
		literals[index] = embed.Literal(vector)
	}
	return []any{literals, sought.Project, sought.Parent, sought.AnsweredBefore, identity,
		refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(sought.Viewer), sought.Limit}
}

var nearestAnsweredArm = &meaningVectorArmKind{
	name: "nearest_answered", kind: "ask_part", search: searchAskKind, exactWhenUnwalkable: true, exactWhenShort: true,
	changedTexts: true,
	graph:        meaningGraphKind("ask"), relations: []string{"asks", "issues", "artifacts", "projects", "document_blocks", "graph_tuples"},
	selection: `k.id, k.answered_at`,
	reads:     meaningVectorAskOwners(`v.owner_id::uuid`, askrows.Kind, askrows.AnsweredAt),
	live: func(credential string) string {
		return `coalesce(i.project_key, a.project_key) = v.project_key
     and k.kind = 'question' and k.answered_at is not null
     and ` + meaningVectorTestNeutral(`exists (select from projects home where home.key = v.project_key and home.visibility <> 'private')`) + `
     and ` + searchPlanNeutral(refs.VisibleKind("ask", "(case when e.id is not null then k.id end)::text", credential))
	},
	readable: searchReadable("v.project_key"),
	filters:  func(searchWindow) string { return "" },
	projection: `nearest_answered as (
  select distinct on (near.id) 'ask' as kind, 'meaning' as list, null::text as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id,
         near.id::text, null::text as block_id, null::text as window_id, null::text[] as covers, null::text as issue_title, null::text as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, near.answered_at as updated_at, false as own, near.distance as r
    from nearest_answered_candidates near
   order by near.id, near.distance
),
`,
}

type nearestAsk struct {
	id       string
	distance float64
}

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
// a private one. read is "index" where it walked the project's own index, and "small" where it compared
// every question of a project so small that a walk would not be faster. Else it names why it compared
// every answered question of a large one: "fill_not_done", "fill_unread", "walk_short" where the walk
// found too few, or the cause in the word that a search's record has for it.
func (n NearestAsks) Nearest(ctx context.Context, sought compare.Sought, vectors [][]float32) (ids []string, read string, err error) {
	s := n.server
	if err := requireSearchViewer(sought.Viewer); err != nil {
		return nil, "", err
	}
	done, err := s.nearestTurn(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("wait to read the nearest answered questions: %w", err)
	}
	defer done()
	fill := s.meaningVectorsFillOn(ctx, s.Deps.Store.Pool)
	tx, err := s.BeginMeaningScan(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("begin the read of the nearest answered questions: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	found, read, err := s.nearestAsks(ctx, tx, fill, sought, vectors)
	if err != nil {
		return nil, read, fmt.Errorf("read the nearest answered questions: %w", err)
	}
	slices.SortFunc(found, func(a, b nearestAsk) int {
		return cmp.Or(cmp.Compare(a.distance, b.distance), cmp.Compare(a.id, b.id))
	})
	for _, ask := range found {
		if len(ids) < sought.Limit && !slices.Contains(ids, ask.id) {
			ids = append(ids, ask.id)
		}
	}
	return ids, read, nil
}

func (s *Server) nearestAsks(
	ctx context.Context, tx pgx.Tx, fill core.FillState, sought compare.Sought, vectors [][]float32,
) (found []nearestAsk, read string, err error) {
	statement := nearestAsksSQL
	switch fill {
	case core.FillNotDone:
		read = nearestReadFillNotDone
	case core.FillUnread:
		read = nearestReadFillUnread
	default:
		found, read, err = s.walkNearestAsks(ctx, tx, sought, vectors)
		if left, leftOut := errors.AsType[*meaningSlicesLeftOutError](err); leftOut {
			read = strings.Join(left.causes, ",")
		} else if err != nil || sought.Parent == nil {
			return found, read, err
		} else {
			statement = nearestAsksOfParentSQL
		}
	}
	more, err := readNearestAsks(ctx, tx, statement, nearestAsksArguments(vectors, s.Deps.Embedder.Identity(), sought))
	return append(found, more...), read, err
}

func readNearestAsks(ctx context.Context, tx pgx.Tx, statement string, arguments []any) ([]nearestAsk, error) {
	rows, err := tx.Query(ctx, statement, arguments...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ask nearestAsk, err error) {
		return ask, row.Scan(&ask.id, &ask.distance)
	})
}

func (s *Server) walkNearestAsks(
	ctx context.Context, tx pgx.Tx, sought compare.Sought, vectors [][]float32,
) (found []nearestAsk, read string, err error) {
	parameters := SearchParameters{Project: sought.Project, Kinds: SearchNoKind &^ (1 << searchAskKind), Viewer: sought.Viewer, Clock: s.Clock()}
	arms := []*meaningVectorArmKind{nearestAnsweredArm}
	read = nearestReadSmall
	for _, vector := range vectors {
		queue, err := s.runRelatedMeaningQueue(ctx, tx, core.FillDone, parameters, arms, meaningVectorReadProjects(parameters), vector, s.Deps.Embedder.Identity())
		if err != nil {
			return nil, read, err
		}
		if why := queue.readExactlyBecause(); len(why) > 0 {
			read = strings.Join(why, ",")
		} else if read == nearestReadSmall && len(queue.reach().walked[searchAskKind]) > 0 {
			read = nearestReadIndex
		}
		var near []struct {
			ID         string    `json:"id"`
			AnsweredAt time.Time `json:"updated_at"`
			Distance   float64   `json:"r"`
		}
		if err := json.Unmarshal([]byte(queue.answers(arms)[0].(string)), &near); err != nil {
			return nil, read, fmt.Errorf("read the questions that a walk found: %w", err)
		}
		for _, ask := range near {
			if ask.AnsweredAt.Before(sought.AnsweredBefore) {
				found = append(found, nearestAsk{ask.ID, ask.Distance})
			}
		}
	}
	return found, read, nil
}
