//go:build natslive

// The daemon's agent-input family: direct mail of the session it addresses, above the cut by source
// identity and sequence alone, mapped through the recovery chain after a restore. The recovery
// chains here are test-written, in the shape of the recovery record's pending agreement, since no
// restore writes recovery records yet.

package protocol_test

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The source identities of the cut table: S1 the cut's, S2 and S3 its restores, S9 one no chain
// reaches.
const (
	idS1 = "src-s1"
	idS2 = "src-s2"
	idS3 = "src-s3"
	idS9 = "src-s9"
)

// The state table "The agent-input cut", one row each, with one row more that a retained family
// source above the cut under a linked restore is routed, so it is rebuilt in order. Session ses_a
// has a context of scope INFRA and one of scope LEGION, and ses_b follows every notification and the
// Legion lanes; the family source addresses ses_a under the INFRA daemon's token, and its publisher
// set Envoy-Origin-Subject to ses_b's family subject, which no copy takes. A row's earlier sources
// are stored before its decided one. The cut barrier copies nothing whatever its Nats-Msg-Id: none,
// or a fresh one of 128 random bits, as the operator's agent-input-cut verb gives each attempt,
// under a cut and under none. Every parse class of native.ParseAgentInputSubject has a row whose
// subjects parse to it, which the test checks against native's committed parse vectors.
func TestTheAgentInputCutDecidesEachCase(t *testing.T) {
	const sid = "ses_a"
	family := agentInput(t, "infra", sid)
	malformed := []string{
		"notifications.legion..input.v1." + sid + ".instruction",
		"notifications.legion.*.input.v1." + sid + ".instruction",
		"notifications.legion._.input.v1." + sid + ".instruction",
		"notifications.legion.x.input.v1." + sid + ".instruction",
		"notifications.legion.infra.input.v1." + sid,
		"notifications.legion.infra.input.v2." + sid + ".instruction",
		"notifications.legion.infra.input.v1.ses+a.instruction",
		"notifications.legion.infra.input.v1." + sid + ".chat",
	}
	cut := &protocol.Position{StreamID: idS1, Seq: 100}
	type src struct {
		stream string
		seq    uint64
		at     time.Time
	}
	rows := []struct {
		name  string
		cut   *protocol.Position
		chain testWrittenChain
		// earlier are family sources stored before the decided one, and decided is the row's source.
		earlier []src
		decided src
		// subjects are the decided source's subjects, the family's when empty, and msgID their
		// Nats-Msg-Id, none when empty.
		subjects []string
		msgID    string
		// wantCopied is whether the decided source is copied to ses_a's INFRA context alone, and
		// wantOutcome its outcome when it is copied nowhere.
		wantCopied  bool
		wantOutcome string
		// wantCut is the cut the partition maps to the decided source's identity, nil for none.
		wantCut *protocol.Position
	}{
		{
			name:        "no cut setting: a parsed family source is copied nowhere, agent_input_before_cut",
			decided:     src{idS1, 500, at(500)},
			wantOutcome: protocol.AgentInputBeforeCut,
		},
		{
			name:        "cut (S1, 100): S1 seq 100 is agent_input_before_cut",
			cut:         cut,
			decided:     src{idS1, 100, at(100)},
			wantOutcome: protocol.AgentInputBeforeCut,
			wantCut:     cut,
		},
		{
			name:       "cut (S1, 100): S1 seq 101 is direct mail of <sid> in each context whose scope permits the token's project",
			cut:        cut,
			decided:    src{idS1, 101, at(101)},
			wantCopied: true,
			wantCut:    cut,
		},
		{
			name:       "cut (S1, 100): S1 seq 101 stored earlier than seq 100 is routed; sequences decide, stored times never",
			cut:        cut,
			earlier:    []src{{idS1, 100, at(3600)}},
			decided:    src{idS1, 101, at(0)},
			wantCopied: true,
			wantCut:    cut,
		},
		{
			name:        "cut (S1, 100): S1 seq 99 stored later than seq 101 is agent_input_before_cut",
			cut:         cut,
			decided:     src{idS1, 99, at(7200)},
			wantOutcome: protocol.AgentInputBeforeCut,
			wantCut:     cut,
		},
		{
			name:       "cut (S1, 100), S1 to S2 restored through 120: S2 seq 150 routed, the cut becomes (S2, 100)",
			cut:        cut,
			chain:      testWrittenChain{{RecoveryID: "r1", From: idS1, To: idS2, RestoredThrough: 120}},
			decided:    src{idS2, 150, at(150)},
			wantCopied: true,
			wantCut:    &protocol.Position{StreamID: idS2, Seq: 100},
		},
		{
			name:        "cut (S1, 100), S1 to S2 restored through 120: S2 seq 90 is agent_input_before_cut",
			cut:         cut,
			chain:       testWrittenChain{{RecoveryID: "r1", From: idS1, To: idS2, RestoredThrough: 120}},
			decided:     src{idS2, 90, at(90)},
			wantOutcome: protocol.AgentInputBeforeCut,
			wantCut:     &protocol.Position{StreamID: idS2, Seq: 100},
		},
		{
			name:       "cut (S1, 100), S1 to S2 restored through 120: S2 seq 110, a retained source above the cut, is routed and so rebuilt in order",
			cut:        cut,
			chain:      testWrittenChain{{RecoveryID: "r1", From: idS1, To: idS2, RestoredThrough: 120}},
			decided:    src{idS2, 110, at(110)},
			wantCopied: true,
			wantCut:    &protocol.Position{StreamID: idS2, Seq: 100},
		},
		{
			name:        "cut (S1, 100), S1 to S2 restored through 80: S2 seq 75 at or below restored_through, agent_input_before_cut under the cut (S2, 80)",
			cut:         cut,
			chain:       testWrittenChain{{RecoveryID: "r1", From: idS1, To: idS2, RestoredThrough: 80}},
			decided:     src{idS2, 75, at(75)},
			wantOutcome: protocol.AgentInputBeforeCut,
			wantCut:     &protocol.Position{StreamID: idS2, Seq: 80},
		},
		{
			name:       "cut (S1, 100), S1 to S2 restored through 80: S2 seq 81 is a new source above the restored tail, routed",
			cut:        cut,
			chain:      testWrittenChain{{RecoveryID: "r1", From: idS1, To: idS2, RestoredThrough: 80}},
			decided:    src{idS2, 81, at(81)},
			wantCopied: true,
			wantCut:    &protocol.Position{StreamID: idS2, Seq: 80},
		},
		{
			name: "cut (S1, 100), S1 to S2 through 120 and S2 to S3 through 110: S3 seq 200 routed, the cut becomes (S3, 100)",
			cut:  cut,
			chain: testWrittenChain{
				{RecoveryID: "r1", From: idS1, To: idS2, RestoredThrough: 120},
				{RecoveryID: "r2", From: idS2, To: idS3, RestoredThrough: 110},
			},
			decided:    src{idS3, 200, at(200)},
			wantCopied: true,
			wantCut:    &protocol.Position{StreamID: idS3, Seq: 100},
		},
		{
			name:        "cut (S1, 100), no chain from S1 to S9: S9 seq 500 is agent_input_before_cut until a new cut",
			cut:         cut,
			chain:       testWrittenChain{{RecoveryID: "r1", From: idS1, To: idS2, RestoredThrough: 120}},
			decided:     src{idS9, 500, at(500)},
			wantOutcome: protocol.AgentInputBeforeCut,
		},
		{
			name:     "any cut: notifications.envoy.agentinput.cut with no Nats-Msg-Id copies nothing",
			cut:      cut,
			decided:  src{idS1, 500, at(500)},
			subjects: []string{native.AgentInputCutSubject},
		},
		{
			name:     "any cut: notifications.envoy.agentinput.cut with a fresh 128-bit Nats-Msg-Id copies nothing",
			cut:      cut,
			decided:  src{idS1, 500, at(500)},
			subjects: []string{native.AgentInputCutSubject},
			msgID:    freshMsgID(),
		},
		{
			name:     "no cut setting: notifications.envoy.agentinput.cut with a fresh 128-bit Nats-Msg-Id copies nothing",
			decided:  src{idS1, 500, at(500)},
			subjects: []string{native.AgentInputCutSubject},
			msgID:    freshMsgID(),
		},
		{
			name:        "any cut: a subject under notifications.legion.<token>.input. that does not parse is copied nowhere, agent_input_malformed",
			cut:         cut,
			decided:     src{idS1, 500, at(500)},
			subjects:    malformed,
			wantOutcome: protocol.AgentInputMalformed,
		},
	}

	type parseClass struct{ class, reason string }
	covered := map[parseClass]bool{}
	for _, row := range rows {
		subjects := row.subjects
		if subjects == nil {
			subjects = []string{family}
		}
		for _, subject := range subjects {
			parse := native.ParseAgentInputSubject(subject)
			covered[parseClass{parse.Class, parse.Reason}] = true
		}
	}
	for _, vector := range agentInputParseVectors(t) {
		parse := native.ParseAgentInputSubject(vector)
		if !covered[parseClass{parse.Class, parse.Reason}] {
			t.Errorf("native's parse class %q (%q), of %s, has no row of the cut table", parse.Class, parse.Reason, vector)
		}
	}

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				subjects := row.subjects
				if subjects == nil {
					subjects = []string{family}
				}
				for _, subject := range subjects {
					var chain protocol.RecoveryChain
					if row.chain != nil {
						chain = row.chain
					}
					p := onePartition(t, protocol.Config{AgentInputAfter: row.cut, Recovery: chain})
					names := map[string]string{ctxID(1): "infra", ctxID(2): "legion", ctxID(3): "follower"}
					step(t, p, contextSource(t, 1, sid, ctxID(1), at(1), protocol.ContextRecord{Kind: protocol.RecordRegistration, Scope: scope("INFRA")}))
					step(t, p, contextSource(t, 2, sid, ctxID(2), at(2), protocol.ContextRecord{Kind: protocol.RecordRegistration, Scope: scope("LEGION")}))
					step(t, p, contextSource(t, 3, "ses_b", ctxID(3), at(3), protocol.ContextRecord{
						Kind: protocol.RecordRegistration, Scope: scope("INFRA"), Topics: []string{"notifications.>", "notifications.legion.>"},
					}))
					for _, e := range row.earlier {
						step(t, p, protocol.Source{StreamID: e.stream, Seq: e.seq, Subject: family, StoredAt: e.at})
					}
					publisher := map[string][]string{native.HeaderOriginSubject: {agentInput(t, "infra", "ses_b")}}
					if row.msgID != "" {
						publisher["Nats-Msg-Id"] = []string{row.msgID}
					}
					result := step(t, p, protocol.Source{StreamID: row.decided.stream, Seq: row.decided.seq, Subject: subject, StoredAt: row.decided.at, Header: publisher})
					got := copiedTo(result.Writes, names)
					if row.wantCopied {
						if !slices.Equal(got, []string{sid + "/infra"}) {
							t.Errorf("%s is copied to %q, want ses_a's INFRA context alone", subject, got)
						}
						for _, w := range writesOf(result.Writes, protocol.WriteCopy) {
							if w.OriginSubject != subject {
								t.Errorf("the copy's origin subject is %s, want the stored subject %s", w.OriginSubject, subject)
							}
						}
					} else if len(result.Writes) != 0 {
						t.Errorf("%s owes %+v, want nothing", subject, result.Writes)
					}
					if result.AgentInput != row.wantOutcome {
						t.Errorf("%s's outcome is %q, want %q", subject, result.AgentInput, row.wantOutcome)
					}
					if row.wantCut != nil {
						if mapped := p.State().Cut; mapped == nil || *mapped != *row.wantCut {
							t.Errorf("the cut maps to %v, want %v", mapped, *row.wantCut)
						}
					}
				}
			})
		})
	}
}

// freshMsgID is a publication id as the operator's agent-input-cut verb gives each attempt of the
// barrier: 128 random bits, in hex.
func freshMsgID() string {
	var id [16]byte
	_, _ = rand.Read(id[:]) // crypto/rand.Read never fails.
	return hex.EncodeToString(id[:])
}

// agentInputParseVectors are the subjects of native's committed parse vectors,
// packages/contracts/fixtures/envoy-native/agent-input.json, one or more of each parse class.
func agentInputParseVectors(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "envoy-native", "agent-input.json"))
	if err != nil {
		t.Fatalf("read native's agent-input vectors: %v", err)
	}
	var vectors struct {
		Parse []struct {
			Subject string `json:"subject"`
		} `json:"parse"`
	}
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatalf("decode native's agent-input vectors: %v", err)
	}
	if len(vectors.Parse) == 0 {
		t.Fatal("native's agent-input vectors hold no parse vector")
	}
	subjects := make([]string, len(vectors.Parse))
	for i, v := range vectors.Parse {
		subjects[i] = v.Subject
	}
	return subjects
}

// A family source above the cut reaches every registered context of the session it addresses
// whose scope permits the token's project, from its subject alone: no context of another project,
// no retired context, no other session's context, and no context of a session of another partition.
func TestAnAgentInputMessageReachesEveryPermittedContextOfItsSessionOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sid, other := sessionsOf(t, 0, 2, 2)
		elsewhere := sessionsOfOtherPartition(t, 0, 2)
		p, err := protocol.New(config(protocol.Config{AgentInputAfter: &protocol.Position{StreamID: streamA, Seq: 1}}, 0, 2), protocol.State{})
		if err != nil {
			t.Fatal(err)
		}
		names := map[string]string{ctxID(1): "c1", ctxID(2): "c2", ctxID(3): "c3", ctxID(4): "c4", ctxID(5): "c5"}
		step(t, p, registration(t, 2, sid, ctxID(1), scope("INFRA")))
		step(t, p, registration(t, 3, sid, ctxID(2), scope("INFRA", "LEGION")))
		step(t, p, registration(t, 4, sid, ctxID(3), scope("LEGION")))
		step(t, p, registration(t, 5, sid, ctxID(4), scope("INFRA")))
		step(t, p, contextSource(t, 6, sid, ctxID(4), at(6), protocol.ContextRecord{Kind: protocol.RecordRetirement, Cut: 5, Scope: scope("INFRA")}))
		step(t, p, registration(t, 7, other, ctxID(5), scope("INFRA")))
		result := step(t, p, source(10, agentInput(t, "infra", sid), at(10)))
		if got := copiedTo(result.Writes, names); !slices.Equal(got, []string{sid + "/c1", sid + "/c2"}) {
			t.Fatalf("the family source is copied to %q, want c1 and c2 of its session", got)
		}
		for _, w := range writesOf(result.Writes, protocol.WriteCopy) {
			if w.OriginProject != "INFRA" || w.OriginSubject != agentInput(t, "infra", sid) || w.Settling {
				t.Errorf("the copy to %s has origin %q of %q, settling %t; want the stored subject of INFRA, ordinary", names[w.Context], w.OriginSubject, w.OriginProject, w.Settling)
			}
		}
		away := step(t, p, source(11, agentInput(t, "infra", elsewhere), at(11)))
		if len(away.Writes) != 0 {
			t.Fatalf("a family source of another partition's session owes %+v here, want nothing", away.Writes)
		}
	})
}

// The family is never matched against a follow: a context that follows every notification, or the
// Legion lanes, or the family's own subject, of a session the source does not address, gets no copy.
func TestAWildcardFollowNeverCopiesTheFamily(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := onePartition(t, protocol.Config{AgentInputAfter: &protocol.Position{StreamID: streamA, Seq: 1}})
		family := agentInput(t, "infra", "ses_a")
		step(t, p, registration(t, 2, "ses_b", ctxID(1), scope("INFRA"), "notifications.>"))
		step(t, p, registration(t, 3, "ses_c", ctxID(2), scope("INFRA"), "notifications.legion.>"))
		step(t, p, registration(t, 4, "ses_d", ctxID(3), scope("INFRA"), family, "notifications.legion.infra.input.>"))
		result := step(t, p, source(10, family, at(10)))
		if len(result.Writes) != 0 {
			t.Fatalf("the family source owes %+v to followers, want nothing", result.Writes)
		}
		control := step(t, p, source(11, "notifications.legion.infra.state", at(11)))
		if len(writesOf(control.Writes, protocol.WriteCopy)) != 2 {
			t.Fatalf("a Legion lane beside it is copied %d times, want to both wildcard followers", len(writesOf(control.Writes, protocol.WriteCopy)))
		}
	})
}
