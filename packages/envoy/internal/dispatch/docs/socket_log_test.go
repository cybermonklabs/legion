package docs

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const hocuspocusAuth = 2

func capablePage(count string) url.Values {
	query := earlierPage(count)
	query.Set(contracts.WebCapabilitiesParam, contracts.WebCapabilityDocumentDelete)
	return query
}

func earlierPage(count string) url.Values {
	return deleteCheckPage(pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(), count)
}

func currentDeleteCheckPage(count string) url.Values {
	return deleteCheckPage(pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(), count)
}

func capableDeleteCheckPage(count string) url.Values {
	query := currentDeleteCheckPage(count)
	query.Set(contracts.WebCapabilitiesParam, contracts.WebCapabilityDocumentDelete)
	return query
}

func deleteCheckPage(version, creatable int, count string) url.Values {
	query := page(version, creatable)
	if count != "" {
		query.Set(deleteCountParameter, count)
	}
	return query
}

func requireEarlierPageRefused(t *testing.T, serverURL, artifactID string, query url.Values, when string) {
	t.Helper()
	connection, response, err := dialPage(t, serverURL, artifactID, query)
	if connection != nil {
		_ = connection.Close()
		t.Fatalf("an earlier page's socket %s (%s) was upgraded, want the upgrade is refused with 409 EARLIER_PAGE_REFUSED", when, query.Encode())
	}
	if err == nil || response == nil {
		t.Fatalf("an earlier page's socket %s (%s): response=%#v err=%v, want the upgrade is refused with 409", when, query.Encode(), response, err)
	}
	body, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if readErr != nil || response.StatusCode != http.StatusConflict || !strings.HasPrefix(string(body), "EARLIER_PAGE_REFUSED:") {
		t.Fatalf("an earlier page's socket %s (%s): HTTP %d body=%q err=%v, want the upgrade is refused with 409 EARLIER_PAGE_REFUSED", when, query.Encode(), response.StatusCode, body, readErr)
	}
	t.Logf("an earlier page's socket %s (%s): HTTP 409 EARLIER_PAGE_REFUSED, no upgraded socket", when, query.Encode())
}

type loggedFrame struct {
	kind   string
	update []byte
}

type socketLog struct {
	frames    []loggedFrame
	closeCode int
}

func (l socketLog) kinds() []string {
	kinds := make([]string, 0, len(l.frames))
	for _, frame := range l.frames {
		kinds = append(kinds, frame.kind)
	}
	return kinds
}

func readSocketLog(t *testing.T, connection *gws.Conn) socketLog {
	t.Helper()
	_ = connection.SetReadDeadline(socketDeadline(t))
	var log socketLog
	for {
		_, message, err := connection.ReadMessage()
		if err == nil {
			log.frames = append(log.frames, logFrame(message))
			continue
		}
		if timeout := net.Error(nil); errors.As(err, &timeout) && timeout.Timeout() {
			t.Fatalf("the server never ended the socket (read %v): %v", log.kinds(), err)
		}
		var closed *gws.CloseError
		if errors.As(err, &closed) {
			log.closeCode = closed.Code
		}
		return log
	}
}

func logFrame(message []byte) loggedFrame {
	decoder := encoding.NewDecoder(message)
	if _, err := decoder.ReadVarString(); err != nil {
		return loggedFrame{kind: "unreadable"}
	}
	tag, err := decoder.ReadVarUint()
	if err != nil {
		return loggedFrame{kind: "unreadable"}
	}
	switch tag {
	case hocuspocusSync:
		subtype, _ := decoder.ReadVarUint()
		switch subtype {
		case ygsync.MsgSyncStep1:
			return loggedFrame{kind: "SyncStep1"}
		case ygsync.MsgSyncStep2, ygsync.MsgUpdate:
			update, _ := decoder.ReadVarBytes()
			kind := "SyncStep2"
			if subtype == ygsync.MsgUpdate {
				kind = "Update"
			}
			return loggedFrame{kind: kind, update: update}
		}
		return loggedFrame{kind: fmt.Sprintf("sync %d", subtype)}
	case hocuspocusAwareness:
		return loggedFrame{kind: "Awareness"}
	case hocuspocusAuth:
		return loggedFrame{kind: "Authenticated"}
	case hocuspocusSyncStatus:
		flag, _ := decoder.ReadVarUint()
		return loggedFrame{kind: fmt.Sprintf("SyncStatus %d", flag)}
	}
	return loggedFrame{kind: fmt.Sprintf("type %d", tag)}
}
