package topology

import (
	"strconv"
	"strings"
	"time"
)

// The writer holds of 72 hours, the time a stream keeps a hold's barriers (spec R1, R7).
const (
	// RaisingHolds is R1's n_r, the holds that may raise a stream's byte limit.
	RaisingHolds = 3
	// ScheduledHolds are the backup schedule's, one every 30 minutes.
	ScheduledHolds = 72 * 2
	// BarriersPerHold is the most barrier messages a stream keeps of one hold.
	BarriersPerHold = 2
)

const holdIDBytes = 22

// StreamBarrier is the message a writer hold publishes on Subject, which Stream captures, with the
// hold's id as its data.
type StreamBarrier struct {
	Stream  string
	Subject string
	Header  []string
}

var (
	notificationsHoldBarrier = StreamBarrier{Stream: Stream, Subject: notificationsBarrier}
	mailboxHoldBarrier       = StreamBarrier{
		Stream: MailboxStream, Subject: "notifications.envoy.mailbox.hold.barrier",
		Header: []string{"Nats-TTL: " + (72 * time.Hour).String()},
	}
)

// StreamBarriers are the barriers of every stream whose row counts them.
func StreamBarriers() []StreamBarrier {
	return []StreamBarrier{notificationsHoldBarrier, mailboxHoldBarrier}
}

// RecordBytes is what one barrier takes in the stream's file store.
func (b StreamBarrier) RecordBytes() int {
	header := 0
	if len(b.Header) > 0 {
		header = len("NATS/1.0\r\n") + len("\r\n")
		for _, line := range b.Header {
			header += len(line) + len("\r\n")
		}
	}
	return StoredRecordBytes(len(b.Subject), header, holdIDBytes)
}

func (b StreamBarrier) term() Term {
	header := ""
	if len(b.Header) > 0 {
		header = ", with the header " + strings.Join(b.Header, ", ")
	}
	return Term{
		What: "the hold barriers " + b.Subject,
		Size: Number{
			Value:  strconv.Itoa(b.RecordBytes()),
			Source: "the writer hold's barrier on " + b.Stream + " (dispatch://INFRA-7052/spec, \"What each decision rests on\", the floor rule; internal/holdrecord Barrier): a put on " + b.Subject + " of the 22-character nuid hold id" + header + ", in nats-server 2.15.3's file store record (StoredRecordBytes)",
		},
		Count: &Number{
			Value:  strconv.Itoa(BarriersPerHold * (ScheduledHolds + RaisingHolds)),
			Source: "dispatch://INFRA-7052/spec#b-storage-bytes (R1): the stream keeps at most two barrier messages of each hold for 72 hours, two for each hold the schedule and R7 can run in 72 hours: the backup every 30 minutes (R7), 144, and the n_r = 3 raising holds in 72 hours that R1's file-store headroom counts (INFRA-7055 v50 review, item 3)",
		},
	}
}
