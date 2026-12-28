package listenerwire_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

const (
	deliveryReadySession = "01a267a4-8b26-780d-b92a-f3fac36dc874"
	deliveryReadyAt      = int64(1_798_416_000_000)
)

func deliveryReadyPayload(fields string) string {
	return fmt.Sprintf(`{"kind":"delivery_ready","at":%d%s}`, deliveryReadyAt, fields)
}

func refusesNaming(err error, field string) bool {
	return err != nil && (strings.HasSuffix(err.Error(), "report has no "+field) || strings.Contains(err.Error(), "report's "+field+" "))
}

func TestDecodeDeliveryReadyRefusesAReportWithNoSessionOrAnEmptyOne(t *testing.T) {
	t.Parallel()
	for _, payload := range []string{
		deliveryReadyPayload(`,"path":"old"`),
		deliveryReadyPayload(`,"path":"old","session":""`),
	} {
		if report, err := listenerwire.DecodeDeliveryReady(payload); !refusesNaming(err, "session") {
			t.Errorf("DecodeDeliveryReady(%s) = %+v, %v, want a refusal naming session", payload, report, err)
		}
	}
}

func TestDecodeDeliveryReadyRefusesAPathOtherThanNewOrOld(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"", "NEW", "new ", "later"} {
		payload := deliveryReadyPayload(fmt.Sprintf(`,"path":%q,"session":%q`, path, deliveryReadySession))
		if report, err := listenerwire.DecodeDeliveryReady(payload); !refusesNaming(err, "path") {
			t.Errorf("DecodeDeliveryReady(%s) = %+v, %v, want a refusal naming path", payload, report, err)
		}
	}
}

func TestDecodeDeliveryReadyLeavesMissingSinceNilWhenTheReportCarriesNoneAndKeepsOneItCarries(t *testing.T) {
	t.Parallel()
	without := deliveryReadyPayload(fmt.Sprintf(`,"path":"old","session":%q`, deliveryReadySession))
	if report, err := listenerwire.DecodeDeliveryReady(without); err != nil || report.MissingSince != nil {
		t.Errorf("DecodeDeliveryReady(%s) = %+v, %v, want a report with a nil MissingSince", without, report, err)
	}
	missingSince := deliveryReadyAt - 60_000
	with := deliveryReadyPayload(fmt.Sprintf(`,"path":"old","session":%q,"missing_since":%d`, deliveryReadySession, missingSince))
	if report, err := listenerwire.DecodeDeliveryReady(with); err != nil || report.MissingSince == nil || *report.MissingSince != missingSince {
		t.Errorf("DecodeDeliveryReady(%s) = %+v, %v, want MissingSince %d", with, report, err, missingSince)
	}
}

func TestDecodeDeliveryReadyReadsAReportOfEachPath(t *testing.T) {
	t.Parallel()
	for _, path := range []listenerwire.DeliveryReadyPath{listenerwire.DeliveryReadyPathNew, listenerwire.DeliveryReadyPathOld} {
		payload := deliveryReadyPayload(fmt.Sprintf(`,"path":%q,"session":%q`, path, deliveryReadySession))
		want := listenerwire.DeliveryReady{Kind: listenerwire.DeliveryReadyKind, At: deliveryReadyAt, Path: path, Session: deliveryReadySession}
		if report, err := listenerwire.DecodeDeliveryReady(payload); err != nil || report != want {
			t.Errorf("DecodeDeliveryReady(%s) = %+v, %v, want %+v", payload, report, err, want)
		}
	}
}
