package recipients_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatchcli/recipients"
)

func TestLineReadsTheAudienceOfEachAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		answers []string
		want    string
		held    bool
	}{
		{
			name:    "an answer of an older server carries no audience",
			answers: []string{`{"id":"x"}`},
		},
		{
			name:    "a known empty audience is nobody",
			answers: []string{`{"write_recipients":{"known":true,"items":[],"event_ids":[]}}`},
			want:    "Recipients: nobody.",
			held:    true,
		},
		{
			name:    "an unanswered listener is unknown",
			answers: []string{`{"write_recipients":{"known":false,"items":[],"event_ids":[]}}`},
			want:    "Recipients: unknown.",
			held:    true,
		},
		{
			name:    "an unreadable audience is not nobody",
			answers: []string{`{"write_recipients":{"known":true,"items":null}}`},
			want:    "Recipients: unknown.",
			held:    true,
		},
		{
			name:    "a null audience is unknown",
			answers: []string{`{"write_recipients":null}`},
			want:    "Recipients: unknown.",
			held:    true,
		},
		{
			name: "people and addressed roles, with the role's holder folded in",
			answers: []string{`{"write_recipients":{"known":true,"event_ids":[17],"items":[
				{"kind":"person","id":"jos\u00e9@example.test","state":"inbox"},
				{"kind":"session","id":"receiver","state":"subscribed"},
				{"kind":"role","id":"reviewer","session_id":"receiver","state":"routed"}]}}`},
			want: "Recipients: person:josé@example.test (inbox); role:reviewer (holder session:receiver, routed).",
			held: true,
		},
		{
			name: "a recorded attempt keeps its own state",
			answers: []string{`{"write_recipients":{"known":true,"event_ids":[18],"items":[
				{"kind":"role","id":"reviewer","state":"attempted","attempts":[
					{"target":"role:reviewer","session_id":"receiver","state":"pending","attempt":1,"delivery":"steer","kept":false}]}]}}`},
			want: "Recipients: role:reviewer (attempted, role:reviewer attempt 1: pending, steer, session:receiver).",
			held: true,
		},
		{
			name: "a missing audience of one compound write never means nobody",
			answers: []string{
				`{"write_recipients":{"known":true,"items":[],"event_ids":[32]}}`,
				`{}`,
			},
			want: "Recipients: unknown.",
			held: true,
		},
		{
			name: "a compound write keeps the receivers of an earlier role holder",
			answers: []string{
				`{"write_recipients":{"known":true,"event_ids":[32],"items":[{"kind":"role","id":"reviewer","state":"routed","session_id":"receiver-now"}]}}`,
				`{"write_recipients":{"known":true,"event_ids":[31],"items":[{"kind":"role","id":"reviewer","state":"routed","session_id":"receiver-before"}]}}`,
			},
			want: "Recipients: role:reviewer (holder session:receiver-now, routed); session:receiver-before (routed).",
			held: true,
		},
		{
			name:    "an id that holds a line break starts no line of its own",
			answers: []string{`{"write_recipients":{"known":true,"event_ids":[20],"items":[{"kind":"session","id":"reader\nFORGED_LINE","state":"subscribed"}]}}`},
			want:    `Recipients: session:reader\nFORGED_LINE (subscribed).`,
			held:    true,
		},
		{
			name:    "a role with no holder says that Envoy keeps the message",
			answers: []string{`{"write_recipients":{"known":true,"event_ids":[1],"items":[{"kind":"role","id":"architect","state":"will_keep"}]}}`},
			want:    "Recipients: role:architect (no holder; Envoy keeps for the next holder).",
			held:    true,
		},
		{
			name: "an unkept attempt of a role with no session makes the audience unknown",
			answers: []string{`{"write_recipients":{"known":true,"event_ids":[1],"items":[
				{"kind":"role","id":"reviewer","state":"attempted","attempts":[{"item_id":"i1","target":"role:reviewer","state":"pending","attempt":1,"delivery":"steer","kept":false}]}]}}`},
			want: "Recipients: unknown; known recipients: role:reviewer (attempted, role:reviewer attempt 1: pending, steer).",
			held: true,
		},
		{
			name: "a kept attempt of a role with no session leaves the audience known",
			answers: []string{`{"write_recipients":{"known":true,"event_ids":[1],"items":[
				{"kind":"role","id":"reviewer","state":"attempted","attempts":[{"item_id":"i1","target":"role:reviewer","state":"pending","attempt":1,"delivery":"steer","kept":true}]}]}}`},
			want: "Recipients: role:reviewer (attempted, role:reviewer attempt 1: pending, steer, kept).",
			held: true,
		},
		{
			name: "a session that an attempt names folds into its role",
			answers: []string{`{"write_recipients":{"known":true,"event_ids":[1],"items":[
				{"kind":"role","id":"reviewer","state":"attempted","attempts":[{"item_id":"i1","target":"role:reviewer","session_id":"s1","state":"sent","attempt":1,"delivery":"steer","kept":false}]},
				{"kind":"session","id":"s1","state":"routed","attempts":[{"item_id":"i1","target":"session:s1","state":"delivered","attempt":1,"delivery":"steer","kept":true}]}]}}`},
			want: "Recipients: role:reviewer (routed, role:reviewer attempt 1: sent, steer, session:s1, session:s1 attempt 1: delivered, steer, kept).",
			held: true,
		},
		{
			name: "a subscribed session raises the state of its role",
			answers: []string{`{"write_recipients":{"known":true,"event_ids":[1],"items":[
				{"kind":"session","id":"s1","state":"subscribed"},
				{"kind":"role","id":"reviewer","state":"attempted","session_id":"s1"}]}}`},
			want: "Recipients: role:reviewer (holder session:s1, subscribed).",
			held: true,
		},
		{
			name: "a skipped role keeps its session as a recipient of its own",
			answers: []string{`{"write_recipients":{"known":true,"event_ids":[1],"items":[
				{"kind":"role","id":"reviewer","state":"skipped","session_id":"s1"},
				{"kind":"session","id":"s1","state":"routed"}]}}`},
			want: "Recipients: role:reviewer (holder session:s1, skipped); session:s1 (routed).",
			held: true,
		},
		{
			name: "a later answer replaces the attempt of the same item, target and number",
			answers: []string{
				`{"write_recipients":{"known":true,"event_ids":[1],"items":[{"kind":"role","id":"r","state":"attempted","session_id":"s1","attempts":[{"item_id":"a","target":"role:r","session_id":"s1","state":"pending","attempt":1,"delivery":"steer","kept":false}]}]}}`,
				`{"write_recipients":{"known":true,"event_ids":[2],"items":[{"kind":"role","id":"r","state":"routed","session_id":"s1","attempts":[{"item_id":"a","target":"role:r","session_id":"s1","state":"sent","attempt":1,"delivery":"steer","kept":false},{"item_id":"a","target":"role:r","session_id":"s1","state":"pending","attempt":2,"delivery":"aside","kept":true}]}]}}`,
			},
			want: "Recipients: role:r (holder session:s1, attempted, role:r attempt 1: sent, steer, session:s1, role:r attempt 2: pending, aside, session:s1, kept).",
			held: true,
		},
		{
			name: "an attempt with no delivery is not an audience",
			answers: []string{`{"write_recipients":{"known":true,"event_ids":[1],"items":[
				{"kind":"role","id":"r","state":"routed","attempts":[{"target":"role:r","state":"sent","attempt":1,"kept":false}]}]}}`},
			want: "Recipients: unknown.",
			held: true,
		},
		{
			name:    "an event id that is no whole number is not an audience",
			answers: []string{`{"write_recipients":{"known":true,"event_ids":[1.5],"items":[{"kind":"session","id":"s","state":"routed"}]}}`},
			want:    "Recipients: unknown.",
			held:    true,
		},
		{
			name:    "a null session id is not an audience",
			answers: []string{`{"write_recipients":{"known":true,"event_ids":[1],"items":[{"kind":"session","id":"s","state":"routed","session_id":null}]}}`},
			want:    "Recipients: unknown.",
			held:    true,
		},
		{
			name:    "a null known is not an audience",
			answers: []string{`{"write_recipients":{"known":null,"event_ids":[1],"items":[]}}`},
			want:    "Recipients: unknown.",
			held:    true,
		},
		{
			name:    "a null kind is not an audience",
			answers: []string{`{"write_recipients":{"known":true,"event_ids":[1],"items":[{"kind":null,"id":"s","state":"routed"}]}}`},
			want:    "Recipients: unknown.",
			held:    true,
		},
		{
			name:    "a null kept of an attempt is not an audience",
			answers: []string{`{"write_recipients":{"known":true,"event_ids":[1],"items":[{"kind":"role","id":"r","state":"routed","attempts":[{"target":"t","state":"sent","attempt":2,"delivery":"steer","kept":null}]}]}}`},
			want:    "Recipients: unknown.",
			held:    true,
		},
		{
			name:    "a null item id of an attempt is not an audience",
			answers: []string{`{"write_recipients":{"known":true,"event_ids":[1],"items":[{"kind":"role","id":"r","state":"routed","attempts":[{"target":"t","state":"sent","attempt":2,"delivery":"steer","kept":false,"item_id":null}]}]}}`},
			want:    "Recipients: unknown.",
			held:    true,
		},
		{
			name:    "members that the command does not know are kept out of the line",
			answers: []string{`{"write_recipients":{"known":true,"event_ids":[1],"later":"x","items":[{"kind":"session","id":"s","state":"routed","color":"red","attempts":[{"target":"t","state":"sent","attempt":3,"delivery":"steer","kept":false,"note":1}]}]}}`},
			want:    "Recipients: session:s (routed, t attempt 3: sent, steer).",
			held:    true,
		},
		{
			name:    "an answer that is no object carries no audience",
			answers: []string{`[1]`},
		},
		{
			name: "an answer that is no object leaves a compound audience unknown",
			answers: []string{
				`{"write_recipients":{"known":true,"items":[],"event_ids":[]}}`,
				`"x"`,
			},
			want: "Recipients: unknown.",
			held: true,
		},
		{
			name: "a role that gains a holder keeps its first row and names the new session",
			answers: []string{
				`{"write_recipients":{"known":true,"event_ids":[1],"items":[{"kind":"role","id":"r","state":"routed"}]}}`,
				`{"write_recipients":{"known":true,"event_ids":[2],"items":[{"kind":"role","id":"r","state":"routed","session_id":"s2"}]}}`,
			},
			want: "Recipients: role:r (routed); session:s2 (routed).",
			held: true,
		},
		{
			name:    "a log marker and a format character in an id are escaped",
			answers: []string{`{"write_recipients":{"known":true,"event_ids":[1],"items":[{"kind":"person","id":"##[group]x\u200by","state":"inbox"}]}}`},
			want:    `Recipients: person:##\x5bgroup]x\u200by (inbox).`,
			held:    true,
		},
		{
			name: "an unknown audience still names the recipients it knows",
			answers: []string{`{"write_recipients":{"known":false,"event_ids":[1],"items":[
				{"kind":"person","id":"a@example.test","state":"inbox"},{"kind":"session","id":"s","state":"routed"}]}}`},
			want: "Recipients: unknown; known recipients: person:a@example.test (inbox); session:s (routed).",
			held: true,
		},
		{
			name:    "an audience with no event ids is not an audience",
			answers: []string{`{"write_recipients":{"known":true,"items":[]}}`},
			want:    "Recipients: unknown.",
			held:    true,
		},
		{
			name:    "an audience that does not say whether it is known is not an audience",
			answers: []string{`{"write_recipients":{"items":[],"event_ids":[]}}`},
			want:    "Recipients: unknown.",
			held:    true,
		},
		{
			name:    "a whole number written with a fraction is a number",
			answers: []string{`{"write_recipients":{"known":true,"event_ids":[2.0],"items":[{"kind":"role","id":"r","state":"routed","attempts":[{"target":"t","state":"sent","attempt":2.0,"delivery":"steer","kept":false,"session_id":"s9"}]}]}}`},
			want:    "Recipients: role:r (routed, t attempt 2: sent, steer, session:s9).",
			held:    true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			answers := make([][]byte, len(row.answers))
			for index, answer := range row.answers {
				answers[index] = []byte(answer)
			}
			line, held := recipients.Line(answers...)
			if held != row.held || line != row.want {
				t.Fatalf("Line() = %q, %v; want %q, %v", line, held, row.want, row.held)
			}
		})
	}
}

func TestAppendAddsTheLineBelowTheCommandsText(t *testing.T) {
	t.Parallel()
	answer := []byte(`{"write_recipients":{"known":true,"items":[],"event_ids":[3]}}`)
	if text := recipients.Append("Recorded pass for check k1.", answer); text != "Recorded pass for check k1.\nRecipients: nobody." {
		t.Fatalf("Append() = %q", text)
	}
	if text := recipients.Append("Recorded pass for check k1.", []byte(`{"id":"x"}`)); text != "Recorded pass for check k1." {
		t.Fatalf("Append() with no audience = %q", text)
	}
}
