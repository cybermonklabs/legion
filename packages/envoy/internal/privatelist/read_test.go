package privatelist

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/visible"
)

const (
	noMessage   = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
	conditional = "NATS/1.0\r\nNats-Expected-Last-Subject-Sequence: 0\r\n\r\n"
	deleted     = "NATS/1.0\r\nKV-Operation: DEL\r\nNats-Expected-Last-Subject-Sequence: 2\r\n\r\n"
	plainDelete = "NATS/1.0\r\nKV-Operation: DEL\r\n\r\n"
)

var partial = List{PrivateList: visible.PrivateList{State: visible.ListPartial}}

type script struct {
	t       *testing.T
	answers []string
	before  func()
}

func (s *script) RequestWithContext(context.Context, string, []byte) (*nats.Msg, error) {
	s.t.Helper()
	if before := s.before; before != nil {
		s.before = nil
		before()
	}
	if len(s.answers) == 0 {
		return nil, errors.New("the script has no more answers")
	}
	next := s.answers[0]
	s.answers = s.answers[1:]
	return &nats.Msg{Data: []byte(next)}, nil
}

func readScript(t *testing.T, answers ...string) (List, error) {
	t.Helper()
	got, err := read(t.Context(), bus.JetStreamAPI{Requests: &script{t: t, answers: answers}}, time.Now, func(string, bus.StreamValue) {})
	return got.List, err
}

func state(t *testing.T, store string, last uint64, keys ...string) string {
	t.Helper()
	subjects := make(map[string]int, len(keys))
	for _, key := range keys {
		subjects[prefix+key] = 1
	}
	body, err := json.Marshal(map[string]any{
		"config":  map[string]any{"name": stream, "metadata": map[string]string{bus.StreamIDMetadataKey: store}},
		"state":   map[string]any{"first_seq": 1, "last_seq": last, "subjects": subjects},
		"total":   len(keys),
		"cluster": map[string]any{"leader": "n1"},
	})
	require.NoError(t, err)
	return string(body)
}

func stored(t *testing.T, key string, seq uint64, header, value string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"message": map[string]any{"subject": prefix + key, "seq": seq, "hdrs": []byte(header), "data": []byte(value)}})
	require.NoError(t, err)
	return string(body)
}

func TestTheListIsWholeOnlyByWhatDispatchWrote(t *testing.T) {
	for name, row := range map[string]struct {
		keys     []string
		messages []string
		projects []string
		want     error
	}{
		"plain_synced":            {[]string{"synced"}, []string{stored(t, "synced", 3, "", "not a time")}, nil, ErrProvenance},
		"extra_synced_header":     {[]string{"synced"}, []string{stored(t, "synced", 3, "NATS/1.0\r\nNats-Expected-Last-Subject-Sequence: 2\r\nOther: 1\r\n\r\n", "")}, nil, ErrProvenance},
		"synced":                  {[]string{"synced"}, []string{stored(t, "synced", 3, conditional, "not a time")}, nil, nil},
		"delete_and_synced":       {[]string{"PRJ", "synced"}, []string{stored(t, "PRJ", 2, deleted, ""), stored(t, "synced", 3, conditional, "")}, nil, nil},
		"plain_delete":            {[]string{"PRJ", "synced"}, []string{stored(t, "PRJ", 2, plainDelete, ""), stored(t, "synced", 3, conditional, "")}, nil, ErrProvenance},
		"project_before_synced":   {[]string{"PRJ", "synced"}, []string{stored(t, "PRJ", 2, "", "123 preparing"), stored(t, "synced", 3, conditional, "")}, []string{"PRJ"}, nil},
		"project_without_synced":  {[]string{"PRJ"}, []string{stored(t, "PRJ", 3, "", "123 committed")}, nil, ErrUnsynced},
		"nothing_in_a_new_bucket": {nil, nil, nil, ErrUnsynced},
	} {
		t.Run(name, func(t *testing.T) {
			answers := append([]string{state(t, "private-a", 3, row.keys...)}, row.messages...)
			got, err := readScript(t, append(answers, state(t, "private-a", 3))...)
			require.ErrorIs(t, err, row.want)
			if row.want != nil {
				require.Equal(t, partial, got)
				return
			}
			require.Equal(t, visible.PrivateList{State: visible.ListWhole, Projects: row.projects}, got.PrivateList)
		})
	}
	for name, header := range map[string]string{
		"purge":             "NATS/1.0\r\nKV-Operation: PURGE\r\nNats-Expected-Last-Subject-Sequence: 2\r\n\r\n",
		"missing sequence":  plainDelete,
		"repeated sequence": "NATS/1.0\r\nKV-Operation: DEL\r\nNats-Expected-Last-Subject-Sequence: 2\r\nNats-Expected-Last-Subject-Sequence: 3\r\n\r\n",
		"extra line":        "NATS/1.0\r\nKV-Operation: DEL\r\nNats-Expected-Last-Subject-Sequence: 2\r\nOther: 1\r\n\r\n",
		"bad sequence":      "NATS/1.0\r\nKV-Operation: DEL\r\nNats-Expected-Last-Subject-Sequence: +2\r\n\r\n",
	} {
		require.ErrorIs(t, checkProvenance(bus.StreamValue{Marker: true, Header: []byte(header)}), ErrProvenance, name)
	}
}

func TestAProjectPurgedDuringTheReadingLeavesNoShortList(t *testing.T) {
	got, err := readScript(t, state(t, "private-a", 9, "PRJ", "synced"), noMessage, state(t, "private-a", 9),
		stored(t, "synced", 8, conditional, ""), state(t, "private-a", 9))
	require.ErrorContains(t, err, prefix+"PRJ")
	require.Equal(t, List{}, got)
}

func byFollower(t *testing.T, answer string) string {
	t.Helper()
	var body map[string]any
	require.NoError(t, json.Unmarshal([]byte(answer), &body))
	body["cluster"] = map[string]any{"leader": "n1", "replicas": []map[string]any{{"name": "n1"}}}
	text, err := json.Marshal(body)
	require.NoError(t, err)
	return string(text)
}

func TestAReadingEndsAtTheLeaderThatItBeganWith(t *testing.T) {
	index := state(t, "private-a", 9, "PRJ", "synced")
	for _, row := range []struct {
		name            string
		index           string
		project, synced uint64
		settled         string
		want            error
		says            string
	}{
		{"settled", index, 7, 9, state(t, "private-a", 9), nil, ""},
		{"index_of_a_follower", byFollower(t, index), 7, 9, state(t, "private-a", 9), nil, "not its leader"},
		{"end_of_a_follower", index, 7, 9, byFollower(t, state(t, "private-a", 9)), nil, "not its leader"},
		{"project_above_the_end", index, 12, 9, state(t, "private-a", 9), bus.ErrStreamWentBack, ""},
		{"synced_above_the_end", index, 7, 12, state(t, "private-a", 9), bus.ErrStreamWentBack, ""},
		{"older_end", index, 7, 8, state(t, "private-a", 8), bus.ErrStreamWentBack, ""},
		{"another_store", index, 7, 9, state(t, "private-b", 9), bus.ErrStreamIdentityChanged, ""},
		{"changed_in_between", index, 7, 9, state(t, "private-a", 10), nil, "the list changed during the reading"},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := readScript(t, row.index, stored(t, "PRJ", row.project, "", "123 preparing"), stored(t, "synced", row.synced, conditional, ""), row.settled)
			switch {
			case row.want != nil:
				require.ErrorIs(t, err, row.want)
			case row.says != "":
				require.ErrorContains(t, err, row.says)
			default:
				require.NoError(t, err)
				require.Equal(t, []string{"PRJ"}, got.Projects)
				return
			}
			require.Equal(t, List{}, got)
		})
	}
}

func TestPrivateProjectsUseTheCanonicalPrivacyEntry(t *testing.T) {
	for _, row := range []struct {
		name  string
		value string
		valid bool
	}{
		{"preparing", "123 preparing", true},
		{"committed", "124 committed", true},
		{"unknown_channels", "125 preparing", true},
		{"empty_channels", "126 committed []", true},
		{"channels", `127 preparing ["C0123456789"]`, true},
		{"literal_private", "private", false},
		{"cancelled", "128 cancelled", false},
		{"zero_revision", "0 preparing", false},
		{"null_channels", "129 preparing null", false},
		{"malformed_channels", "130 committed [3]", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := readScript(t, state(t, "private-a", 9, "PRJ", "synced"), stored(t, "PRJ", 7, "", row.value),
				stored(t, "synced", 8, conditional, ""), state(t, "private-a", 9))
			if !row.valid {
				require.ErrorContains(t, err, fmt.Sprintf("the private project %s has an unknown value", "PRJ"))
				require.Equal(t, List{}, got)
				return
			}
			require.NoError(t, err)
			require.Equal(t, []string{"PRJ"}, got.Projects)
		})
	}
}
