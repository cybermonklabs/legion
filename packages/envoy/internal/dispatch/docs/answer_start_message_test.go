package docs

import (
	"bytes"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

// answersSyncStep1 is whether frame carries the room's state in answer to a SyncStep1: a sync
// Update or the SyncStep2 that ends the answer.
func answersSyncStep1(frame roomFrame) bool {
	return frame.tag == hocuspocusSync && (frame.sync == ygsync.MsgUpdate || frame.sync == ygsync.MsgSyncStep2)
}

// writtenMessages reads the whole binary messages of stream, the bytes a server wrote to one
// socket (streamOf), after its HTTP response head, up to the first frame the stream holds only
// part of.
func writtenMessages(stream []byte) ([]roomFrame, error) {
	head := bytes.Index(stream, []byte("\r\n\r\n"))
	if head < 0 {
		return nil, nil
	}
	var messages []roomFrame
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
		messages = append(messages, decoded)
	}
	return messages, nil
}

// reconnectAnswer runs a browser that reads the document, leaves, and reconnects with the copy it
// kept after bob writes, and answers the whole messages the server wrote to the reconnect's socket,
// up to the answer's SyncStep2, and the answer the browser read (docspeer's Answers). With marker
// false the room writes no answer-start message (Server.StateAnswerStateless unset).
func reconnectAnswer(t *testing.T, marker bool) (messages []roomFrame, answer [][]byte) {
	t.Helper()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	if !marker {
		service.srv.StateAnswerStateless = ""
	}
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
	answer = testwait.Receive(t, "the room's answer to the reconnect's SyncStep1", again.Answers)
	if rendered := peerMarkdown(again); !strings.Contains(rendered, away) {
		t.Fatalf("the reconnected browser's copy renders %q, want the text written while it was away", rendered)
	}

	server.accepted.mu.Lock()
	sockets := slices.Clone(server.accepted.accepted)
	server.accepted.mu.Unlock()
	if len(sockets) != 2 {
		t.Fatalf("the server accepted %d sockets, want the browser's two", len(sockets))
	}
	messages = testwait.Until(t, "the record of the reconnect's socket to hold the answer's SyncStep2", func() ([]roomFrame, bool) {
		writes, _ := sockets[1].record()
		messages, err := writtenMessages(streamOf(writes))
		if err != nil {
			t.Fatalf("read what the server wrote to the reconnect's socket: %v", err)
		}
		return messages, slices.ContainsFunc(messages, func(m roomFrame) bool { return m.tag == hocuspocusSync && m.sync == ygsync.MsgSyncStep2 })
	})
	return messages, answer
}

// markedAnswerFault answers why messages, what the server wrote to a reconnect's socket, are not
// one answer-start message followed by the answer's Updates and SyncStep2 with nothing between
// them, carrying answer, the frames the browser read; "" where they are, with the indexes of the
// start message and of the SyncStep2.
func markedAnswerFault(messages []roomFrame, answer [][]byte) (fault string, start, end int) {
	start = slices.IndexFunc(messages, func(m roomFrame) bool {
		return m.tag == hocuspocusStatelessType && m.stateless == contracts.DocumentAnswerStartMessage
	})
	if start < 0 {
		return fmt.Sprintf("the reconnect's socket read no stateless message %q before its answer: %+v", contracts.DocumentAnswerStartMessage, messages), 0, 0
	}
	if slices.ContainsFunc(messages[:start], answersSyncStep1) {
		return fmt.Sprintf("a frame of the answer came before the answer's start message: %+v", messages), 0, 0
	}
	end = start + 1
	for end < len(messages) && messages[end].tag == hocuspocusSync && messages[end].sync == ygsync.MsgUpdate {
		end++
	}
	if end == len(messages) || messages[end].tag != hocuspocusSync || messages[end].sync != ygsync.MsgSyncStep2 {
		return fmt.Sprintf("the answer's start message is not followed by Updates and then the SyncStep2: %+v", messages), 0, 0
	}
	wire := messages[start+1 : end+1]
	if len(wire) != len(answer) {
		return fmt.Sprintf("the browser read an answer of %d frames, and the socket carried %d after the start message", len(answer), len(wire)), 0, 0
	}
	for i, message := range wire {
		_, content, err := ygsync.ReadSyncMessage(message.message)
		if err != nil || !bytes.Equal(content, answer[i]) {
			return fmt.Sprintf("frame %d of the answer the browser read is not the socket's frame %d after the start message (%v)", i+1, i+1, err), 0, 0
		}
	}
	starts := 0
	for _, message := range messages {
		if message.tag == hocuspocusStatelessType && message.stateless == contracts.DocumentAnswerStartMessage {
			starts++
		}
	}
	if starts != 1 {
		return fmt.Sprintf("the reconnect's socket read %d answer start messages, and the browser sent one SyncStep1", starts), 0, 0
	}
	return "", start, end
}

// A browser that reconnects with the copy it kept asks the room for what the copy lacks, and the
// room heads its answer with contracts.DocumentAnswerStartMessage, in the same write as the
// answer's frames: on the socket, the message comes before every frame of the answer and right
// before its first, the answer's Updates and its SyncStep2 follow with nothing between them, and
// the one answer the browser read (docspeer's Answers) is those frames, in that order, which leave
// its copy holding what was written while it was away. A socket's write queue holds such an answer
// whose Updates fill the byte budget at the sync frame target (peerWriteQueueFrames), its frames
// beside the Updates counted off the socket.
func TestAReconnectingBrowserReadsTheAnswerStartMessageAndThenTheAnswer(t *testing.T) {
	t.Parallel()
	messages, answer := reconnectAnswer(t, true)
	fault, start, end := markedAnswerFault(messages, answer)
	if fault != "" {
		t.Fatal(fault)
	}
	besideUpdates := 0
	for _, message := range messages[start : end+1] {
		if message.tag != hocuspocusSync || message.sync != ygsync.MsgUpdate {
			besideUpdates++
		}
	}
	if want := peerWriteQueueBytes/syncFrameTargetBytes + besideUpdates; peerWriteQueueFrames < want {
		t.Errorf("a socket's write queue holds %d frames, and an answer whose Updates fill the %d-byte budget at the %d-byte target queues %d with the %d beside its Updates: the count closes that socket before the answer's last frame",
			peerWriteQueueFrames, peerWriteQueueBytes, syncFrameTargetBytes, want, besideUpdates)
	}
}

// A control of the row above: a room that writes no answer-start message sends the reconnect's
// socket no Stateless message, and the row's reading of the socket fails for that reason.
func TestARoomWithNoAnswerStartMessageFailsTheMarkedAnswerReading(t *testing.T) {
	t.Parallel()
	messages, answer := reconnectAnswer(t, false)
	if slices.ContainsFunc(messages, func(m roomFrame) bool { return m.tag == hocuspocusStatelessType }) {
		t.Fatalf("a room with no answer-start message sent the reconnect's socket a Stateless message: %+v", messages)
	}
	if fault, _, _ := markedAnswerFault(messages, answer); !strings.HasPrefix(fault, "the reconnect's socket read no stateless message") {
		t.Fatalf("the marked-answer reading of a room with no answer-start message answered %q, want that the socket read no stateless message", fault)
	}
}
