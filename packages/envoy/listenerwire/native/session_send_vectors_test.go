//go:build natslive

package native_test

import (
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type sendVectors struct {
	Senders      map[string]sendVectorSender `json:"senders"`
	Agent        []sendVector                `json:"agent"`
	Role         []sendVector                `json:"role"`
	Team         []sendVector                `json:"team"`
	AgentReplies []sendReplyVector           `json:"agent_replies"`
	RoleReplies  []sendReplyVector           `json:"role_replies"`
	Sizes        []struct {
		Kind  string `json:"kind"`
		Unit  string `json:"unit"`
		Most  int    `json:"most"`
		Bytes int    `json:"bytes"`
	} `json:"sizes"`
	Pauses []struct {
		Tries   int    `json:"tries"`
		AfterMs uint64 `json:"after_ms"`
		PauseMs int64  `json:"pause_ms"`
	} `json:"pauses"`
	Fits []struct {
		Kept      int  `json:"kept"`
		KeptBytes int  `json:"kept_bytes"`
		Bytes     int  `json:"bytes"`
		Fits      bool `json:"fits"`
	} `json:"fits"`
	Lines []struct {
		State string `json:"state"`
		ID    string `json:"id"`
		Line  string `json:"line"`
	} `json:"lines"`
}

type sendVectorSender struct {
	Session  string                `json:"session"`
	Subagent string                `json:"subagent"`
	Rights   native.CanonicalScope `json:"rights"`
	Machine  string                `json:"machine"`
	Cwd      string                `json:"cwd"`
	Title    string                `json:"title"`
	Roles    []string              `json:"roles"`
}

type sendVector struct {
	Name   string `json:"name"`
	Sender string `json:"sender"`
	To     struct {
		Session      string `json:"session"`
		Project      string `json:"project"`
		Role         string `json:"role"`
		DeliveryMode string `json:"delivery_mode"`
		Topic        string `json:"topic"`
	} `json:"to"`
	Said struct {
		Text         string          `json:"text"`
		InReplyTo    string          `json:"in_reply_to"`
		Supersedes   string          `json:"supersedes"`
		Urgency      string          `json:"urgency"`
		ExpectsReply json.RawMessage `json:"expects_reply"`
		ExpiresAt    *int64          `json:"expires_at"`
	} `json:"said"`
	Names struct {
		ID  string  `json:"id"`
		Key *string `json:"key"`
		At  int64   `json:"at"`
	} `json:"names"`
	Want *struct {
		PublicationID string          `json:"publication_id"`
		Subject       string          `json:"subject"`
		Headers       [][2]string     `json:"headers"`
		Body          json.RawMessage `json:"body"`
	} `json:"want"`
	Refused string `json:"refused"`
}

type sendReplyVector struct {
	Name          string `json:"name"`
	PublicationID string `json:"publication_id"`
	Reply         struct {
		Status    string `json:"status"`
		ErrorCode string `json:"error_code"`
		Body      string `json:"body"`
	} `json:"reply"`
	Want struct {
		Outcome  native.SessionSendState `json:"outcome"`
		Reason   string                  `json:"reason"`
		AfterMs  uint64                  `json:"after_ms"`
		Repeat   bool                    `json:"repeat"`
		Sequence uint64                  `json:"sequence"`
		EventID  string                  `json:"event_id"`
		Holder   *struct {
			Session     string `json:"session"`
			HolderEpoch uint64 `json:"holder_epoch"`
		} `json:"holder"`
	} `json:"want"`
}

func readSendVectors(t *testing.T) sendVectors {
	t.Helper()
	var vectors sendVectors
	readVectors(t, "session-send", &vectors)
	atLeast(t, "session sends to an agent", len(vectors.Agent), 67)
	atLeast(t, "session sends to a role", len(vectors.Role), 14)
	atLeast(t, "session sends to a team", len(vectors.Team), 26)
	atLeast(t, "answers of the stream", len(vectors.AgentReplies), 28)
	atLeast(t, "answers of the role service", len(vectors.RoleReplies), 18)
	atLeast(t, "session send sizes", len(vectors.Sizes), 6)
	atLeast(t, "session send pauses", len(vectors.Pauses), 11)
	atLeast(t, "session send rooms", len(vectors.Fits), 6)
	atLeast(t, "session send lines", len(vectors.Lines), 2)
	return vectors
}

func (v sendVectors) sender(t *testing.T, name string) native.SessionSender {
	t.Helper()
	stated, ok := v.Senders[name]
	require.True(t, ok, "no sender %q", name)
	return native.SessionSender(stated)
}

func (v sendVector) said() native.SessionSendText {
	return native.SessionSendText{
		Text: v.Said.Text, InReplyTo: v.Said.InReplyTo, Supersedes: v.Said.Supersedes, Urgency: v.Said.Urgency,
		ExpectsReply: strings.Trim(string(v.Said.ExpectsReply), `"`), ExpiresAt: v.Said.ExpiresAt,
	}
}

func (v sendVector) check(t *testing.T, send native.SessionSend, err error) {
	t.Helper()
	if v.Want == nil {
		var refused *native.SessionSendRefused
		require.ErrorAs(t, err, &refused)
		require.Equal(t, v.Refused, refused.Reason)
		return
	}
	require.NoError(t, err)
	require.Equal(t, v.Names.ID, send.ID)
	require.Equal(t, v.Want.PublicationID, send.PublicationID)
	require.Equal(t, v.Want.Subject, send.Subject)
	require.Len(t, send.Headers, len(v.Want.Headers))
	for i, header := range v.Want.Headers {
		require.Equal(t, native.HeaderField{Name: header[0], Value: header[1]}, send.Headers[i])
	}
}

func (v sendVector) checkStored(t *testing.T, send native.SessionSend, err error) {
	t.Helper()
	v.check(t, send, err)
	if v.Want != nil {
		var body string
		require.NoError(t, json.Unmarshal(v.Want.Body, &body))
		require.Equal(t, body, string(send.Body))
	}
}

func TestSessionSendsToAnAgentVectors(t *testing.T) {
	t.Parallel()
	vectors := readSendVectors(t)
	for _, row := range vectors.Agent {
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			send, err := native.AgentSend(vectors.sender(t, row.Sender), native.AgentSendTarget{Session: row.To.Session, Project: row.To.Project}, row.said(), native.SessionSendNames(row.Names))
			row.checkStored(t, send, err)
		})
	}
}

func TestSessionSendsToATeamVectors(t *testing.T) {
	t.Parallel()
	vectors := readSendVectors(t)
	for _, row := range vectors.Team {
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			send, err := native.TeamSend(vectors.sender(t, row.Sender), row.To.Topic, row.said(), native.SessionSendNames(row.Names))
			row.checkStored(t, send, err)
		})
	}
}

func TestSessionSendsToARoleVectors(t *testing.T) {
	t.Parallel()
	vectors := readSendVectors(t)
	for _, row := range vectors.Role {
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			send, err := native.RoleSend(vectors.sender(t, row.Sender), native.RoleSendTarget{Project: row.To.Project, Role: row.To.Role, DeliveryMode: row.To.DeliveryMode}, row.said(), native.SessionSendNames(row.Names))
			row.check(t, send, err)
			if row.Want != nil {
				require.JSONEq(t, string(row.Want.Body), string(send.Body))
			}
		})
	}
}

func TestTheLargestSessionSendVectors(t *testing.T) {
	t.Parallel()
	vectors := readSendVectors(t)
	sender := vectors.sender(t, "of one project, with an id alone")
	names := native.SessionSendNames(vectors.Agent[0].Names)
	send := func(t *testing.T, kind, text string) (int, error) {
		t.Helper()
		said := native.SessionSendText{Text: text}
		if kind == "role" {
			sent, err := native.RoleSend(sender, native.RoleSendTarget{Project: "INFRA", Role: "reviewer"}, said, names)
			return len(sent.Body), err
		}
		sent, err := native.AgentSend(sender, native.AgentSendTarget{Session: vectors.Agent[0].To.Session}, said, names)
		size, tooLarge := copyrules.FinishedText(sent.Body)
		require.False(t, tooLarge, "a mailbox copy has no room for the text of %d bytes", size)
		return int(size), err
	}
	for _, row := range vectors.Sizes {
		t.Run(row.Kind+" "+row.Unit, func(t *testing.T) {
			t.Parallel()
			size, err := send(t, row.Kind, strings.Repeat(row.Unit, row.Most))
			require.NoError(t, err)
			require.Equal(t, row.Bytes, size)
			_, err = send(t, row.Kind, strings.Repeat(row.Unit, row.Most+1))
			var refused *native.SessionSendRefused
			require.ErrorAs(t, err, &refused)
			require.Equal(t, native.SessionSendRefusalTooLarge, refused.Reason)
		})
	}
}

func TestASessionSendThatIsNotUTF8IsRefused(t *testing.T) {
	t.Parallel()
	vectors := readSendVectors(t)
	sender, names := vectors.sender(t, "of one project"), native.SessionSendNames(vectors.Agent[0].Names)
	for name, said := range map[string]native.SessionSendText{
		"text":        {Text: "half \xf0\x9f"},
		"in_reply_to": {Text: "hello", InReplyTo: "half \xf0\x9f"},
		"supersedes":  {Text: "hello", Supersedes: "half \xf0\x9f"},
	} {
		_, err := native.AgentSend(sender, native.AgentSendTarget{Session: "ses_b"}, said, names)
		var refused *native.SessionSendRefused
		require.True(t, errors.As(err, &refused), "%s: %v", name, err)
		require.Equal(t, native.SessionSendRefusalMessage, refused.Reason, name)
	}
}

func TestASessionSendLeavesOutASenderTextThatIsNotUTF8(t *testing.T) {
	t.Parallel()
	vectors := readSendVectors(t)
	sender, names := vectors.sender(t, "of one project"), native.SessionSendNames(vectors.Agent[0].Names)
	sender.Title = "half \xf0\x9f"
	send, err := native.AgentSend(sender, native.AgentSendTarget{Session: "ses_b"}, native.SessionSendText{Text: "hello"}, names)
	require.NoError(t, err)
	require.NotContains(t, string(send.Body), "title")
	require.Contains(t, string(send.Body), `"cwd":"/work/legion"`)
}

func TestWhatBecameOfASessionSendVectors(t *testing.T) {
	t.Parallel()
	vectors := readSendVectors(t)
	check := func(row sendReplyVector, got native.SessionSendOutcome) {
		want := native.SessionSendOutcome{
			State: row.Want.Outcome, Reason: row.Want.Reason, AfterMs: row.Want.AfterMs, Repeat: row.Want.Repeat, Sequence: row.Want.Sequence, EventID: row.Want.EventID,
		}
		if holder := row.Want.Holder; holder != nil {
			want.Holder = &native.RoleSendHolder{Session: holder.Session, HolderEpoch: holder.HolderEpoch}
		}
		require.Equal(t, want, got, row.Name)
	}
	reply := func(row sendReplyVector) native.SessionSendReply {
		return native.SessionSendReply{Status: row.Reply.Status, ErrorCode: row.Reply.ErrorCode, Body: []byte(row.Reply.Body)}
	}
	for _, row := range vectors.AgentReplies {
		check(row, native.AgentSendOutcome(reply(row)))
	}
	for _, row := range vectors.RoleReplies {
		check(row, native.RoleSendOutcome(row.PublicationID, reply(row)))
	}
}

func TestSessionSendKeepingVectors(t *testing.T) {
	t.Parallel()
	vectors := readSendVectors(t)
	for _, row := range vectors.Pauses {
		require.Equal(t, row.PauseMs, native.SessionSendPause(row.Tries, row.AfterMs).Milliseconds(), "%+v", row)
	}
	require.Greater(t, native.SessionSendPause(1, math.MaxUint64), 24*time.Hour)
	for _, row := range vectors.Fits {
		require.Equal(t, row.Fits, native.SessionSendFits(row.Kept, row.KeptBytes, row.Bytes), "%+v", row)
	}
	lines := map[string]string{"kept": native.SessionSendKeptLine, "stored": native.SessionSendStoredLine}
	for _, row := range vectors.Lines {
		require.Equal(t, row.Line, lines[row.State]+" "+row.ID)
	}
}
