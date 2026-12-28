package serverheader

import (
	"errors"
	"slices"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
)

const keepHeader = "Envoy-Keep-Key"

func TestTheListIsTheHeadersAClientCanSetByTheServersOwnNames(t *testing.T) {
	t.Parallel()
	if natsserver.VERSION != "2.15.4" {
		t.Errorf("nats-server is %s, and the list was read from 2.15.4: compare the headers that it acts on with the list, then name it here and in the package's comment", natsserver.VERSION)
	}
	want := []string{
		natsserver.JSMsgId, natsserver.JSExpectedStream, natsserver.JSExpectedLastSeq, natsserver.JSExpectedLastSubjSeq,
		natsserver.JSExpectedLastSubjSeqSubj, natsserver.JSExpectedLastMsgId, natsserver.JSStreamSource, natsserver.JSMsgRollup,
		natsserver.JSMessageTTL, natsserver.JSMarkerReason, natsserver.JSMessageIncr, natsserver.JSMessageCounterSources,
		natsserver.JSBatchId, natsserver.JSBatchSeq, natsserver.JSBatchCommit, natsserver.JSSchedulePattern, natsserver.JSScheduleTimeZone,
		natsserver.JSScheduleTTL, natsserver.JSScheduleRollup, natsserver.JSScheduleTarget, natsserver.JSScheduleSource,
		natsserver.JSScheduleNext, natsserver.JSScheduler, natsserver.JSRequiredApiLevel, natsserver.KVOperation,
		natsserver.ClientInfoHdr, natsserver.MsgTraceDest, natsserver.MsgTraceOnly,
	}
	got := slices.Clone(names[:])
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("the list holds\n%s\nwant the server's\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestAHeaderMayNotHoldTheNameOfAServersHeader(t *testing.T) {
	t.Parallel()
	for _, name := range names {
		inText := "before " + name + " after"
		for _, row := range []struct {
			says    string
			header  nats.Header
			refused bool
		}{
			{"another header's value holds it", nats.Header{nats.MsgIdHdr: {"id"}, keepHeader: {inText}}, true},
			{"a second value of another header holds it", nats.Header{nats.MsgIdHdr: {"id"}, keepHeader: {"key", inText}}, true},
			{"another header's key holds it", nats.Header{nats.MsgIdHdr: {"id"}, "X-" + name + "-Y": {"value"}}, true},
			{"the message id holds it", nats.Header{nats.MsgIdHdr: {inText}}, true},
			{"the header's own value holds it", nats.Header{name: {inText}}, true},
			{"it is the one header of the server's, and another's value holds the message id's name", nats.Header{name: {"1"}, keepHeader: {"a-Nats-Msg-Id-b"}}, true},
			{"the message carries it beside a message id", nats.Header{nats.MsgIdHdr: {"id"}, name: {"1"}}, false},
			{"no header is the server's", nats.Header{keepHeader: {inText}, "X-" + name + "-Y": {inText}}, false},
			{"another header's value holds it in lower case", nats.Header{nats.MsgIdHdr: {"id"}, keepHeader: {strings.ToLower(inText)}}, false},
			{"the server's header is spelled in lower case, and another's value holds it", nats.Header{strings.ToLower(name): {"1"}, keepHeader: {inText}}, false},
		} {
			err := Check(row.header)
			if row.refused && !errors.Is(err, ErrNamed) {
				t.Errorf("%s: %s: Check(%v) = %v, want ErrNamed", name, row.says, row.header, err)
			}
			if !row.refused && err != nil {
				t.Errorf("%s: %s: Check(%v) = %v, want nil", name, row.says, row.header, err)
			}
		}
	}
	for _, header := range []nats.Header{nil, {}} {
		if err := Check(header); err != nil {
			t.Errorf("Check(%v) = %v, want nil", header, err)
		}
	}
	every := nats.Header{}
	for _, name := range names {
		every.Set(name, "1")
	}
	if err := Check(every); err != nil {
		t.Errorf("Check of a message that carries every header of the list = %v, want nil: some of their keys hold another's name", err)
	}
}

func TestCarriedNamesTheFirstOfTheServersHeadersInAMessage(t *testing.T) {
	t.Parallel()
	every := nats.Header{keepHeader: {"key"}}
	for i := len(names) - 1; i >= 0; i-- {
		name := names[i]
		every[name] = nil
		for _, row := range []struct {
			says   string
			header nats.Header
			want   string
		}{
			{"alone", nats.Header{name: {"1"}}, name},
			{"before each that stands behind it in the list", every, name},
			{"in lower case", nats.Header{strings.ToLower(name): {"1"}}, ""},
			{"in another header's key and value", nats.Header{"X-" + name: {name}}, ""},
		} {
			if got, carried := Carried(row.header); got != row.want || carried != (row.want != "") {
				t.Errorf("%s %s: Carried = %q, %t, want %q", name, row.says, got, carried, row.want)
			}
		}
	}
}

func TestCheckingHeadersThatPassAllocatesNothing(t *testing.T) {
	// Not parallel: testing.AllocsPerRun counts the whole process's allocations.
	header := nats.Header{
		nats.ExpectedLastSubjSeqHdr: {"7"}, nats.ExpectedStreamHdr: {"MAIL"}, nats.MsgIdHdr: {"key:mail.ses_a"}, keepHeader: {"key"},
	}
	if allocated := testing.AllocsPerRun(100, func() {
		if err := Check(header); err != nil {
			t.Fatal(err)
		}
	}); allocated != 0 {
		t.Fatalf("checking the headers of a message that passes allocated %g times, want none", allocated)
	}
}
