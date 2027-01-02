package listenerside

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolerecord"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

type sendsToTheService struct {
	name, source, session string
	by                    rolelease.Caller
}

var sendersToTheService = []sendsToTheService{
	{"a session", "agent", "ses_sender", rolelease.Caller{Kind: rolelease.CallerSession, Principal: "person-1", Session: "ses_sender"}},
	{"Dispatch", "dispatch", "", rolelease.Caller{Kind: rolelease.CallerDispatch, Principal: "dispatch-test", SeesAll: true}},
	{"the daemon", "agent", contracts.LegionDaemonSessionPrefix + "ACME", rolelease.Caller{Kind: rolelease.CallerDaemon, Principal: "acme"}},
	{"an operator", "agent", "", rolelease.Caller{Kind: rolelease.CallerOperator, Principal: "operator-1", SeesAll: true}},
	{"an operator for a session", "agent", "ses_named", rolelease.Caller{Kind: rolelease.CallerOperator, Principal: "operator-1", SeesAll: true}},
	{"a sender without a name", "agent", "", rolelease.Caller{Kind: rolelease.CallerUnnamed, Principal: rolelease.PrincipalDigest("a person")}},
}

func (from sendsToTheService) take(t *testing.T, id string) rolemove.Message {
	t.Helper()
	world := storetest.NewWorld(noon)
	engine := world.Engine()
	world.Seen("ses_holder", "process-1")
	holder := rolelease.Caller{Kind: rolelease.CallerSession, Principal: "person-2", Session: "ses_holder", Context: strings.Repeat("c", 64), SeesAll: true}
	if claimed := engine.Claim(t.Context(), holder, native.RoleClaimRequest{
		Role: reviewer.Name, Project: reviewer.Project, ClientInstanceID: "process-1", Mode: native.RoleClaimModeSoft,
	}); claimed.Result != native.RoleClaimResultHeld {
		t.Fatalf("the role has no holder: %+v", claimed)
	}
	said := envelope(id, "event-of-the-sender")
	said.Source, said.SourceSession, said.SourceEventID = from.source, from.session, "7"
	answer, err := engine.Send(t.Context(), from.by, roleservice.SendRequest{
		Role: reviewer.Name, Project: reviewer.Project, ID: id, Origin: said.Topic, Mode: rolelease.ModeOrdinary, Envelope: must(json.Marshal(said)),
	})
	stored := world.Mail.Stored()
	if err != nil || len(stored) != 1 {
		t.Fatalf("the service answers %+v (%v) and holds %q", answer, err, stored)
	}
	taken, err := world.Mail.Read(t.Context(), stored[0])
	if err != nil {
		t.Fatal(err)
	}
	record, ours, err := rolerecord.OfMeta(taken.Meta)
	if err != nil || !ours {
		t.Fatalf("the record of the copy is %+v (%v)", record, err)
	}
	return rolemove.Message{Role: reviewer, ID: id, First: taken.First, Record: record, StoredID: string(taken.ID), Frame: taken.Body}
}
