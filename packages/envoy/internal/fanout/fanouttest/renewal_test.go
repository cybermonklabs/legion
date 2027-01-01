package fanouttest

import (
	"bytes"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestRenewedListRowKeepsOwnFirstWritingAndWriter(t *testing.T) {
	const writer = "0123456789abcdef0123456789abcdef"
	const previous = "fedcba9876543210fedcba9876543210"
	const raw = `{"copy":"0","log_id":"log","list":{"log_seq":"9","write_id":"0123456789abcdef0123456789abcdef","first_seq":"3","stored_at":"123","log_id":"log","records_id":"records"},"previous_list":{"log_seq":"7","write_id":"fedcba9876543210fedcba9876543210","first_seq":"2","stored_at":"100","log_id":"log","records_id":"records"}}`
	row := &rowSession{}
	row.apply(rowChange{seq: 7, list: &native.FanoutListEntry{LogSeq: 7, FirstSeq: 2, WriteID: previous, StoredAt: 100, LogID: "log", RecordsID: "records"}})
	row.apply(rowChange{seq: 9, list: &native.FanoutListEntry{LogSeq: 9, FirstSeq: 3, WriteID: writer, StoredAt: 123, LogID: "log", RecordsID: "records"}})
	encoded, err := row.row.Encode()
	if err != nil || string(encoded) != raw {
		t.Fatalf("renewal row lost own number, first-writing number or writer id: %s, %v", encoded, err)
	}
	decoded, err := native.DecodeFanoutRow(encoded)
	if err != nil || decoded.List.LogSeq != 9 || decoded.List.FirstSeq != 3 || decoded.List.WriteID != writer || decoded.PreviousList.LogSeq != 7 || decoded.PreviousList.FirstSeq != 2 || decoded.PreviousList.WriteID != previous {
		t.Fatalf("renewal row fields changed on read: %+v, %v", decoded, err)
	}
	for _, field := range []string{`,"first_seq":"3"`, `,"write_id":"0123456789abcdef0123456789abcdef"`} {
		bad := bytes.Replace(encoded, []byte(field), nil, 1)
		if _, err := native.DecodeFanoutRow(bad); err == nil {
			t.Fatalf("renewal row accepted absent %s", field)
		}
	}
}
