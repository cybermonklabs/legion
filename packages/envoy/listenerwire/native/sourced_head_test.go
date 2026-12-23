//go:build natslive

package native_test

import (
	"bytes"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/listenerwire/native/subjectspec"
)

// storedMessage is a stream's stored message as $JS.API.STREAM.MSG.GET answers it, its header block
// and body as the server stores them.
type storedMessage struct {
	Message *struct {
		Subject string `json:"subject"`
		Header  []byte `json:"hdrs"`
		Data    []byte `json:"data"`
	} `json:"message"`
	Error *struct {
		Code        int    `json:"code"`
		Description string `json:"description"`
	} `json:"error"`
}

// ENVOY_NOTIFICATIONS's exported source limit admits the largest sourced head. The limit,
// 87,197 bytes, is the figure the contracts' spec states in R5: a head of 82,589 bytes under a
// 4,608-byte header block, sized with a subject token of 4,032 bytes, so it stays an upper bound as
// the native session-id bound falls. By size: the shared case's head under its header block fits it,
// and the head subject, as long as the head key's subject and at most SubjectMaxBytes, counts
// toward no size. On a NATS server: a stream whose max_msg_size is the limit sources
// KV_envoy_context_records through the head source's two filters and two transforms, and an
// 82,589-byte value written to the head key of a session id at NativeSessionIDMaxBytes is stored on
// its head subject with its Nats-Stream-Source header, whose header block is at most 4,608 bytes
// and which with the body fits the limit. At the bound of 1,905 bytes that head is a 1,998-byte
// subject, a 2,226-byte header block and the 82,589-byte body: 84,815 of the 87,197 bytes. The
// value is opaque bytes: its encoding is the catch-up service's, and only its size is read here.
// The slot key and the read-fence key of that session id are written before the head key, and once
// the head is stored the stream holds the head alone: the source takes its KV stream in order, and
// the head source's filters take neither key.
func TestTheLargestSourcedHeadFitsTheSourceLimit(t *testing.T) {
	vectors := readContextRecordVectors(t)
	limit := vectors.SourceLimit
	if native.NotificationsSourceLimitMinBytes != limit.SourceLimitMinBytes || native.NotificationsSourceLimitMinBytes < limit.SourcedHeadBytes+limit.HeaderBlockBytes || native.NotificationsSourceLimitMinBytes < 87197 {
		t.Fatalf("NotificationsSourceLimitMinBytes = %d, want the shared %d, at least a %d-byte head under a %d-byte header block, 87197",
			native.NotificationsSourceLimitMinBytes, limit.SourceLimitMinBytes, limit.SourcedHeadBytes, limit.HeaderBlockBytes)
	}
	headSubject, err := native.ContextSubject(longestSessionID, contextOfVectors)
	require.NoError(t, err)
	headKey, err := native.ContextHeadKey(longestSessionID, contextOfVectors)
	require.NoError(t, err)
	headKeySubject, err := native.ContextHeadKeySubject(longestSessionID, contextOfVectors)
	require.NoError(t, err)
	if len(headSubject) != len(headKeySubject) || len(headSubject) > limit.SubjectBytes || limit.SubjectBytes > native.SubjectMaxBytes {
		t.Fatalf("the head subject at the native bound is %d bytes, its key's %d; want equal and at most %d", len(headSubject), len(headKeySubject), limit.SubjectBytes)
	}

	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	testnats.CreateKeyValueOn(t, conn, &natsgo.KeyValueConfig{Bucket: subjectspec.ContextRecordsBucket})
	const notifications = "ENVOY_NOTIFICATIONS"
	testnats.CreateStreamOn(t, conn, natsgo.StreamConfig{
		Name:       notifications,
		MaxMsgSize: native.NotificationsSourceLimitMinBytes,
		Sources: []*natsgo.StreamSource{{
			Name: "KV_" + subjectspec.ContextRecordsBucket,
			SubjectTransforms: []natsgo.SubjectTransformConfig{
				{Source: "$KV." + subjectspec.ContextRecordsBucket + "." + native.ContextHeadKeyToken + ".*.*", Destination: subjectspec.ContextPrefix + "{{wildcard(1)}}.{{wildcard(2)}}"},
				{Source: native.ContextSyncKeySubject, Destination: subjectspec.ContextSyncSubject},
			},
		}},
	})
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	require.NoError(t, err)
	ctx := testnats.Context(t)
	kv, err := js.KeyValue(ctx, subjectspec.ContextRecordsBucket)
	require.NoError(t, err)
	slotKey, err := native.ContextSlotKey(longestSessionID)
	require.NoError(t, err)
	readFenceKey, err := native.ContextReadFenceKey(longestSessionID)
	require.NoError(t, err)
	_, err = kv.Put(ctx, slotKey, []byte("slot"))
	require.NoError(t, err)
	_, err = kv.Put(ctx, readFenceKey, nil)
	require.NoError(t, err)
	head := bytes.Repeat([]byte("h"), limit.SourcedHeadBytes)
	revision, err := kv.Put(ctx, headKey, head)
	require.NoError(t, err)

	request, err := json.Marshal(map[string]string{"last_by_subj": headSubject})
	require.NoError(t, err)
	var stored storedMessage
	for {
		answer, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.MSG.GET."+notifications, request)
		require.NoError(t, err, "the read of the sourced head")
		stored = storedMessage{}
		require.NoError(t, json.Unmarshal(answer.Data, &stored))
		if stored.Message != nil {
			break
		}
		if stored.Error == nil || stored.Error.Code != 404 {
			t.Fatalf("the read of the sourced head answered %s", answer.Data)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("the source stored no message on the %d-byte head subject before the test's deadline", len(headSubject))
		case <-time.After(20 * time.Millisecond):
		}
	}
	message := stored.Message
	require.Equal(t, headSubject, message.Subject, "the sourced head's subject")
	require.True(t, bytes.Equal(head, message.Data), "the sourced head's body is the %d-byte value written, not %d bytes", len(head), len(message.Data))
	source := "Nats-Stream-Source: KV_" + subjectspec.ContextRecordsBucket + " " + strconv.FormatUint(revision, 10) + " "
	require.Contains(t, string(message.Header), source, "the sourced head's Nats-Stream-Source names the bucket's stream and the value's revision")
	require.Contains(t, string(message.Header), headKeySubject, "the sourced head's Nats-Stream-Source names its origin subject")
	if len(message.Header) > limit.HeaderBlockBytes || len(message.Header)+len(message.Data) > native.NotificationsSourceLimitMinBytes {
		t.Fatalf("the sourced head's header block is %d bytes and its body %d: want the block at most %d and both at most NotificationsSourceLimitMinBytes %d",
			len(message.Header), len(message.Data), limit.HeaderBlockBytes, native.NotificationsSourceLimitMinBytes)
	}
	stream, err := js.Stream(ctx, notifications)
	require.NoError(t, err)
	info, err := stream.Info(ctx)
	require.NoError(t, err)
	if info.State.Msgs != 1 {
		t.Fatalf("once the head is stored the stream holds %d messages, want the head alone: the head source took the slot key or the read-fence key of the %d-byte session id", info.State.Msgs, len(longestSessionID))
	}
	t.Logf("the sourced head at the native bound: a %d-byte subject, a %d-byte header block and a %d-byte body, %d of %d bytes", len(message.Subject), len(message.Header), len(message.Data), len(message.Header)+len(message.Data), native.NotificationsSourceLimitMinBytes)
}
