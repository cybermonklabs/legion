package docs

import (
	"bytes"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

// writtenMessage is one whole binary message a room wrote to a socket, read as decodeRoomFrame
// reads it, with a stateless message's payload.
type writtenMessage struct {
	roomFrame
	stateless string
}

// answers is whether the message carries the room's state in answer to a SyncStep1: a sync Update
// or the SyncStep2 that ends the answer.
func (m writtenMessage) answers() bool {
	return m.tag == hocuspocusSync && (m.sync == ygsync.MsgUpdate || m.sync == ygsync.MsgSyncStep2)
}

// writtenMessages reads the whole binary messages of stream, the bytes a server wrote to one
// socket (streamOf), after its HTTP response head, up to the first frame the stream holds only
// part of.
func writtenMessages(stream []byte) ([]writtenMessage, error) {
	head := bytes.Index(stream, []byte("\r\n\r\n"))
	if head < 0 {
		return nil, nil
	}
	var messages []writtenMessage
	for rest := stream[head+4:]; len(rest) > 0; {
		frame, after, err := nextServerFrame(rest)
		if err != nil || !frame.whole {
			return messages, err
		}
		rest = after
		if frame.opcode != opcodeBinary {
			continue
		}
		decoded, err := decodeRoomFrame(frame.payload)
		if err != nil {
			return nil, err
		}
		message := writtenMessage{roomFrame: decoded}
		if decoded.tag == hocuspocusStatelessType {
			decoder := encoding.NewDecoder(frame.payload)
			_, _ = decoder.ReadVarString()
			_, _ = decoder.ReadVarUint()
			if message.stateless, err = decoder.ReadVarString(); err != nil {
				return nil, err
			}
		}
		messages = append(messages, message)
	}
	return messages, nil
}

// A browser that reconnects with the copy it kept asks the room for what the copy lacks, and the
// room heads its answer with contracts.DocumentAnswerStartMessage, in the same write as the
// answer's frames: on the socket, the message comes before every frame of the answer and right
// before its first, the answer's Updates and its SyncStep2 follow with nothing between them, and
// the one answer the browser read (docspeer's Answers) is those frames, in that order, which leave
// its copy holding what was written while it was away.
func TestAReconnectingBrowserReadsTheAnswerStartMessageAndThenTheAnswer(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Before the browser left.\n")
	server := newRecordingServer(t, service)
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + artifactID + "?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())
	header := http.Header{"X-Dispatch-User": []string{"alice"}}

	browser := docstest.Dial(t, url, header, artifactID, crdt.New())
	testwait.Receive(t, "the room's answer to the browser's first SyncStep1", browser.Answers)
	browser.Close()
	const away = "Written while the browser was away."
	if _, err := joinedReplaceText(service, artifactID, away+"\n", model.Actor{Kind: "user", ID: "bob"}); err != nil {
		t.Fatalf("write the document while the browser is away: %v", err)
	}

	again := docstest.Dial(t, url, header, artifactID, browser.Doc)
	answer := testwait.Receive(t, "the room's answer to the reconnect's SyncStep1", again.Answers)
	if rendered := peerMarkdown(again); !strings.Contains(rendered, away) {
		t.Fatalf("the reconnected browser's copy renders %q, want the text written while it was away", rendered)
	}

	server.accepted.mu.Lock()
	sockets := slices.Clone(server.accepted.accepted)
	server.accepted.mu.Unlock()
	if len(sockets) != 2 {
		t.Fatalf("the server accepted %d sockets, want the browser's two", len(sockets))
	}
	messages := testwait.Until(t, "the record of the reconnect's socket to hold the answer's SyncStep2", func() ([]writtenMessage, bool) {
		writes, _ := sockets[1].record()
		messages, err := writtenMessages(streamOf(writes))
		if err != nil {
			t.Fatalf("read what the server wrote to the reconnect's socket: %v", err)
		}
		return messages, slices.ContainsFunc(messages, func(m writtenMessage) bool { return m.tag == hocuspocusSync && m.sync == ygsync.MsgSyncStep2 })
	})

	start := slices.IndexFunc(messages, func(m writtenMessage) bool { return m.tag == hocuspocusStatelessType })
	if start < 0 || messages[start].stateless != contracts.DocumentAnswerStartMessage {
		t.Fatalf("the reconnect's socket read no stateless message %q before its answer: %+v", contracts.DocumentAnswerStartMessage, messages)
	}
	if slices.ContainsFunc(messages[:start], writtenMessage.answers) {
		t.Fatalf("a frame of the answer came before the answer's start message: %+v", messages)
	}
	end := start + 1
	for end < len(messages) && messages[end].tag == hocuspocusSync && messages[end].sync == ygsync.MsgUpdate {
		end++
	}
	if end == len(messages) || messages[end].tag != hocuspocusSync || messages[end].sync != ygsync.MsgSyncStep2 {
		t.Fatalf("the answer's start message is not followed by Updates and then the SyncStep2: %+v", messages)
	}
	wire := messages[start+1 : end+1]
	if len(wire) != len(answer) {
		t.Fatalf("the browser read an answer of %d frames, and the socket carried %d after the start message", len(answer), len(wire))
	}
	for i, message := range wire {
		_, content, err := ygsync.ReadSyncMessage(message.message)
		if err != nil || !bytes.Equal(content, answer[i]) {
			t.Fatalf("frame %d of the answer the browser read is not the socket's frame %d after the start message (%v)", i+1, i+1, err)
		}
	}
	starts := 0
	for _, message := range messages {
		if message.tag == hocuspocusStatelessType && message.stateless == contracts.DocumentAnswerStartMessage {
			starts++
		}
	}
	if starts != 1 {
		t.Fatalf("the reconnect's socket read %d answer start messages, and the browser sent one SyncStep1", starts)
	}
}
