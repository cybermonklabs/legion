package usecases

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/sjawhar/envoy/dispatchops/settings"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// SettingsOperations binds the operations of the settings to handlers that run on the server that server answers.
func SettingsOperations(server func() *core.Server) []routing.Binding {
	handle := settingsHandlers{server}
	return []routing.Binding{
		routing.Bind(settings.Read, handle.read, routing.Hooks{}),
		routing.Bind(settings.Change, handle.change, routing.Hooks{AuthorizeStoredSuccess: handle.repeat}),
	}
}

type settingsHandlers struct{ server func() *core.Server }

func (h settingsHandlers) read(ctx context.Context, in *settings.ReadInput) (*settings.Answer, error) {
	return h.seenBy(ctx, in.Callers())
}

func (h settingsHandlers) change(ctx context.Context, in *settings.ChangeInput) (*settings.Answer, error) {
	actor, err := in.Callers().From(in.Body.Actor)
	if err != nil {
		return nil, err
	}
	// The decoder fills NewIssue from a member named in other letter case too. Members has each name as the body gives it.
	if _, named := in.Members()["new_issue"]; !named {
		return nil, apicode.RefuseInput("new_issue", apicode.InvalidInput, "the body names nothing to change: send new_issue, as an object or as null")
	}
	if err := h.changeNewIssue(ctx, in.Body.NewIssue, actor.(model.Actor)); err != nil {
		return nil, err
	}
	return h.seenBy(ctx, in.Callers())
}

func (h settingsHandlers) changeNewIssue(ctx context.Context, sent *settings.NewIssueChange, actor model.Actor) error {
	s := h.server()
	var set core.NewIssueSettings
	if sent != nil {
		var err error
		if set, _, err = apiissues.NewIssueSettingsFrom(sent.Label, sent.Session); err != nil {
			return apicode.RefuseInput("new_issue", apicode.InvalidInput, "%s", err)
		}
	}
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return err
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if sent == nil {
		err = apiissues.RemoveNewIssue(ctx, tx)
	} else {
		err = apiissues.Of(s).StoreNewIssue(ctx, tx, set, actor, viewer)
	}
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// repeat answers the settings as its caller sees them now. The agents of a person share the person's keys, so whoever
// repeats a change can hold another credential than the one that made it, and may not see each part of the kept answer.
func (h settingsHandlers) repeat(ctx context.Context, request *routing.Request, stored []byte) ([]byte, error) {
	seen, err := h.seenBy(ctx, request.Callers)
	if err != nil {
		return nil, err
	}
	again := struct {
		settings.Settings
		WriteRecipients json.RawMessage `json:"write_recipients,omitempty"`
	}{Settings: seen.Body}
	if start, end, found := core.TopLevelMember(stored, routing.RecipientsMember); found {
		again.WriteRecipients = stored[start:end]
	}
	return json.Marshal(again)
}

func (h settingsHandlers) seenBy(ctx context.Context, callers routing.Callers) (*settings.Answer, error) {
	s := h.server()
	newIssue, err := apiissues.Of(s).SeenNewIssue(ctx)
	if err != nil {
		return nil, err
	}
	seen := settings.Settings{
		NewIssue: settings.NewIssue(newIssue), TextModel: settings.TextModel{ModelConfigured: s.Deps.Answerer != nil}, LeftOut: []string{},
	}
	var refused *apicode.Refused
	if _, err := callers.Person(); errors.As(err, &refused) {
		seen.LeftOut = append(seen.LeftOut, "credential_broker")
	} else if err != nil {
		return nil, err
	} else {
		seen.BrokerPart = &settings.BrokerPart{CredentialBroker: brokerOf(ctx, s)}
	}
	_, atBrowser, err := callers.Admitted()
	switch {
	case err != nil:
		return nil, err
	case !atBrowser:
		seen.LeftOut = append(seen.LeftOut, "push")
	case s.Deps.PushPublicKey == "":
		seen.Push = &settings.Push{}
	default:
		seen.Push = &settings.Push{PublicKey: &s.Deps.PushPublicKey}
	}
	return &settings.Answer{Body: seen}, nil
}

// brokerPatience keeps a broker that does not answer from holding back the other settings.
const brokerPatience = time.Second

func brokerOf(ctx context.Context, s *core.Server) *settings.CredentialBroker {
	if s.Deps.AgentSecrets == nil {
		return &settings.CredentialBroker{}
	}
	ctx, stop := context.WithTimeout(ctx, brokerPatience)
	defer stop()
	served, err := s.Deps.AgentSecrets.Capabilities(ctx)
	if err != nil {
		s.Log().WarnContext(ctx, "dispatch: the secrets broker's authorization server metadata could not be read", apirefusal.LogFields(err)...)
		return nil
	}
	return &settings.CredentialBroker{MachineCodePage: served.DeviceGrant, DispatchSignIn: served.DispatchSignIn}
}
