package usecases

import (
	"bytes"

	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func keptPlacesOf(stored []byte) []requestkit.KeptPlace {
	var places []requestkit.KeptPlace
	if holdKeptPlaces(json.NewDecoder(bytes.NewReader(stored)), stored, &places) != nil {
		return nil
	}
	return places
}

func holdKeptPlaces(decoder *json.Decoder, stored []byte, places *[]requestkit.KeptPlace) error {
	opened, err := decoder.Token()
	if err != nil {
		return err
	}
	switch opened {
	case json.Delim('['):
		for decoder.More() {
			if err := holdKeptPlaces(decoder, stored, places); err != nil {
				return err
			}
		}
	case json.Delim('{'):
		var result, refusal bool
		var offers, nearCopies []requestkit.KeptPlace
		var candidates *requestkit.KeptPlace
		var text requestkit.KeptSpan
		for first := true; decoder.More(); first = false {
			before := int(decoder.InputOffset())
			token, err := decoder.Token()
			if err != nil {
				return err
			}
			name, _ := token.(string)
			if !requestkit.KeptMembers[name] {
				if err := holdKeptPlaces(decoder, stored, places); err != nil {
					return err
				}
				continue
			}
			var member json.RawMessage
			if err := decoder.Decode(&member); err != nil {
				return err
			}
			end := int(decoder.InputOffset())
			start := end - len(member)
			whole := requestkit.KeptSpan{Start: before, End: end}
			if first {
				whole.End = requestkit.AfterComma(stored, end)
			}
			switch name {
			case "outcome":
				result = len(member) > 0 && member[0] == '"'
			case "code":
				var code string
				refusal = json.Unmarshal(member, &code) == nil && code == apicode.PossibleDuplicate.Name()
			case "error":
				text = requestkit.KeptSpan{Start: start, End: end}
			case "related", "other_projects":
				if names := requestkit.KeptNameList(member, start, requestkit.OfferReader); len(names) > 0 {
					offers = append(offers, requestkit.KeptPlace{Names: names})
				}
			case "design_gates":
				if names := requestkit.KeptNameList(member, start, requestkit.NearCopyReader); len(names) > 0 {
					*places = append(*places, requestkit.KeptPlace{Names: names, Member: whole})
				}
			case "title_matches":
				if names := requestkit.KeptNameList(member, start, requestkit.NearCopyReader); len(names) > 0 {
					nearCopies = append(nearCopies, requestkit.KeptPlace{Names: names})
				}
			case "candidates":
				if names := requestkit.KeptNameList(member, start, requestkit.NearCopyReader); len(names) > 0 {
					candidates = &requestkit.KeptPlace{Names: names}
				}
			case "likely_duplicate":
				if named, ok := requestkit.KeptNameOf(member, requestkit.NearCopyReader); ok {
					named.Start, named.End = whole.Start, whole.End
					nearCopies = append(nearCopies, requestkit.KeptPlace{Names: []requestkit.KeptName{named}})
				}
			case "near_copy_check":
				var note string
				if json.Unmarshal(member, &note) != nil {
					break
				}
				if key, ok := graph.NearCopyCheckUnrecordedKey(note); ok {
					stand, _ := json.Marshal(graph.NearCopyCheckUnrecordedUnreadable)
					nearCopies = append(nearCopies, requestkit.KeptPlace{
						Names:      []requestkit.KeptName{{Kind: "issue", Id: key, Reader: requestkit.NearCopyReader, Start: start, End: end}},
						Unreadable: stand,
					})
				}
			}
		}
		if result {
			*places = append(append(*places, offers...), nearCopies...)
		}
		if refusal && candidates != nil {
			candidates.Text = text
			*places = append(*places, *candidates)
		}
	default:
		return nil
	}
	_, err = decoder.Token()
	return err
}

var keptNamesReadableQuery = `
select named.place
  from unnest($1::text[], $2::text[], $3::boolean[]) with ordinality as named (kind, id, near, place)
 where case when named.near
       then named.kind = 'issue'
            and ` + refs.VisibleKind("issue", "named.id", "$5") + `
            and ` + access.IssueProjectClause("named.id", "$6") + `
       else ` + refs.VisibleEnd(searchkit.SearchRowKinds, `case named.kind when 'document' then 'artifact' else named.kind end`, "named.id", false, "$4") + `
            and case named.kind
              when 'issue' then ` + access.IssueProjectClause("named.id", "$6") + `
              when 'document' then exists (select from artifacts a
                where a.id = ` + store.CastableUUID("named.id") + ` and ` + access.DocumentClause("a", "$6") + ` offset 0)
              when 'comment' then exists (select from comments c
                where c.id = ` + store.CastableUUID("named.id") + ` and ` + access.ItemOwnerClause("c.issue_key", "c.artifact_id", "$6") + `
                  and ` + refs.StatusCommentBodySQL("c.body", "c.author", "$6") + ` = c.body offset 0)
              when 'ask' then exists (select from ` + askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.BlockArtifactID) + ` k
                where k.id = ` + store.CastableUUID("named.id") + `
                  and ` + access.ItemOwnerClause("k.issue_key", "coalesce(k.artifact_id, k.block_artifact_id)", "$6") + ` offset 0)
              when 'message' then exists (select from messages m
                where m.id = ` + store.CastableUUID("named.id") + ` and ` + access.MessageClause("m", "$6") + ` offset 0)
              else false end
       end`

// heldAnswerNow is the answer that a key holds less each item it names that its caller may not read
// now, and whether the delete of an item it still holds ended it. One snapshot reads the caller's
// access, the items and the deletes, so an item that the caller loses while they run is left out or
// is not yet deleted: the answer never tells the caller of its delete.
func (s *Server) heldAnswerNow(r *http.Request, held core.HeldRequestKey) (now core.HeldRequestKey, ended bool, err error) {
	ctx := asof.WithoutCut(r.Context())
	var places []requestkit.KeptPlace
	if held.Kept {
		places = keptPlacesOf(held.Response)
	}
	if viewer, read := core.ViewerFrom(ctx); read && access.SeesEveryRow(viewer) {
		places = slices.DeleteFunc(places, func(place requestkit.KeptPlace) bool { return place.Member != (requestkit.KeptSpan{}) })
	}
	if len(places) == 0 {
		ended, err = requestkit.AnswerEndedByDelete(ctx, s.Deps.Store.Pool, held)
		return held, ended, err
	}
	caller, _, ok := core.AdmittedCallerOf(r)
	if !ok {
		return held, false, core.ErrNoAdmittedCaller
	}
	err = s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		readable, err := readableKeptNames(ctx, tx, caller, places)
		if err != nil {
			return err
		}
		if slices.Contains(readable, false) {
			held.Response = requestkit.AnswerLessNames(held.Response, places, readable)
		}
		ended, err = requestkit.AnswerEndedByDelete(ctx, tx, held)
		return err
	})
	return held, ended, err
}

func readableKeptNames(ctx context.Context, tx pgx.Tx, caller model.Actor, places []requestkit.KeptPlace) ([]bool, error) {
	defer core.AuthTimeOf(ctx).Span()()
	var kinds, ids []string
	var near []bool
	for _, place := range places {
		for _, name := range place.Names {
			kinds, ids, near = append(kinds, name.Kind), append(ids, name.Id), append(near, name.Reader == requestkit.NearCopyReader)
		}
	}
	viewer, err := access.Resolve(ctx, tx, caller)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, keptNamesReadableQuery, kinds, ids, near,
		refs.VisibilityArg(model.Actor{}), refs.VisibilityArg(caller), access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read which items a kept answer names its caller may read now: %w", err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("read which items a kept answer names its caller may read now: %w", err)
	}
	readable := make([]bool, len(kinds))
	for _, place := range read {
		readable[place-1] = true
	}
	return readable, nil
}

type keptAnswerCut struct {
	what    string
	project func(ctx context.Context, s *Server, stored []byte) ([]byte, error)
}

var keptAnswerCuts = map[reflect.Type]keptAnswerCut{
	reflect.TypeFor[model.PlanRecord](): {"a plan", func(ctx context.Context, s *Server, stored []byte) ([]byte, error) {
		return core.ProjectKeptPlan(ctx, s.Deps.Store.Pool, stored)
	}},
	reflect.TypeFor[model.MessageDelivery](): {"an attempt", func(ctx context.Context, s *Server, stored []byte) ([]byte, error) {
		return conversations.ProjectKeptAttempt(ctx, s.Deps.Store.Pool, stored)
	}},
	reflect.TypeFor[displaymodel.CheckResult](): {"a result", func(ctx context.Context, s *Server, stored []byte) ([]byte, error) {
		return core.ProjectKeptResult(ctx, s.Deps.Store.Pool, stored)
	}},
	reflect.TypeFor[model.StepRecord](): {"a run of a step", func(ctx context.Context, s *Server, stored []byte) ([]byte, error) {
		return apiissues.ProjectKeptRun(ctx, s.Deps.Store.Pool, stored)
	}},
	documents.KeptApprovalRequest:                  keptApprovalRequestCut,
	reflect.TypeFor[documents.ApprovalRequestV2](): keptApprovalRequestCut,
}

var keptApprovalRequestCut = keptAnswerCut{"an approval request", func(ctx context.Context, s *Server, stored []byte) ([]byte, error) {
	return (&documents.Server{Server: s.Server}).ProjectKeptApprovalRequest(ctx, stored)
}}

// KeptCutsOf names each cut that keptAnswerFor and the sight of issues make in a kept answer of this
// form. Two rows of one name keep their answers under one key, so a form with other cuts would give
// a caller what the other form hides.
func KeptCutsOf(shape core.RouteShape) []string {
	cuts := core.KeptIssueCuts(shape)
	if kept, hides := keptAnswerCuts[reflect.TypeOf(shape.Response)]; hides {
		cuts = append(cuts, kept.what)
	}
	return cuts
}

// keptAnswerFor is a kept answer less the hidden issues that its own members name, and less what became of a message that went to
// an agent whose answers the caller may not read. A run of a step has the attempt that the caller counts now.
func (s *Server) keptAnswerFor(r *http.Request, held core.HeldRequestKey) ([]byte, error) {
	ctx, stored := r.Context(), held.StoredSuccess()
	route, mounted := core.MountedRoute(ctx)
	if stored == nil || !mounted || !core.ViewerHidesRows(ctx) {
		return held.Response, nil
	}
	kept, hides := keptAnswerCuts[reflect.TypeOf(route.Shape.Response)]
	if !hides {
		return stored, nil
	}
	cut, err := kept.project(ctx, s, stored)
	if err != nil {
		return nil, err
	}
	return core.KeptCut(stored, cut), nil
}
