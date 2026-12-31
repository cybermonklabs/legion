package listenerwire_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

type deliveryReadyRow struct {
	Name     string                      `json:"name"`
	Payload  *string                     `json:"payload"`
	Recipe   []deliveryReadyPart         `json:"recipe"`
	Accepted *listenerwire.DeliveryReady `json:"accepted"`
	Refused  string                      `json:"refused"`
}

type deliveryReadyPart struct {
	Text  string `json:"text"`
	Times int    `json:"times"`
}

func (row deliveryReadyRow) payload() string {
	if row.Payload != nil {
		return *row.Payload
	}
	var payload strings.Builder
	for _, part := range row.Recipe {
		payload.WriteString(strings.Repeat(part.Text, part.Times))
	}
	return payload.String()
}

func readDeliveryReadyRows(t *testing.T) []deliveryReadyRow {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "contracts", "fixtures", "legion-wake-report", "delivery-ready.json"))
	if err != nil {
		t.Fatalf("read the delivery_ready fixture: %v", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var fixture struct {
		Description string             `json:"description"`
		Rows        []deliveryReadyRow `json:"rows"`
	}
	if err := decoder.Decode(&fixture); err != nil {
		t.Fatalf("decode the delivery_ready fixture: %v", err)
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		t.Fatalf("after the JSON value in the delivery_ready fixture: got %v, want EOF", err)
	}
	return fixture.Rows
}

func refusedField(err error) string {
	var refusal *listenerwire.DeliveryReadyRefusal
	if !errors.As(err, &refusal) {
		return ""
	}
	return refusal.Field
}

func reportText(report listenerwire.DeliveryReady) string {
	text, err := json.Marshal(report)
	if err != nil {
		return err.Error()
	}
	return string(text)
}

func TestDecodeDeliveryReadyAnswersEachRowOfTheSharedFixture(t *testing.T) {
	t.Parallel()
	accepted, refused := 0, 0
	for _, row := range readDeliveryReadyRows(t) {
		if (row.Accepted == nil) == (row.Refused == "") || (row.Payload == nil) == (row.Recipe == nil) {
			t.Fatalf("%s: want exactly one of accepted and refused, and exactly one of payload and recipe", row.Name)
		}
		report, err := listenerwire.DecodeDeliveryReady(row.payload())
		if row.Accepted != nil {
			accepted++
			if err != nil || !reflect.DeepEqual(report, *row.Accepted) {
				t.Errorf("%s: DecodeDeliveryReady = %s, %v; want %s", row.Name, reportText(report), err, reportText(*row.Accepted))
			}
			continue
		}
		refused++
		if refusedField(err) != row.Refused {
			t.Errorf("%s: DecodeDeliveryReady = %s, %v; want a refusal of %s", row.Name, reportText(report), err, row.Refused)
		}
	}
	if accepted == 0 || refused == 0 {
		t.Fatalf("the delivery_ready fixture holds %d accepted and %d refused rows, want at least one of each", accepted, refused)
	}
}
