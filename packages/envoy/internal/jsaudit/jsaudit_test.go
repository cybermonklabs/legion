package jsaudit_test

import (
	"encoding/json"
	"fmt"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/jsaudit"
)

func audited(t *testing.T, subject string, response any) []byte {
	t.Helper()
	answer, err := json.Marshal(response)
	require.NoError(t, err)
	event, err := json.Marshal(natsserver.JSAPIAudit{
		TypedEvent: natsserver.TypedEvent{Type: natsserver.JSAPIAuditType, ID: "id-1"},
		Server:     "n1", Subject: subject, Request: `{"name":"IN_THE_REQUEST"}`, Response: string(answer),
	})
	require.NoError(t, err)
	return event
}

func TestAStreamWriteIsReadFromItsSubjectOrElseFromItsAnswer(t *testing.T) {
	t.Parallel()
	of := func(kind string) natsserver.ApiResponse { return natsserver.ApiResponse{Type: kind} }
	refused := func(kind string, code int, words string) natsserver.ApiResponse {
		return natsserver.ApiResponse{Type: kind, Error: &natsserver.ApiError{Code: code / 100, ErrCode: uint16(code), Description: words}}
	}
	config := func(name string) *natsserver.StreamInfo {
		return &natsserver.StreamInfo{Config: natsserver.StreamConfig{Name: name, Storage: natsserver.FileStorage}}
	}
	for _, row := range []struct {
		name, subject string
		response      any
		want          jsaudit.StreamWrite
	}{
		{"a create that succeeds", "$JS.API.STREAM.CREATE.ONE", natsserver.JSApiStreamCreateResponse{ApiResponse: of(natsserver.JSApiStreamCreateResponseType), StreamInfo: config("ONE")},
			jsaudit.StreamWrite{Verb: jsaudit.Create, Stream: "ONE"}},
		{"an update whose refusal has a create's type", "$JS.API.STREAM.UPDATE.ONE", natsserver.JSApiStreamCreateResponse{ApiResponse: refused(natsserver.JSApiStreamCreateResponseType, 10052, "no")},
			jsaudit.StreamWrite{Verb: jsaudit.Update, Stream: "ONE", Refusal: &jsaudit.Refusal{Code: 10052, Description: "no"}}},
		{"a delete of a name no stream can have", "$JS.API.STREAM.DELETE.audit/drill", natsserver.JSApiStreamDeleteResponse{ApiResponse: refused(natsserver.JSApiStreamDeleteResponseType, 10059, "stream not found")},
			jsaudit.StreamWrite{Verb: jsaudit.Delete, Stream: "audit/drill", Refusal: &jsaudit.Refusal{Code: 10059, Description: "stream not found"}}},
		{"a clustered restore's last answer, a create's on the restore's subject", "$JS.API.STREAM.RESTORE.ONE", natsserver.JSApiStreamCreateResponse{ApiResponse: of(natsserver.JSApiStreamCreateResponseType), StreamInfo: config("ONE")},
			jsaudit.StreamWrite{Verb: jsaudit.Restore, Stream: "ONE"}},
		{"a clustered restore's first answer, with no subject", "", natsserver.JSApiStreamRestoreResponse{ApiResponse: of(natsserver.JSApiStreamRestoreResponseType), DeliverSubject: "$JS.SNAPSHOT.RESTORE.ONE.Fq3kZ"},
			jsaudit.StreamWrite{Verb: jsaudit.Restore, Stream: "ONE"}},
		{"a create's answer with no subject", "", natsserver.JSApiStreamCreateResponse{ApiResponse: of(natsserver.JSApiStreamCreateResponseType), StreamInfo: config("ONE")},
			jsaudit.StreamWrite{Verb: jsaudit.Create, Stream: "ONE"}},
		{"an update's answer with no subject", "", natsserver.JSApiStreamUpdateResponse{ApiResponse: of(natsserver.JSApiStreamUpdateResponseType), StreamInfo: config("ONE")},
			jsaudit.StreamWrite{Verb: jsaudit.Update, Stream: "ONE"}},
		{"a delete's answer with no subject, which names no stream", "", natsserver.JSApiStreamDeleteResponse{ApiResponse: of(natsserver.JSApiStreamDeleteResponseType), Success: true},
			jsaudit.StreamWrite{Verb: jsaudit.Delete}},
		{"an account purge's delete of one of its streams", "$JS.API.ACCOUNT.PURGE.$G", natsserver.JSApiStreamDeleteResponse{ApiResponse: of(natsserver.JSApiStreamDeleteResponseType), Success: true},
			jsaudit.StreamWrite{Verb: jsaudit.Delete, ByAccount: true}},
		{"a move of an account's stream", "$JS.API.ACCOUNT.STREAM.MOVE.$G.ONE", natsserver.JSApiStreamUpdateResponse{ApiResponse: of(natsserver.JSApiStreamUpdateResponseType), StreamInfo: config("ONE")},
			jsaudit.StreamWrite{Verb: jsaudit.Update, Stream: "ONE", ByAccount: true}},
		{"a refused move names its stream only in the subject", "$JS.API.ACCOUNT.STREAM.MOVE.$G.ONE", natsserver.JSApiStreamUpdateResponse{ApiResponse: refused(natsserver.JSApiStreamUpdateResponseType, 10124, "stream move already in progress")},
			jsaudit.StreamWrite{Verb: jsaudit.Update, Stream: "ONE", ByAccount: true, Refusal: &jsaudit.Refusal{Code: 10124, Description: "stream move already in progress"}}},
		{"a named write with an unfamiliar readable answer", "$JS.API.STREAM.DELETE.ONE", of("example.unfamiliar.response"),
			jsaudit.StreamWrite{Verb: jsaudit.Delete, Stream: "ONE"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			event, err := jsaudit.Read(audited(t, row.subject, row.response))
			require.NoError(t, err)
			found, err := event.Finding()
			require.NoError(t, err)
			require.Equal(t, jsaudit.Finding{Write: &row.want}, found)
		})
	}
}

func TestEveryOtherAuditedAnswerIsNoStreamWrite(t *testing.T) {
	t.Parallel()
	for _, subject := range []string{
		"$JS.API.INFO", "$JS.API.STREAM.INFO.ONE", "$JS.API.STREAM.TEMPLATE.CREATE.ONE", "$JS.API.STREAM.NAMES", "$JS.API.STREAM.MSG.GET.ONE", "$JS.API.STREAM.MSG.DELETE.ONE",
		"$JS.API.STREAM.PURGE.ONE", "$JS.API.STREAM.SNAPSHOT.ONE", "$JS.API.STREAM.LEADER.STEPDOWN.ONE", "$JS.API.CONSUMER.CREATE.ONE.two", "$JS.API.CONSUMER.DELETE.ONE.two",
	} {
		event, err := jsaudit.Read(audited(t, subject, natsserver.JSApiStreamCreateResponse{ApiResponse: natsserver.ApiResponse{Type: natsserver.JSApiStreamCreateResponseType}}))
		require.NoError(t, err)
		found, err := event.Finding()
		require.NoError(t, err)
		require.Zero(t, found, "%s is read as more than an answer", subject)
	}
	for subject, kind := range map[string]string{
		"$JS.API.ACCOUNT.PURGE.$G": natsserver.JSApiAccountPurgeResponseType,
		"":                         natsserver.JSApiConsumerCreateResponseType,
	} {
		event, err := jsaudit.Read(audited(t, subject, natsserver.ApiResponse{Type: kind}))
		require.NoError(t, err)
		found, err := event.Finding()
		require.NoError(t, err)
		require.Zero(t, found, "the answer %s on the subject %q is read as more than an answer", kind, subject)
	}
	for _, subject := range []string{"$JS.API.INFO", "$JS.API.STREAM.INFO.ONE", "", "$JS.API.ACCOUNT.PURGE.$G"} {
		t.Run("unfamiliar readable type on "+subject, func(t *testing.T) {
			event, err := jsaudit.Read(audited(t, subject, map[string]any{"type": "example.unfamiliar.response", "config": 7, "deliver_subject": 7, "error": map[string]any{"err_code": 10014, "description": 7}}))
			require.NoError(t, err)
			found, err := event.Finding()
			require.NoError(t, err)
			require.Zero(t, found)
		})
	}
}

const notFound = `{"type":%q,"config":7,"error":{"code":404,"err_code":10059,"description":"stream not found"}}`

func TestAStreamThatTheHubLacksIsNamedAsItWasAskedFor(t *testing.T) {
	t.Parallel()
	const info = "io.nats.jetstream.api.v1.stream_info_response"
	for subject, stream := range map[string]string{
		fmt.Sprintf(natsserver.JSApiStreamInfoT, "ONE"):                                 "ONE",
		fmt.Sprintf(natsserver.JSApiStreamPurgeT, "ONE"):                                "ONE",
		fmt.Sprintf(natsserver.JSApiStreamSnapshotT, "ONE"):                             "ONE",
		fmt.Sprintf(natsserver.JSApiStreamCancelMoveT, "ONE"):                           "ONE",
		fmt.Sprintf(natsserver.JSApiMsgDeleteT, "ONE"):                                  "ONE",
		fmt.Sprintf(natsserver.JSApiStreamLeaderStepDownT, "ONE"):                       "ONE",
		fmt.Sprintf(natsserver.JSApiStreamRemovePeerT, "ONE"):                           "ONE",
		fmt.Sprintf(natsserver.JSApiStreamEvacuatePeerT, "ONE"):                         "ONE",
		fmt.Sprintf(natsserver.JSApiConsumerCreateT, "ONE"):                             "ONE",
		fmt.Sprintf(natsserver.JSApiConsumerCreateExT, "ONE", "reader", "orders.*.new"): "ONE",
		fmt.Sprintf(natsserver.JSApiDurableCreateT, "ONE", "reader"):                    "ONE",
		fmt.Sprintf(natsserver.JSApiConsumersT, "ONE"):                                  "ONE",
		fmt.Sprintf(natsserver.JSApiConsumerListT, "ONE"):                               "ONE",
		fmt.Sprintf(natsserver.JSApiConsumerInfoT, "ONE", "reader"):                     "ONE",
		fmt.Sprintf(natsserver.JSApiConsumerDeleteT, "ONE", "reader"):                   "ONE",
		fmt.Sprintf(natsserver.JSApiConsumerPauseT, "ONE", "reader"):                    "ONE",
		fmt.Sprintf(natsserver.JSApiConsumerUnpinT, "ONE", "reader"):                    "ONE",
		fmt.Sprintf(natsserver.JSApiConsumerLeaderStepDownT, "ONE", "reader"):           "ONE",
		fmt.Sprintf(natsserver.JSApiConsumerRemovePeerT, "ONE", "reader"):               "ONE",
		fmt.Sprintf(natsserver.JSApiConsumerEvacuatePeerT, "ONE", "reader"):             "ONE",
		fmt.Sprintf(natsserver.JSApiServerStreamCancelMoveT, "$G", "ONE"):               "ONE",
		"$JS.API.CONSUMER.CREATE.ONE.reader":                                            "ONE",
		"$JS.API.STREAM.INFO.PEER":                                                      "PEER",
		"$JS.API.CONSUMER.INFO.CREATE.CREATE":                                           "CREATE",
		"$JS.API.STREAM.INFO.a \"quoted\" <name>\\":                                     "a \"quoted\" <name>\\",
		"$JS.API.STREAM.EXAMPLE.ONE":                                                    "",
		"$JS.API.STREAM.EXAMPLE.CREATE.ONE":                                             "",
		"$JS.API.CONSUMER.EXAMPLE.ONE.reader":                                           "",
		"$JS.API.CONSUMER.RESET.ONE.reader":                                             "",
		"$JS.API.EXAMPLE.STREAM.INFO.ONE":                                               "",
		"$JS.API.ACCOUNT.STREAM.EXAMPLE.$G.ONE":                                         "",
		"$JS.API.INFO":                                                                  "",
		"$JS.API.STREAM.INFO":                                                           "",
		"STREAM.INFO.ONE":                                                               "",
		"$JS.hub.API.STREAM.INFO.ONE":                                                   "",
	} {
		t.Run(subject, func(t *testing.T) {
			event, err := jsaudit.Read(audited(t, subject, json.RawMessage(fmt.Sprintf(notFound, info))))
			require.NoError(t, err)
			found, err := event.Finding()
			require.NoError(t, err)
			require.Equal(t, jsaudit.Finding{Missing: &jsaudit.MissingStream{Stream: stream}}, found)
		})
	}
}

func TestAnAnswerThatNamesNoMissingStreamGivesNone(t *testing.T) {
	t.Parallel()
	const (
		info     = "io.nats.jetstream.api.v1.stream_info_response"
		get      = "io.nats.jetstream.api.v1.stream_msg_get_response"
		consumer = "io.nats.jetstream.api.v1.consumer_create_response"
	)
	for _, row := range []struct{ name, subject, response string }{
		{"a read of a message", "$JS.API.STREAM.MSG.GET.ONE", fmt.Sprintf(notFound, get)},
		{"the hub's own answer, with no subject", "", fmt.Sprintf(notFound, consumer)},
		{"a success", "$JS.API.STREAM.INFO.ONE", `{"type":"` + info + `"}`},
		{"a null error", "$JS.API.STREAM.INFO.ONE", `{"type":"` + info + `","error":null}`},
		{"a consumer that a present stream lacks", "$JS.API.CONSUMER.INFO.ONE.reader", `{"type":"` + consumer + `","error":{"code":404,"err_code":10014}}`},
		{"an error with no code of JetStream's", "$JS.API.STREAM.INFO.ONE", `{"type":"` + info + `","error":{"code":10059,"description":"stream not found"}}`},
		{"a code that is null", "$JS.API.STREAM.INFO.ONE", `{"type":"` + info + `","error":{"err_code":null}}`},
		{"an unreadable code on a read of a message", "$JS.API.STREAM.MSG.GET.ONE", `{"type":"` + get + `","error":{"err_code":"10059"}}`},
		{"an unreadable code with no subject", "", `{"type":"` + consumer + `","error":{"err_code":"10059"}}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			event, err := jsaudit.Read(audited(t, row.subject, json.RawMessage(row.response)))
			require.NoError(t, err)
			found, err := event.Finding()
			require.NoError(t, err)
			require.Zero(t, found)
		})
	}
	refusal := &jsaudit.Refusal{Code: 10059, Description: "stream not found"}
	for subject, want := range map[string]jsaudit.StreamWrite{
		"$JS.API.STREAM.UPDATE.ONE":          {Verb: jsaudit.Update, Stream: "ONE", Refusal: refusal},
		"$JS.API.STREAM.DELETE.ONE":          {Verb: jsaudit.Delete, Stream: "ONE", Refusal: refusal},
		"$JS.API.ACCOUNT.STREAM.MOVE.$G.ONE": {Verb: jsaudit.Update, Stream: "ONE", ByAccount: true, Refusal: refusal},
	} {
		t.Run("a refused write on "+subject, func(t *testing.T) {
			response := natsserver.ApiResponse{Type: natsserver.JSApiStreamUpdateResponseType, Error: &natsserver.ApiError{Code: 404, ErrCode: 10059, Description: "stream not found"}}
			event, err := jsaudit.Read(audited(t, subject, response))
			require.NoError(t, err)
			found, err := event.Finding()
			require.NoError(t, err)
			require.Equal(t, jsaudit.Finding{Write: &want}, found)
		})
	}
}

func TestAnErrorWhoseCodeCannotBeReadIsNoReadAnswer(t *testing.T) {
	t.Parallel()
	for _, subject := range []string{"$JS.API.STREAM.INFO.ONE", "$JS.API.CONSUMER.INFO.ONE.reader", "$JS.API.INFO", "$JS.API.STREAM.EXAMPLE.ONE", "$JS.API.STREAM.UPDATE.ONE"} {
		for _, unreadable := range []string{`{"err_code":"10059"}`, `{"err_code":10059.5}`, `{"err_code":{}}`, `"stream not found"`, `[10059]`} {
			t.Run(subject+" "+unreadable, func(t *testing.T) {
				event, err := jsaudit.Read(audited(t, subject, json.RawMessage(`{"type":"io.nats.jetstream.api.v1.stream_info_response","error":`+unreadable+`}`)))
				require.NoError(t, err)
				found, err := event.Finding()
				require.Error(t, err)
				require.Zero(t, found)
			})
		}
	}
}

func TestAnEventThatCannotBeReadIsAnError(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"", "no JSON", `{"type":"io.nats.jetstream.advisory.v1.max_deliver","id":"x"}`, `{"type":"io.nats.jetstream.advisory.v1.api_audit"}`} {
		_, err := jsaudit.Read([]byte(raw))
		require.Error(t, err, "%q", raw)
	}
	for _, subject := range []string{"", "$JS.API.STREAM.CREATE.ONE", "$JS.API.INFO", "$JS.API.STREAM.INFO.ONE", "$JS.API.CONSUMER.INFO.ONE.two", "$JS.API.ACCOUNT.PURGE.$G"} {
		t.Run("subject="+subject, func(t *testing.T) {
			for _, response := range []any{
				"cut sho", struct{}{}, nil,
				map[string]any{"type": ""}, map[string]any{"type": nil}, map[string]any{"type": 7},
			} {
				event, err := jsaudit.Read(audited(t, subject, response))
				require.NoError(t, err)
				found, err := event.Finding()
				require.Error(t, err, "subject %q response %#v", subject, response)
				require.Zero(t, found)
			}
			event, err := jsaudit.Read([]byte(`{"type":"io.nats.jetstream.advisory.v1.api_audit","id":"x","subject":"` + subject + `","response":{"type":"not encoded as a string"}}`))
			require.NoError(t, err)
			found, err := event.Finding()
			require.Error(t, err, "the audit response is not a JSON string on %q", subject)
			require.Zero(t, found)
		})
	}
}
