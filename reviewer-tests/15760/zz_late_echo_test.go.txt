package claudebridge

import "testing"

// Claude Code queues an input and never starts it. Its step ends without a word about it. Then Claude Code echoes it,
// and after that cancels it. An echo before the start confirms nothing by itself (ARCHITECTURE.md).
func TestZZEchoAfterTheStepOfAnInputThatNeverStarted(t *testing.T) {
	for _, row := range []struct {
		name string
		end  func(b *bridge, input string)
	}{
		{"an error result that names nothing", func(b *bridge, _ string) {
			b.fromClaude([]byte(`{"type":"result","subtype":"error_during_execution","is_error":true}`))
		}},
		{"a Stop, and a result with no turn", func(b *bridge, input string) {
			identityStop(b)
			identityLine(b, input, zeroTurnInterrupt)
		}},
	} {
		for _, echoed := range []bool{false, true} {
			name := map[bool]string{false: "CONTROL no echo, ", true: "a late echo, "}[echoed] + row.name
			t.Run(name, func(t *testing.T) {
				b := identityBridge()
				answer := make(chan InboxAnswer, 2)
				b.deliver(delivery{id: "card", uuid: recordedInput, content: "a card", answer: answer, correlated: true})
				identityRow(b, recordedInput, "queued")
				row.end(b, recordedInput)
				t.Logf("after the step: %s, open %d", zzHeard(answer), len(b.unsettled))
				if len(b.unsettled) != 1 {
					t.Skip("this end leaves nothing open")
				}
				if echoed {
					identityEcho(b, recordedInput)
				}
				said := zzHeard(answer)
				identityRow(b, recordedInput, "cancelled")
				after := zzHeard(answer)
				again := make(chan InboxAnswer, 2)
				b.deliver(delivery{id: "again", repeats: recordedInput, content: "a card", answer: again, correlated: true})
				t.Logf("after the echo: %s; after the cancel: %s; a later copy: %s, with Claude Code: %t", said, after, zzHeard(again), b.native.uuid != "")
				if b.native.uuid == "" {
					t.Error("Claude Code dropped the card, and no later copy goes to it")
				}
				if said == "taken" {
					t.Error("the plugin hears that Claude Code took a card that it then dropped")
				}
			})
		}
	}
}

// Claude Code drops a named input, and the plugin hears "not taken". An echo of it comes only then.
func TestZZEchoOfAnInputThatWasAlreadyDropped(t *testing.T) {
	for _, echoed := range []bool{false, true} {
		t.Run(map[bool]string{false: "CONTROL no echo", true: "an echo after the drop"}[echoed], func(t *testing.T) {
			b := identityBridge()
			answer := identityStable(b, "person", recordedInput)
			identityRow(b, recordedInput, "queued")
			identityCancelled(b)
			said := zzHeard(answer)
			if echoed {
				identityEcho(b, recordedInput)
			}
			again := identityRepeat(b, recordedInput)
			t.Logf("the first line: %s; a later copy: %s, with Claude Code: %t", said, zzHeard(again), b.native.uuid != "")
			if b.native.uuid == "" {
				t.Error("Claude Code dropped the message, and no later copy goes to it")
			}
		})
	}
}

// A line that names no input, on a connection that asked for capabilities.
func TestZZEarlyEchoOfALineWithoutAnInput(t *testing.T) {
	for _, queued := range []bool{true, false} {
		t.Run(map[bool]string{true: "CONTROL queued before the echo", false: "echoed before it is queued"}[queued], func(t *testing.T) {
			b := identityBridge()
			answer := make(chan InboxAnswer, 2)
			b.deliver(delivery{id: "card", content: "a card", answer: answer, correlated: true})
			in := b.native.uuid
			if queued {
				identityRow(b, in, "queued")
			}
			identityEcho(b, in)
			said := zzHeard(answer)
			identityCancelled(b)
			t.Logf("after the echo: %s; after the drop: %s", said, zzHeard(answer))
			if said == "taken" {
				t.Error("the plugin hears that Claude Code took a card that it then dropped")
			}
		})
	}
}
