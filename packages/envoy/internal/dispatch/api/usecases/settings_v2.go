package usecases

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type settingsV2 struct {
	NewIssue core.NewIssueSettings `json:"new_issue" description:"The label and session that the search bar files a person's unmatched words as. The session is empty for a caller who may not see it."`
	*deliveryPart
	TextModel apiaccess.TextModelSetting `json:"text_model"`
	*brokerPart
	Push    *platform.PushPublicKeyAnswer `json:"push,omitempty"`
	LeftOut []string                      `json:"left_out" enum:"delivery,credential_broker,push" description:"The parts that the caller may not see, which the answer does not hold."`
}

type deliveryPart struct {
	Delivery *delivery.DeliverySettings `json:"delivery" description:"The delivery timeline's settings, or null when none are stored. For a caller who does not see every project last_error is one fixed sentence and last_event_at is null."`
}

type brokerPart struct {
	CredentialBroker *apiaccess.CredentialCapabilities `json:"credential_broker" description:"What the secrets broker serves, or null when it does not answer. Each member is false on a Dispatch with no broker."`
}

type patchSettingsInput struct {
	NewIssue *issues.NewIssueInput              `json:"new_issue" description:"Replaces the stored label and session. null removes them, so the environment's defaults hold again."`
	Delivery *apidelivery.DeliverySettingsInput `json:"delivery" description:"Replaces the delivery timeline's settings. null removes them, so none are stored."`
	Actor    *model.Actor                       `json:"actor"`
}

func (s *Server) settingsSeenBy(r *http.Request) (settingsV2, error) {
	ctx := r.Context()
	answer := settingsV2{TextModel: apiaccess.Of(s.Server).TextModel(), LeftOut: []string{}}
	var err error
	if answer.NewIssue, err = issues.Of(s.Server).SeenNewIssue(r); err != nil {
		return settingsV2{}, err
	}
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return settingsV2{}, err
	}
	if viewer.Restricted {
		answer.LeftOut = append(answer.LeftOut, "delivery")
	} else {
		stored, err := apidelivery.Of(s.Server).SeenSettings(ctx)
		if err != nil {
			return settingsV2{}, err
		}
		answer.deliveryPart = &deliveryPart{stored}
	}
	var refused *apicode.Refused
	if _, err := s.PersonOf(r); errors.As(err, &refused) {
		answer.LeftOut = append(answer.LeftOut, "credential_broker")
	} else if err != nil {
		return settingsV2{}, err
	} else {
		answer.brokerPart = &brokerPart{apiaccess.Of(s.Server).BrokerAnswering(ctx)}
	}
	if _, human, _ := core.AdmittedCallerOf(r); human {
		answer.Push = new(platform.Of(s.Server).PushKey())
	} else {
		answer.LeftOut = append(answer.LeftOut, "push")
	}
	return answer, nil
}

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	answer, err := s.settingsSeenBy(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

type settingsWrite func(tx pgx.Tx) error

func (s *Server) patchSettings(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.RequireActor(w, r, core.V2Body[patchSettingsInput](r).Actor)
	if !ok {
		return
	}
	writes, err := s.settingsWrites(r, actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	tx, err := s.Begin(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	for _, write := range writes {
		if err := write(tx); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.getSettings(w, r)
}

func otherSettings(members map[string]json.RawMessage) []string {
	var others []string
	for name := range members {
		if !slices.Contains([]string{"new_issue", "delivery", "actor"}, name) {
			others = append(others, name)
		}
	}
	for part, input := range map[string]any{"new_issue": issues.NewIssueInput{}, "delivery": apidelivery.DeliverySettingsInput{}} {
		for _, name := range core.UndeclaredMembers(input, members[part]) {
			others = append(others, part+"."+name)
		}
	}
	slices.Sort(others)
	return others
}

func (s *Server) settingsWrites(r *http.Request, actor model.Actor) ([]settingsWrite, error) {
	ctx := r.Context()
	decoded, _ := core.DecodedV2(r)
	if others := otherSettings(decoded.Members); len(others) > 0 {
		return nil, core.Errorf(apicode.InvalidBody, "a PATCH changes new_issue and delivery, and the body also names %s: nothing was changed", strings.Join(others, ", "))
	}
	var writes []settingsWrite
	if sent, named := decoded.Members["new_issue"]; named {
		write := func(tx pgx.Tx) error { return issues.Of(s.Server).RemoveNewIssue(ctx, tx) }
		if string(sent) != "null" {
			set, err := issues.ReadNewIssue(sent)
			if err != nil {
				return nil, err
			}
			viewer, err := s.RequestViewer(ctx)
			if err != nil {
				return nil, err
			}
			write = func(tx pgx.Tx) error { return issues.Of(s.Server).StoreNewIssue(ctx, tx, set, actor, viewer) }
		}
		writes = append(writes, write)
	}
	if sent, named := decoded.Members["delivery"]; named {
		write := func(tx pgx.Tx) error { return delivery.RemoveSettings(ctx, tx) }
		if string(sent) != "null" {
			var input apidelivery.DeliverySettingsInput
			if err := json.Unmarshal(sent, &input); err != nil {
				return nil, core.InvalidJSONBody(err)
			}
			settings, err := apidelivery.Of(s.Server).CheckSettings(r, input)
			if err != nil {
				return nil, err
			}
			write = func(tx pgx.Tx) error {
				_, err := delivery.PutSettingsIn(ctx, tx, settings, actor)
				return err
			}
		}
		writes = append(writes, write)
	}
	if len(writes) == 0 {
		return nil, core.Errorf(apicode.InvalidBody, "the body names no setting: send new_issue, delivery or both, and null for one to give it its default")
	}
	return writes, nil
}

type settingsAgain struct {
	settingsV2
	WriteRecipients json.RawMessage `json:"write_recipients,omitempty"`
}

func (s *Server) answerSettingsAgain(w http.ResponseWriter, r *http.Request, stored []byte) bool {
	var again settingsAgain
	var err error
	if again.settingsV2, err = s.settingsSeenBy(r); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	kept := s.RefreshWriteRecipients(r.Context(), stored)
	if start, end, found := core.TopLevelMember(kept, "write_recipients"); found {
		again.WriteRecipients = kept[start:end]
	}
	w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
	core.WriteJSON(w, http.StatusOK, again)
	return false
}
