package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestASimulatedSessionReceivesTheEventsOfItsIssuesAndItsMail(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	st := newStep(runConfig{sessions: 1, natsConns: 1, ep: endpoints{nats: url}},
		seedFile{Projects: []string{"LGA"}, Issues: []seedIssue{{Key: "LGA-1", Project: "LGA"}}}, log.New(io.Discard, "", 0), 1)
	ns, err := st.subscribeSessions()
	defer ns.close()
	if err != nil {
		t.Fatal(err)
	}
	mail, err := native.DispatchAgentSubject("LGA", st.ids[0])
	if err != nil {
		t.Fatal(err)
	}
	conn := testnats.Connect(t, url)
	for id, subject := range map[int64]string{
		1: contracts.DispatchIssueSubject("LGA", "LGA-1", "comment.created"),
		2: contracts.DispatchIssueSubject("LGA", "LGA-2", "comment.created"),
		3: mail,
		4: contracts.LegacyAgentSubject(st.ids[0]),
		5: contracts.LegacyAgentSubject("ses-lg-9999"),
	} {
		data, err := json.Marshal(contracts.Envelope{Payload: fmt.Sprintf(`{"id":%d,"type":"comment.created"}`, id)})
		if err != nil {
			t.Fatal(err)
		}
		if err := conn.Publish(subject, data); err != nil {
			t.Fatal(err)
		}
	}
	got := testwait.Until(t, "the session to receive its three messages", func() ([]string, bool) {
		var got []string
		for _, r := range ns.receipts.snapshot() {
			got = append(got, fmt.Sprintf("%d mail=%t", r.EventID, r.Agent))
		}
		return got, len(got) >= 3
	})
	slices.Sort(got)
	if want := []string{"1 mail=false", "3 mail=true", "4 mail=true"}; !slices.Equal(got, want) {
		t.Errorf("the session received %q, want %q", got, want)
	}
}
