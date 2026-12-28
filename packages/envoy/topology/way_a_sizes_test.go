package topology

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

var (
	wayANumber = uint64(math.MaxUint64)
	wayAStream = strings.Repeat("s", native.StreamIDMaxBytes)
	wayATime   = "9999-12-31T23:59:59.999999999Z"
	wayADigest = strings.Repeat("f", 64)
)

type wayARowV90 struct {
	Newest uint64 `json:"newest"`
	Time   string `json:"time"`
	From   uint64 `json:"from"`
}

type wayARowV101 struct {
	Newest uint64 `json:"newest"`
	Time   string `json:"time"`
	From   uint64 `json:"from"`
	Log    string `json:"log"`
	Change uint64 `json:"change"`
}

type wayASliceV90 struct {
	Place     uint64 `json:"place"`
	PlaceTime string `json:"place_time"`
	Mailbox   string `json:"mailbox"`
	Right     uint64 `json:"right"`
	M         uint64 `json:"m"`
	MTime     string `json:"m_time"`
}

type wayASliceV101 struct {
	Place     uint64 `json:"place"`
	PlaceTime string `json:"place_time"`
	Mailbox   string `json:"mailbox"`
	Right     uint64 `json:"right"`
	M         uint64 `json:"m"`
	MTime     string `json:"m_time"`
	Log       string `json:"log"`
}

type wayANoteV96 struct {
	Store   string `json:"store"`
	Number  uint64 `json:"number"`
	Message uint64 `json:"message"`
}

type wayANoteV101 struct {
	Store  string `json:"store"`
	Bucket string `json:"bucket"`
	Number uint64 `json:"number"`
	ID     string `json:"id"`
	Time   string `json:"time"`
	Log    string `json:"log"`
}

func wayAQuoted(bytes int) int { return bytes + 2 }

func wayAMember(name string, valueBytes int) int { return wayAQuoted(len(name)) + 1 + valueBytes }

func wayAObject(members ...int) int {
	sum := 2 + len(members) - 1
	for _, bytes := range members {
		sum += bytes
	}
	return sum
}

func wayAHeaderLine(name string, valueBytes int) int {
	return len(name) + len(": ") + valueBytes + len("\r\n")
}

func TestWayARecordsAtTheirLargest(t *testing.T) {
	number := len(strconv.FormatUint(wayANumber, 10))
	stream := wayAQuoted(native.StreamIDMaxBytes)
	stamp := wayAQuoted(len(wayATime))
	digest := wayAQuoted(len(wayADigest))
	records := []struct {
		name             string
		old, new         any
		wantOld, wantNew int
		inputs           string
	}{
		{
			name:    "the session's row in envoy_fanout",
			old:     wayARowV90{Newest: wayANumber, Time: wayATime, From: wayANumber},
			new:     wayARowV101{Newest: wayANumber, Time: wayATime, From: wayANumber, Log: wayAStream, Change: wayANumber},
			wantOld: wayAObject(wayAMember("newest", number), wayAMember("time", stamp), wayAMember("from", number)),
			wantNew: wayAObject(wayAMember("newest", number), wayAMember("time", stamp), wayAMember("from", number),
				wayAMember("log", stream), wayAMember("change", number)),
			inputs: "each number a uint64's 20 digits, the time 9999-12-31T23:59:59.999999999Z, the log's identity StreamIDMaxBytes",
		},
		{
			name: "the slice's record",
			old:  wayASliceV90{Place: wayANumber, PlaceTime: wayATime, Mailbox: wayAStream, Right: wayANumber, M: wayANumber, MTime: wayATime},
			new:  wayASliceV101{Place: wayANumber, PlaceTime: wayATime, Mailbox: wayAStream, Right: wayANumber, M: wayANumber, MTime: wayATime, Log: wayAStream},
			wantOld: wayAObject(wayAMember("place", number), wayAMember("place_time", stamp), wayAMember("mailbox", stream),
				wayAMember("right", number), wayAMember("m", number), wayAMember("m_time", stamp)),
			wantNew: wayAObject(wayAMember("place", number), wayAMember("place_time", stamp), wayAMember("mailbox", stream),
				wayAMember("right", number), wayAMember("m", number), wayAMember("m_time", stamp), wayAMember("log", stream)),
			inputs: "each number a uint64's 20 digits, each time 9999-12-31T23:59:59.999999999Z, each identity StreamIDMaxBytes",
		},
		{
			name:    "the note of a sign",
			old:     wayANoteV96{Store: wayAStream, Number: wayANumber, Message: wayANumber},
			new:     wayANoteV101{Store: wayAStream, Bucket: wayAStream, Number: wayANumber, ID: wayADigest, Time: wayATime, Log: wayAStream},
			wantOld: wayAObject(wayAMember("store", stream), wayAMember("number", number), wayAMember("message", number)),
			wantNew: wayAObject(wayAMember("store", stream), wayAMember("bucket", stream), wayAMember("number", number),
				wayAMember("id", digest), wayAMember("time", stamp), wayAMember("log", stream)),
			inputs: "each identity StreamIDMaxBytes, each number a uint64's 20 digits, the id a digest's 64 hex digits, the time 9999-12-31T23:59:59.999999999Z",
		},
	}
	for _, record := range records {
		oldBytes, newBytes := wayAEncoded(t, record.old), wayAEncoded(t, record.new)
		if oldBytes != record.wantOld || newBytes != record.wantNew {
			t.Errorf("%s: encodes to %d and %d bytes at its largest, want %d and %d from its members", record.name, oldBytes, newBytes, record.wantOld, record.wantNew)
		}
		t.Logf("%s: %d bytes before, %d after, +%d (%s)", record.name, oldBytes, newBytes, newBytes-oldBytes, record.inputs)
	}

	change := fmt.Sprintf("Envoy-Change: %d\r\n", wayANumber)
	if len(change) != wayAHeaderLine("Envoy-Change", number) {
		t.Errorf("the copy's change line is %d bytes, want %d", len(change), wayAHeaderLine("Envoy-Change", number))
	}
	t.Logf("each copy in ENVOY_MAILBOXES: +%d bytes of header block, the line %q at a uint64's 20 digits; today's copy header base, native.FanoutCopyHeaderBaseBytes, %d bytes, would be %d",
		len(change), change, native.FanoutCopyHeaderBaseBytes, native.FanoutCopyHeaderBaseBytes+len(change))

	ttlBefore, ttlAfter := "Nats-TTL: 72h\r\n", "Nats-TTL: 144h\r\n"
	t.Logf("the row's write: +%d byte of header block if it lives by a Nats-TTL line (%q for %q), none by the bucket's age", len(ttlAfter)-len(ttlBefore), ttlAfter, ttlBefore)
}

func wayAEncoded(t *testing.T, record any) int {
	t.Helper()
	raw, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("encode %T: %v", record, err)
	}
	return len(raw)
}
