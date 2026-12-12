package docs

import (
	"fmt"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"
)

// The messages a page's provider sends a room, and the documents the socket tests size, which the
// tests of both builds share: none of them names a test hook, so this file carries no build tag.

// rowDeadline is the deadline every wait of these rows takes: the test binary's, less
// roomWaitMargin for the failed row's cleanups (settlement_credit_test.go). A binary run with no
// deadline (-timeout 0) gives the zero time, which puts no deadline on a socket's reads.
func rowDeadline(t *testing.T) time.Time {
	t.Helper()
	deadline, bounded := t.Deadline()
	if !bounded {
		return time.Time{}
	}
	return deadline.Add(-roomWaitMargin)
}

// readUntil reads the room's messages, until rowDeadline, until it sends one of kind
// (Hocuspocus's message type), and returns the rest of that message.
func readUntil(t *testing.T, connection *gws.Conn, kind uint64) *encoding.Decoder {
	t.Helper()
	_ = connection.SetReadDeadline(rowDeadline(t))
	defer func() { _ = connection.SetReadDeadline(time.Time{}) }()
	for {
		_, message, err := connection.ReadMessage()
		if err != nil {
			t.Fatalf("read the room's messages for one of type %d: %v", kind, err)
		}
		decoder := encoding.NewDecoder(message)
		if _, err := decoder.ReadVarString(); err != nil {
			t.Fatalf("read the Hocuspocus document name: %v", err)
		}
		got, err := decoder.ReadVarUint()
		if err != nil {
			t.Fatalf("read the Hocuspocus message type: %v", err)
		}
		if got == kind {
			return decoder
		}
	}
}

// sendToken sends token in a Hocuspocus authentication message, as the provider does once its
// socket opens.
func sendToken(t *testing.T, connection *gws.Conn, artifactID, token string) {
	t.Helper()
	frame := encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarString(artifactID)
		encoder.WriteVarUint(2) // Hocuspocus authentication message.
		encoder.WriteVarUint(0) // Token authentication payload.
		encoder.WriteVarString(token)
	})
	if err := connection.WriteMessage(gws.BinaryMessage, frame); err != nil {
		t.Fatalf("send the token: %v", err)
	}
}

// sendSyncStep1 asks the room for its whole document, the sync step 1 a provider sends as its
// socket opens.
func sendSyncStep1(t *testing.T, connection *gws.Conn, artifactID string) {
	t.Helper()
	if err := connection.WriteMessage(gws.BinaryMessage, hocuspocusSyncMessage(artifactID, ygsync.EncodeSyncStep1(crdt.New()))); err != nil {
		t.Fatalf("ask the room for the document: %v", err)
	}
}

// hocuspocusSyncMessage is the Hocuspocus sync message carrying syncMessage for artifactID's
// document: the document's name, the Hocuspocus sync type, then syncMessage, as a page's provider
// sends it.
func hocuspocusSyncMessage(artifactID string, syncMessage []byte) []byte {
	frame := encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarString(artifactID)
		encoder.WriteVarUint(hocuspocusSync)
	})
	return append(frame, syncMessage...)
}

// paragraphMarkdown is a document of paragraphs paragraphs, each of 161 characters whose every
// word is "document ", the word an edit replaces to tell its own text from the seed's.
func paragraphMarkdown(paragraphs int) string {
	var markdown strings.Builder
	markdown.WriteString("# First\n")
	for paragraph := range paragraphs {
		fmt.Fprintf(&markdown, "\nParagraph %d: %s\n", paragraph, strings.Repeat("document ", 16))
	}
	return markdown.String()
}

// syncMessageBytesPerParagraph is how many bytes one of paragraphMarkdown's paragraphs adds to
// what a room sends a page that asks for the whole document: its 161 characters and the block the
// document's tree holds them in. Measured at 257 on documents of 200 to 1,600 paragraphs, whose
// sync messages ran from 51 KB to 407 KB, before ygo cut that answer into frames of at most 64 KiB
// (stateFrameBytes), which adds a few bytes of header a frame. It is used only to size a
// document to a socket's buffers; the tests that size one log what the server really wrote, so a
// build that encodes a paragraph differently shows it there.
const syncMessageBytesPerParagraph = 257

// sizedMarkdown is a document the room's answer to a page's sync step 1 carries in about size
// bytes.
func sizedMarkdown(size int) string {
	return paragraphMarkdown(max(size/syncMessageBytesPerParagraph, 1))
}
