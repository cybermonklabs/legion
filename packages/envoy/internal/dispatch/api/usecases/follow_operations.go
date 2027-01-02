package usecases

import (
	"context"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/dispatchops/follows"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// FollowOperations binds the operations on who follows what to handlers that run on the server that
// server answers.
func FollowOperations(server func() *core.Server) []routing.Binding {
	handle := followHandlers{server}
	return []routing.Binding{
		routing.Bind(follows.List, handle.list, routing.Hooks{}),
		routing.Bind(follows.Put, handle.put, routing.Hooks{
			AuthorizeRequestKey:    handle.admit,
			AuthorizeStoredSuccess: handle.admitStored,
		}),
	}
}

type followHandlers struct{ server func() *core.Server }

func (h followHandlers) list(ctx context.Context, in *follows.ListInput) (*follows.ListAnswer, error) {
	if (in.Node == "") == (in.Agent == "") {
		return nil, apicode.RefuseInput("node", apicode.InvalidInput, "name one of node and agent: node for who follows it, agent for what it follows")
	}
	page, err := follows.Pages.Open(in.Page())
	if err != nil {
		return nil, err
	}
	s := Of(h.server())
	if err := speaksFor(ctx, strings.TrimSpace(in.Address().Query().Get("session"))); err != nil {
		return nil, err
	}
	request, _ := routing.RequestOf(ctx)
	var rows []follows.Follow
	if in.Node != "" {
		rows, err = s.followersOf(ctx, request.Writer(), in.Node)
	} else {
		rows, err = s.followsOf(ctx, request.Writer(), in.Agent)
	}
	if err != nil {
		return nil, err
	}
	total := len(rows)
	items, next := keyset.Sort(page.Page, rows, func(row follows.Follow) keyset.Place {
		return keyset.Place{keyset.TextValue(row.Node.Kind), keyset.TextValue(row.Node.ID), keyset.TextValue(row.Agent)}
	})
	return &follows.ListAnswer{Body: dispatchwire.List[follows.Follow]{Items: append([]follows.Follow{}, items...), Total: total, Next: next}}, nil
}

func (h followHandlers) put(ctx context.Context, in *follows.PutInput) (*follows.PutAnswer, error) {
	request, _ := routing.RequestOf(ctx)
	answer, err := Of(h.server()).changeFollow(ctx, request, in.Follower, in.Node, in.Body)
	if err != nil {
		return nil, err
	}
	status := http.StatusOK
	if answer.State == follows.StateEndRequested {
		status = http.StatusAccepted
	}
	return &follows.PutAnswer{Status: status, Body: answer}, nil
}

func (h followHandlers) admit(ctx context.Context, request *routing.Request) error {
	change, _ := request.Body.(follows.FollowChange)
	asked, err := readFollowChange(request.PathValue("follower"), request.PathValue("node"), change)
	if err != nil {
		// No success is stored under what cannot be read, and the handler refuses it once the query is checked.
		return nil
	}
	return Of(h.server()).admitFollowChange(ctx, asked, change.Actor)
}

func (h followHandlers) admitStored(ctx context.Context, request *routing.Request, stored []byte) ([]byte, error) {
	return stored, h.admit(ctx, request)
}
