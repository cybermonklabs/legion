package search

import (
	"context"
	"fmt"
	"strconv"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchops/searches"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// SearchOperations binds the operations of Dispatch's own programs on its searches to handlers that run
// on the server that server answers.
func SearchOperations(server func() *core.Server) []routing.Binding {
	handle := searchHandlers{server}
	return []routing.Binding{
		routing.Bind(searches.Records, handle.records, routing.Hooks{}),
		routing.Bind(searches.NoteOpened, handle.noteOpened, routing.Hooks{}),
		routing.Bind(searches.Coverage, handle.coverage, routing.Hooks{}),
	}
}

type searchHandlers struct{ server func() *core.Server }

func (h searchHandlers) records(ctx context.Context, in *searches.RecordsInput) (*searches.RecordsAnswer, error) {
	s := &Server{Server: h.server()}
	if err := searchRecordsWindowFits(&in.From, &in.To); err != nil {
		return nil, err
	}
	page, err := searches.RecordsPaging.Open(in.Page())
	if err != nil {
		return nil, err
	}
	caller, viewer, err := readerOf(ctx, in.Callers())
	if err != nil {
		return nil, err
	}
	filters := searchRecordFilters{
		from: &in.From, to: &in.To, callerKind: in.CallerKind, clientPrefix: in.ClientPrefix, source: in.Source,
		fallbackReason: in.FallbackReason, status: in.Status, realCallers: in.RealCallers,
	}
	if in.KeywordsOnly.Set {
		filters.keywordsOnly = &in.KeywordsOnly.Value
	}
	arguments := append(filters.arguments(), access.VisibilityArgument(viewer))
	viewerParam := lastParameter(arguments)
	arguments = append(arguments, page.Fetch())
	behind, place := page.Behind(len(arguments) + 1)
	read, total, err := s.readSearchRecords(ctx, viewer,
		searchRecordsPage(viewerParam, behind, "limit "+lastParameter(arguments), page.Order.Terms()), append(arguments, place...)...)
	if err != nil {
		return nil, err
	}
	records, next := keyset.Cut(page.Page, read, searchRecordPlace)
	if err := s.readSearchRecordItems(ctx, caller, viewer, records); err != nil {
		return nil, err
	}
	return &searches.RecordsAnswer{Body: dispatchwire.List[searches.SearchRecordRead]{Items: records, Total: total, Next: next}}, nil
}

func lastParameter(arguments []any) string { return "$" + strconv.Itoa(len(arguments)) }

func searchRecordPlace(record searches.SearchRecordRead) keyset.Place {
	return keyset.Place{keyset.IntegerValue(record.SearchedAt.UnixMicro()), keyset.UUIDValue(uuid.MustParse(record.ID))}
}

func (h searchHandlers) noteOpened(ctx context.Context, in *searches.NoteOpenedInput) (*searches.NoteOpenedAnswer, error) {
	s := &Server{Server: h.server()}
	caller, _, err := in.Callers().Admitted()
	if err != nil {
		return nil, err
	}
	hit, err := s.noteOpenedHit(ctx, caller.(model.Actor), in.ID, in.Body, storeHitOnce)
	if err != nil {
		return nil, err
	}
	return &searches.NoteOpenedAnswer{Body: hit}, nil
}

func (h searchHandlers) coverage(ctx context.Context, in *searches.CoverageInput) (*searches.CoverageAnswer, error) {
	s := &Server{Server: h.server()}
	_, viewer, err := readerOf(ctx, in.Callers())
	if err != nil {
		return nil, err
	}
	report, err := s.searchCoverageFor(ctx, viewer)
	if err != nil {
		return nil, err
	}
	return &searches.CoverageAnswer{Body: report}, nil
}

func readerOf(ctx context.Context, callers routing.Callers) (model.Actor, model.Viewer, error) {
	caller, _, err := callers.Admitted()
	if err != nil {
		return model.Actor{}, model.Viewer{}, err
	}
	viewer, err := callers.Viewer(ctx)
	if err != nil {
		return model.Actor{}, model.Viewer{}, fmt.Errorf("read what the caller may read: %w", err)
	}
	return caller.(model.Actor), viewer.(model.Viewer), nil
}
