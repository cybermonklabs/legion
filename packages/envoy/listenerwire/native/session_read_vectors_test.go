//go:build natslive

package native_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func plainReadOneRequest(c native.SessionReadOneRequest) map[string]any {
	fields := map[string]any{"request_id": c.RequestID, "log_id": c.LogID, "log_seq": c.LogSeq}
	if at := c.Copy; at != nil {
		fields["copy"] = map[string]any{"mailbox_id": at.MailboxID, "session": at.Session, "seq": at.Seq}
	}
	return fields
}

func plainReadOneAnswer(a native.SessionCallAnswer[native.SessionReadOneResult]) map[string]any {
	if a.Result == nil {
		return plainSessionAnswer(a.RequestID, a.Refusal, nil)
	}
	fields := map[string]any{"status": a.Result.Status}
	if m := a.Result.Message; m != nil {
		message := plainSessionCopy(*m)
		for _, name := range []string{"session", "seq", "log_id"} {
			delete(message, name)
		}
		fields["message"] = message
	}
	return plainSessionAnswer(a.RequestID, a.Refusal, fields)
}

func runCIReference(t *testing.T, v sessionMailVector) {
	c, is, err := native.DecodeCIReference(v.Subject, v.Body)
	if v.Refused {
		if err == nil || !strings.HasSuffix(err.Error(), v.Reason) {
			t.Fatalf("decoded %+v (%t) with error %v, want a refusal that ends in %q", c, is, err, v.Reason)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if !is {
		v.wantDecoded(t, nil)
		return
	}
	fields := map[string]any{"repository": c.Repository, "head_sha": c.HeadSHA, "kind": c.Kind, "action": c.Action}
	set(fields, "context", c.Context)
	set(fields, "object_id", c.ObjectID)
	set(fields, "attempt", c.Attempt)
	v.wantDecoded(t, fields)
}

func runReadOneAnswer(t *testing.T, v sessionMailVector) {
	sessionMailCodec(native.DecodeSessionReadOneAnswer, native.EncodeSessionReadOneAnswer, plainReadOneAnswer)(t, v)
	if !v.Refused {
		return
	}
	if a, _ := native.DecodeSessionReadOneAnswer([]byte(v.Body)); a != (native.SessionCallAnswer[native.SessionReadOneResult]{RequestID: v.Request}) {
		t.Errorf("the refused answer is given as %+v, want the request %q alone", a, v.Request)
	}
}

func TestSessionReadVectors(t *testing.T) {
	runSessionCallVectors(t, "session-read", map[string]func(*testing.T, sessionMailVector){
		"ci_references": runCIReference,
		"one_requests":  sessionMailCodec(native.DecodeSessionReadOneRequest, native.EncodeSessionReadOneRequest, plainReadOneRequest),
		"one_answers":   runReadOneAnswer,
		"read_requests": sessionMailCodec(native.DecodeSessionReadRequest, native.EncodeSessionReadRequest, plainReadRequest),
		"page_answers":  sessionMailCodec(native.DecodeSessionReadPageAnswer, native.EncodeSessionReadPageAnswer, plainPageAnswer),
	})
}

func TestAWrongReadOfOneMessageIsNamedByItsID(t *testing.T) {
	c, err := native.DecodeSessionReadOneRequest([]byte(`{"request_id":"` + sessionCallID + `"}`))
	if err == nil || c != (native.SessionReadOneRequest{RequestID: sessionCallID}) {
		t.Errorf("a request without its message is read as %+v (%v), want its id alone and an error", c, err)
	}
}

func TestAReadAnswerIsWrittenOnlyWithTheMessageOfItsStatus(t *testing.T) {
	digest := strings.Repeat("4f", 32)
	message := &native.SessionMailCopy{
		LogSeq: 1, Kind: native.SessionMailCopyKindMessage, MessageID: digest, FirstAt: 1, PublicationDigest: digest, Publisher: "github",
		OriginSubject: "notifications.github.acme.widgets.ci.status.failure",
	}
	for _, row := range []struct {
		result native.SessionReadOneResult
		reason string
	}{
		{native.SessionReadOneResult{Status: native.SessionReadOneStatusMessage, Message: message}, ""},
		{native.SessionReadOneResult{Status: native.SessionReadOneStatusMessage}, "message: not a JSON object"},
		{native.SessionReadOneResult{Status: native.SessionReadOneStatusEnded, Message: message}, "message beside the status ended"},
	} {
		raw, err := native.EncodeSessionReadOneAnswer(native.SessionCallAnswer[native.SessionReadOneResult]{RequestID: sessionCallID, Result: &row.result})
		if row.reason == "" && err != nil || row.reason != "" && (err == nil || !strings.HasSuffix(err.Error(), row.reason)) {
			t.Errorf("the answer %+v is written as %s (%v), want a refusal that ends in %q", row.result, raw, err, row.reason)
		}
	}
}
