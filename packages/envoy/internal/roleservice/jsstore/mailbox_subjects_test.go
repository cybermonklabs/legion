package jsstore

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/topology"
)

const subjectsFilter = "notifications.envoy.mailbox.role.INFRA.*"

func TestMailboxSubjectsNamesEachRetainedSubjectOnce(t *testing.T) {
	t.Parallel()
	mailbox, js, stream := testHistoryMailbox(t)
	if got, err := mailbox.Subjects(t.Context(), subjectsFilter); err != nil || len(got) != 0 {
		t.Fatalf("subjects of an empty stream = %q, %v", got, err)
	}
	for _, subject := range []string{historySubject, historyOtherSubject, historySubject, "notifications.envoy.mailbox.role.OTHER.reviewer"} {
		storeHistoryCopy(t, js, subject, "copy")
	}
	gone := storeHistoryCopy(t, js, "notifications.envoy.mailbox.role.INFRA.gone", "copy")
	if err := stream.DeleteMsg(t.Context(), gone); err != nil {
		t.Fatal(err)
	}
	got, err := mailbox.Subjects(t.Context(), subjectsFilter)
	if want := []string{historyOtherSubject, historySubject}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("subjects = %q, %v; want %q", got, err, want)
	}
	config := stream.CachedInfo().Config
	config.Metadata = map[string]string{bus.StreamIDMetadataKey: "fedcba9876543210fedcba9876543210"}
	if _, err := js.UpdateStream(t.Context(), config); err != nil {
		t.Fatal(err)
	}
	if got, err := mailbox.Subjects(t.Context(), subjectsFilter); err == nil || got != nil {
		t.Fatalf("another stream identity listed %q, %v", got, err)
	}
}

func TestMailboxSubjectsReadsAgainWhenPagesShift(t *testing.T) {
	t.Parallel()
	const first, second, third, fourth = "notifications.envoy.mailbox.role.INFRA.a", "notifications.envoy.mailbox.role.INFRA.b",
		"notifications.envoy.mailbox.role.INFRA.c", "notifications.envoy.mailbox.role.INFRA.d"
	for _, row := range []struct {
		name    string
		between func(t *testing.T, js jetstream.JetStream, stream jetstream.Stream)
		want    []string
		reads   int
	}{
		{"nothing changes", func(*testing.T, jetstream.JetStream, jetstream.Stream) {}, []string{first, second, third}, 1},
		{"another copy on a listed subject", func(t *testing.T, js jetstream.JetStream, _ jetstream.Stream) {
			storeHistoryCopy(t, js, first, "copy")
		}, []string{first, second, third}, 1},
		{"a subject appears", func(t *testing.T, js jetstream.JetStream, _ jetstream.Stream) {
			storeHistoryCopy(t, js, fourth, "copy")
		}, []string{first, second, third, fourth}, 2},
		{"a subject goes and another appears", func(t *testing.T, js jetstream.JetStream, stream jetstream.Stream) {
			if err := stream.DeleteMsg(t.Context(), 1); err != nil {
				t.Fatal(err)
			}
			storeHistoryCopy(t, js, fourth, "copy")
		}, []string{second, third, fourth}, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			mailbox, js, stream := testHistoryMailbox(t)
			for _, subject := range []string{first, second, third} {
				storeHistoryCopy(t, js, subject, "copy")
			}
			request, reads := mailbox.connection.requests, 0
			mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
				var asked struct {
					Filter string `json:"subjects_filter"`
					Offset int    `json:"offset"`
				}
				if err := json.Unmarshal(msg.Data, &asked); err != nil {
					return nil, err
				}
				if asked.Filter != subjectsFilter {
					t.Errorf("the listing asked for %s", msg.Data)
				}
				whole, err := json.Marshal(map[string]string{"subjects_filter": asked.Filter})
				if err != nil {
					return nil, err
				}
				answer, err := request(ctx, &nats.Msg{Subject: msg.Subject, Data: whole})
				if err != nil {
					return nil, err
				}
				changeRangeAnswer(t, answer, func(body map[string]any) {
					state := body["state"].(map[string]any)
					subjects := state["subjects"].(map[string]any)
					page := map[string]any{}
					if names := slices.Sorted(maps.Keys(subjects)); asked.Offset < len(names) {
						page[names[asked.Offset]] = subjects[names[asked.Offset]]
					}
					state["subjects"], body["offset"], body["limit"] = page, asked.Offset, 1
				})
				if asked.Offset == 0 {
					if reads++; reads == 1 {
						row.between(t, js, stream)
					}
				}
				return answer, nil
			}
			got, err := mailbox.Subjects(t.Context(), subjectsFilter)
			if err != nil || !slices.Equal(got, row.want) || reads != row.reads {
				t.Fatalf("subjects = %q, %v after %d listings; want %q after %d", got, err, reads, row.want, row.reads)
			}
		})
	}
}

func TestMailboxRecoveryRecordNamesOnlyThePresentIdentity(t *testing.T) {
	t.Parallel()
	const recovered = "fedcba9876543210fedcba9876543210"
	for _, row := range []struct {
		name     string
		identity string
		records  map[string]string
		want     string
		refused  bool
	}{
		{name: "no record", identity: historyStreamID},
		{name: "present identity", identity: recovered, records: map[string]string{recovered: `{"previous_stream_id":"` + historyStreamID + `"}`}, want: recovered},
		{name: "another identity", identity: historyStreamID, records: map[string]string{recovered: `{}`}},
		{name: "no JSON object", identity: recovered, records: map[string]string{recovered: `null`}, refused: true},
		{name: "no identity", records: map[string]string{recovered: `{}`}, refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			mailbox, js, stream := testHistoryMailbox(t)
			config := stream.CachedInfo().Config
			config.Metadata = map[string]string{}
			if row.identity != "" {
				config.Metadata[bus.StreamIDMetadataKey] = row.identity
			}
			for identity, record := range row.records {
				config.Metadata[topology.RecoveryMetadataPrefix+identity] = record
			}
			if _, err := js.UpdateStream(t.Context(), config); err != nil {
				t.Fatal(err)
			}
			got, err := mailbox.RecoveryRecord(t.Context())
			if got != row.want || (err != nil) != row.refused {
				t.Fatalf("recovery record = %q, %v; want %q, refused %t", got, err, row.want, row.refused)
			}
		})
	}
}
