//go:build testhooks

package docs

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"maps"
	"math"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func rowWait(t *testing.T) time.Duration {
	t.Helper()
	deadline := rowDeadline(t)
	if deadline.IsZero() {
		return math.MaxInt64
	}
	return time.Until(deadline)
}

func probeWritable(t *testing.T, connection *gws.Conn, artifactID string) bool {
	t.Helper()
	sendProbe(t, connection, artifactID)
	flag, err := readUntil(t, connection, 8).ReadVarUint()
	if err != nil {
		t.Fatalf("read the SyncStatus: %v", err)
	}
	return flag == 1
}

func admission(t *testing.T, service *Service, serverURL, artifactID string, query url.Values, token string) (socket, authenticated bool) {
	t.Helper()
	before := schemaSockets(service)
	connection := mustDialPage(t, serverURL, artifactID, query)
	socket = probeWritable(t, connection, artifactID)
	authenticated = tokenWritable(t, connection, artifactID, token)
	_ = connection.Close()
	testwait.Until(t, "the service to drop the socket it closed", func() (string, bool) {
		var opened int
		for held := range schemaSockets(service) {
			if _, earlier := before[held]; !earlier {
				opened++
			}
		}
		return fmt.Sprintf("the service still holds %d socket(s) the admission opened", opened), opened == 0
	})
	return socket, authenticated
}

func schemaSockets(service *Service) map[*schemaAdmission]struct{} {
	service.schemaAdmissions.mu.Lock()
	defer service.schemaAdmissions.mu.Unlock()
	return maps.Clone(service.schemaAdmissions.sockets)
}

func paragraphMarkdown(paragraphs int) string {
	var markdown strings.Builder
	markdown.WriteString("# First\n")
	for paragraph := range paragraphs {
		fmt.Fprintf(&markdown, "\nParagraph %d: %s\n", paragraph, strings.Repeat("document ", 16))
	}
	return markdown.String()
}

const syncMessageBytesPerParagraph = 257

func sizedMarkdown(size int) string {
	return paragraphMarkdown(max(size/syncMessageBytesPerParagraph, 1))
}

const inFlightPageReceiveBuffer = 128 << 10

func inFlightDocumentSize(sendGrant, receiveGrant int) int {
	return sendGrant + receiveGrant + 4*stateFrameBytes
}

type documentStall struct {
	write int
	since time.Time
	took  time.Duration
}

func waitForAStalledDocumentWrite(t *testing.T, socket *serverSocket, dialed time.Time) documentStall {
	t.Helper()
	var stall documentStall
	testwait.Until(t, "the server's writer to stall inside the document it owes the page, which this test needs in flight when the revoke arrives", func() (string, bool) {
		writes, _ := socket.record()
		last := len(writes) - 1
		if last < 0 || !writes[last].returnedAt.IsZero() {
			return fmt.Sprintf("%d writes, all of them returned", len(writes)), false
		}
		if trace, stalled := goroutinetest.WaitsIn(writes[last].writer, "IO wait", "docs.(*serverSocket).Write"); !stalled {
			return fmt.Sprintf("%d writes, the last of them not stalled: %s", len(writes), trace), false
		}
		read, err := readServerStream(streamOf(writes))
		stall = documentStall{write: last, since: writes[last].startedAt, took: time.Since(dialed)}
		reading := fmt.Sprintf("%d writes, %d whole frames of the document, its SyncStep2 among them=%t, reading the stream gave %v", len(writes), read.documentFrames, read.answered, err)
		if err != nil || read.documentFrames == 0 || read.answered {
			return reading, false
		}
		return reading, socket.holdReturn(t, last)
	})
	return stall
}

func waitForTheRevokedCloseToQueue(t *testing.T, socket *serverSocket, inFlight int) {
	t.Helper()
	testwait.Until(t, "ygo's close of the revoked page to wait for the write in flight", func() (string, bool) {
		if writes, closedAt := socket.record(); !closedAt.IsZero() || len(writes) > inFlight+1 {
			t.Fatalf("with write %d still in flight, the server made %d writes to the revoked page's socket and closed it at %v, want neither a later write nor a close", inFlight+1, len(writes), closedAt)
		}
		var closing string
		for _, trace := range goroutinetest.Traces() {
			if strings.Contains(trace, "websocket.(*peer).closeForCause(") {
				closing = trace
			}
		}
		header, frames, _ := strings.Cut(closing, "\n")
		return closing, strings.Contains(header, " [select") && strings.HasPrefix(frames, "github.com/gorilla/websocket.(*Conn).WriteControl(")
	})
}

func requireTheRevokedCloseWaitedUntil(t *testing.T, writes []socketWrite, end time.Time) {
	t.Helper()
	for _, write := range writes {
		if code, ok := closeFrameCode(write.asked); ok && code == contracts.DocumentAdmissionRevokedCloseCode {
			if write.deadline.Before(end) {
				t.Fatalf("the admission-revoked close would have waited for the write in flight until %v, want at least until %v", write.deadline, end)
			}
			return
		}
	}
	t.Fatalf("none of the server's %d writes to the revoked page's socket is the admission-revoked close frame", len(writes))
}

const ygoCloseFrameTimeout = time.Second

const ygoCloseHandshakeTimeout = 5 * time.Second

const revokedPageMarker = "revokedpagetyped"

const spanningRevokeMarker = "spanningrevoke"

const pageFrameBytes = 4096

func spanningParagraph() string {
	return spanningRevokeMarker + strings.Repeat(" spanning", 2*pageFrameBytes/len(" spanning"))
}

func waitForTheDocumentOnTheWire(t *testing.T, socket *serverSocket, dialed time.Time) time.Duration {
	t.Helper()
	var took time.Duration
	testwait.Until(t, "the server to finish writing the slow page the document", func() (string, bool) {
		writes, _ := socket.record()
		read, err := readServerStream(streamOf(writes))
		took = time.Since(dialed)
		return fmt.Sprintf("%d writes, %d whole frames of the document carrying %d bytes, its closing SyncStep2 among them=%t, %d whole frames after it, reading the stream gave %v",
			len(writes), read.documentFrames, read.documentBytes, read.answered, read.framesAfter, err), err == nil && read.answered && read.framesAfter > 0
	})
	return took
}

func waitForTheRevokedClose(t *testing.T, socket *serverSocket, revokedAt time.Time) {
	t.Helper()
	testwait.Until(t, "the server to write the admission-revoked close frame to the revoked page (its writes)", func() (int, bool) {
		writes, _ := socket.record()
		return len(writes), slices.ContainsFunc(writes, func(write socketWrite) bool {
			if len(write.bytes) == 0 {
				return false
			}
			code, ok := closeFrameCode(write.bytes)
			return ok && !write.startedAt.Before(revokedAt) && code == contracts.DocumentAdmissionRevokedCloseCode
		})
	})
}

func waitForTheServerToReadThePage(t *testing.T, server *serverSocket, page *pageSocket) {
	t.Helper()
	testwait.Until(t, "the server to read every byte the slow page wrote to its socket", func() (string, bool) {
		read, written := server.read.Load(), page.written.Load()
		return fmt.Sprintf("read %d of %d bytes", read, written), read >= written
	})
}

func historyCarries(history []historyRow, text string) bool {
	return slices.ContainsFunc(history, func(row historyRow) bool { return bytes.Contains(row.update, []byte(text)) })
}

func requireTheRevokesCloseFrame(t *testing.T, writes []socketWrite, revokedAt, closedAt time.Time) {
	t.Helper()
	if !revokesCloseBeganBeforeTheEnd(writes, revokedAt, closedAt) {
		t.Fatalf("the revoked page's socket ended with no write of the admission-revoked close frame begun after the revoke and before the server closed the socket, among the server's %d writes to it: it ended for another reason than the revoke", len(writes))
	}
}

func revokesCloseBeganBeforeTheEnd(writes []socketWrite, revokedAt, closedAt time.Time) bool {
	for _, write := range writes {
		code, isClose := closeFrameCode(write.asked)
		if isClose && code == contracts.DocumentAdmissionRevokedCloseCode &&
			write.startedAt.After(revokedAt) && write.startedAt.Before(closedAt) {
			return true
		}
	}
	return false
}

func requireRevokedSocketEnded(t *testing.T, admissions *schemaAdmissions, admission *schemaAdmission) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the revoked page's socket to end on the server: the revoke cancels its request context, on which ygo waits at most %v for the close frame to go out and then at most %v for the page's close in reply", ygoCloseFrameTimeout, ygoCloseHandshakeTimeout), func() (bool, bool) {
		admissions.mu.Lock()
		defer admissions.mu.Unlock()
		_, open := admissions.sockets[admission]
		return open, !open
	})
}

func requireNothingAfterTheRevoke(t *testing.T, writes []socketWrite, stream []byte, framesBefore int) {
	t.Helper()
	for i, write := range writes {
		if write.afterClose && len(write.bytes) > 0 {
			t.Fatalf("write %d of %d to the revoked page's socket carried %d bytes, having begun once the server had closed that socket",
				i+1, len(writes), len(write.bytes))
		}
	}
	head := bytes.Index(stream, []byte("\r\n\r\n"))
	if head < 0 {
		t.Fatalf("the %d bytes the server wrote to the revoked page hold no whole HTTP response head", len(stream))
	}
	closes := 0
	for i, rest := 0, stream[head+4:]; len(rest) > 0; i++ {
		frame, after, err := nextServerFrame(rest)
		if err != nil {
			t.Fatalf("frame %d of the revoked page's stream: %v", i+1, err)
		}
		if i >= framesBefore {
			switch {
			case frame.opcode == opcodeClose && len(frame.payload) >= 2:
				if code := int(binary.BigEndian.Uint16(frame.payload)); code != contracts.DocumentAdmissionRevokedCloseCode {
					t.Fatalf("frame %d of the revoked page's stream, after the revoke, closes with code %d, want the admission-revoked %d, which the provider reconnects on",
						i+1, code, contracts.DocumentAdmissionRevokedCloseCode)
				}
				if closes++; closes > 1 {
					t.Fatalf("the server wrote %d close frames to the revoked page's socket after the revoke, want at most one", closes)
				}
			default:
				t.Fatalf("frame %d of the revoked page's stream came after the revoke (its connection had let out %d frames when the revoke came) and is a frame of opcode %#x carrying %d bytes, not the admission-revoked close: the revoke must end that socket before the room's next update reaches it",
					i+1, framesBefore, frame.opcode, frame.length)
			}
		}
		rest = after
	}
}

const slowPageReceiveBuffer = 4096

const slowPageLeastDocument = 96 << 10

func slowPageDocumentSize(t *testing.T, grant int) int {
	t.Helper()
	size := max(grant/4, slowPageLeastDocument)
	if 2*size > grant {
		t.Fatalf("the kernel granted a send buffer of %d bytes, too small for a document of %d bytes - the least this test needs, past the 64 KB a page's buffers cannot take - with as much again free for the edit after the revoke",
			grant, size)
	}
	return size
}
