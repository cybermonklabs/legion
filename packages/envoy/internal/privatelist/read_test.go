package privatelist

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/visible"
)

const (
	noMessage   = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
	conditional = "NATS/1.0\r\nNats-Expected-Last-Subject-Sequence: 0\r\n\r\n"
	deleted     = "NATS/1.0\r\nKV-Operation: DEL\r\nNats-Expected-Last-Subject-Sequence: 2\r\n\r\n"
	plainDelete = "NATS/1.0\r\nKV-Operation: DEL\r\n\r\n"
	writtenAt   = "2026-12-30T05:00:00.123456789Z"
)

var (
	partial = visible.PrivateList{State: visible.ListPartial}
	absent  = visible.PrivateList{State: visible.ListAbsent}
)

type script struct {
	t       *testing.T
	answers []string
	before  func()
}

func (s *script) RequestWithContext(_ context.Context, subject string, _ []byte) (*nats.Msg, error) {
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
	return &nats.Msg{Data: bustest.NamedInfo(subject, []byte(next))}, nil
}

func readScript(t *testing.T, answers ...string) (visible.PrivateList, error) {
	t.Helper()
	got, err := read(t.Context(), bus.JetStreamAPI{Requests: &script{t: t, answers: answers}}, time.Now, func(string, bus.StreamValue) {})
	return got.PrivateList, err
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

var afterRestore = time.Date(2026, 12, 31, 5, 1, 7, 0, time.UTC)

func lastWritten(t *testing.T, at time.Time, answers ...string) []string {
	t.Helper()
	for i, answer := range answers {
		var body map[string]any
		require.NoError(t, json.Unmarshal([]byte(answer), &body))
		if message, ok := body["message"].(map[string]any); ok {
			message["time"] = at
		} else {
			body["state"].(map[string]any)["last_ts"] = at
		}
		text, err := json.Marshal(body)
		require.NoError(t, err)
		answers[i] = string(text)
	}
	return answers
}

func TestTheListIsWholeOnlyByWhatDispatchWrote(t *testing.T) {
	for name, row := range map[string]struct {
		keys     []string
		messages []string
		projects []string
		want     error
	}{
		"plain_synced":            {[]string{"synced"}, []string{stored(t, "synced", 3, "", writtenAt)}, nil, ErrProvenance},
		"extra_synced_header":     {[]string{"synced"}, []string{stored(t, "synced", 3, "NATS/1.0\r\nNats-Expected-Last-Subject-Sequence: 2\r\nOther: 1\r\n\r\n", writtenAt)}, nil, ErrProvenance},
		"synced":                  {[]string{"synced"}, []string{stored(t, "synced", 3, conditional, writtenAt)}, nil, nil},
		"delete_and_synced":       {[]string{"PRJ", "synced"}, []string{stored(t, "PRJ", 2, deleted, ""), stored(t, "synced", 3, conditional, writtenAt)}, nil, nil},
		"plain_delete":            {[]string{"PRJ", "synced"}, []string{stored(t, "PRJ", 2, plainDelete, ""), stored(t, "synced", 3, conditional, writtenAt)}, nil, ErrProvenance},
		"project_before_synced":   {[]string{"PRJ", "synced"}, []string{stored(t, "PRJ", 2, "", "123 preparing"), stored(t, "synced", 3, conditional, writtenAt)}, []string{"PRJ"}, nil},
		"project_without_synced":  {[]string{"PRJ"}, []string{stored(t, "PRJ", 3, "", "123 committed")}, nil, ErrUnsynced},
		"nothing_left_in_a_store": {nil, nil, nil, ErrUnsynced},
	} {
		t.Run(name, func(t *testing.T) {
			answers := append([]string{state(t, "private-a", 3, row.keys...)}, row.messages...)
			got, err := readScript(t, append(answers, state(t, "private-a", 3))...)
			require.ErrorIs(t, err, row.want)
			if row.want != nil {
				require.Equal(t, partial, got)
				return
			}
			require.Equal(t, visible.PrivateList{State: visible.ListWhole, Projects: row.projects}, got)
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

func TestABucketThatNobodyWroteToHoldsNoList(t *testing.T) {
	got, err := readScript(t, state(t, "private-a", 0), state(t, "private-a", 0))
	require.ErrorIs(t, err, ErrUnsynced)
	require.Equal(t, absent, got)
	require.Equal(t, partial, unfinished(got))
}

func TestAReadingNamesTheKeyOfEachFault(t *testing.T) {
	t.Parallel()
	type entry struct{ key, header, value string }
	for _, row := range []struct {
		name    string
		entries []entry
		want    visible.PrivateList
		faults  []error
		keys    []string
	}{
		{"no_proof", []entry{{"OLD", plainDelete, ""}, {"PRJ", "", "123 committed"}, {"synced", conditional, writtenAt}}, partial, []error{ErrProvenance}, []string{"OLD"}},
		{"no_synced", []entry{{"PRJ", "", "by hand"}}, partial, []error{ErrUnsynced}, nil},
		{"no_synced_and_no_proof", []entry{{"OLD", plainDelete, ""}}, partial, []error{ErrUnsynced, ErrProvenance}, []string{"OLD"}},
		{"synced_that_is_no_time", []entry{{"PRJ", "", "123 committed"}, {"synced", conditional, "by hand"}}, partial, []error{ErrProvenance}, []string{"synced"}},
		{"no_proof_of_two", []entry{{"OLD", plainDelete, ""}, {"PRJ", "", "by hand"}, {"synced", "", "by hand"}}, partial, []error{ErrProvenance}, []string{"OLD", "synced"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var keys, values []string
			for i, entry := range row.entries {
				keys = append(keys, entry.key)
				values = append(values, stored(t, entry.key, uint64(i+1), entry.header, entry.value))
			}
			got, err := readScript(t, append([]string{state(t, "private-a", 9, keys...)}, values...)...)
			require.Equal(t, row.want, got)
			for _, fault := range []error{ErrProvenance, ErrUnsynced} {
				require.Equal(t, slices.Contains(row.faults, fault), errors.Is(err, fault), "%v in %v", fault, err)
			}
			for _, key := range keys {
				require.Equal(t, slices.Contains(row.keys, key), strings.Contains(err.Error(), "the key "+key+": "), "%s in %v", key, err)
			}
			require.NotContains(t, err.Error(), "by hand", "the value of a key")
		})
	}
}

func TestAProjectPurgedDuringTheReadingLeavesNoShortList(t *testing.T) {
	got, err := readScript(t, state(t, "private-a", 9, "PRJ", "synced"), noMessage, state(t, "private-a", 9),
		stored(t, "synced", 8, conditional, writtenAt), state(t, "private-a", 9))
	require.ErrorContains(t, err, prefix+"PRJ")
	require.Equal(t, visible.PrivateList{}, got)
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
		{"index_of_a_follower", byFollower(t, index), 7, 9, state(t, "private-a", 9), bus.ErrNotFromLeader, ""},
		{"end_of_a_follower", index, 7, 9, byFollower(t, state(t, "private-a", 9)), bus.ErrNotFromLeader, ""},
		{"project_above_the_end", index, 12, 9, state(t, "private-a", 9), bus.ErrStreamWentBack, ""},
		{"synced_above_the_end", index, 7, 12, state(t, "private-a", 9), bus.ErrStreamWentBack, ""},
		{"older_end", index, 7, 8, state(t, "private-a", 8), bus.ErrStreamWentBack, ""},
		{"another_store", index, 7, 9, state(t, "private-b", 9), bus.ErrStreamIdentityChanged, ""},
		{"changed_in_between", index, 7, 9, state(t, "private-a", 10), nil, "the list changed during the reading"},
		{"the_same_number_at_another_time", index, 7, 9, lastWritten(t, afterRestore, state(t, "private-a", 9))[0], nil, "the list changed during the reading"},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := readScript(t, row.index, stored(t, "PRJ", row.project, "", "123 preparing"), stored(t, "synced", row.synced, conditional, writtenAt), row.settled)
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
			require.Equal(t, visible.PrivateList{}, got)
		})
	}
}

func TestEachKeyIsAPrivateProjectWhateverItsValueSays(t *testing.T) {
	t.Parallel()
	reader := visible.Reader{Session: "ses_a", Projects: []string{"INFRA"}, RightsKnown: true, Member: visible.FullMember, ScopeOpensMail: true}
	eventOf := func(project string) visible.Copy {
		subject := contracts.DispatchIssueSubject(project, project+"-1", "issue.updated")
		envelope, err := json.Marshal(map[string]string{
			"topic": subject, "source": "dispatch",
			"payload": `{"type":"issue.updated","issue_key":"` + project + `-1","actor":{"kind":"user","id":"alice"},"payload":{}}`,
		})
		require.NoError(t, err)
		frame, refusal := copyrules.ReadStoredFrame(subject, envelope)
		require.Empty(t, refusal)
		copied := visible.CopyOf(frame, subject)
		copied.ProjectsKnown = true
		return copied
	}
	private, public := eventOf("PRJ"), eventOf("PUB")
	for name, value := range map[string]string{
		"preparing":     "123 preparing",
		"committed":     "124 committed",
		"unknown_word":  "x",
		"zero_revision": "0 committed",
		"channels":      `124 committed ["C0123456789"]`,
		"nothing":       "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := readScript(t, state(t, "private-a", 9, "PRJ", "synced"), stored(t, "PRJ", 7, "", value),
				stored(t, "synced", 8, conditional, writtenAt), state(t, "private-a", 9))
			require.NoError(t, err)
			require.Equal(t, whole("PRJ"), got)
			require.Equal(t, visible.Withheld, visible.Judge(reader, got, private).Answer)
			require.Equal(t, visible.Whole, visible.Judge(reader, got, public).Answer, "a message of another public project")
		})
	}
}
