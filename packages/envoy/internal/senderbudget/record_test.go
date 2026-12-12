package senderbudget_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/senderbudget"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// MaxOpenReservations is the most reservations a record holds at its largest: a record of that
// many, with a session id of native.SessionIDMaxBytes, the largest balance, times of nine
// fractional digits and each reservation's charge of one, encodes within
// listenerwire.CatchupBudgetRecordMaxBytes, and one more reservation takes it past that bound.
func TestTheOpenReservationsAtTheirCapFitTheLargestRecord(t *testing.T) {
	t.Parallel()
	longest := time.Date(2999, 12, 31, 23, 59, 59, 123456789, time.UTC)
	record := listenerwire.CatchupBudgetRecord{
		SessionID:  strings.Repeat("s", native.SessionIDMaxBytes),
		Balance:    native.JSONSequenceMax,
		RefilledAt: longest,
	}
	for i := range senderbudget.MaxOpenReservations {
		record.Reservations = append(record.Reservations, listenerwire.CatchupBudgetReservation{PublicationID: fmt.Sprintf("%032x", i), Charge: 1, ReservedAt: longest})
	}
	raw, err := listenerwire.EncodeCatchup(record)
	if err != nil {
		t.Fatalf("the largest record of %d reservations does not encode: %v", senderbudget.MaxOpenReservations, err)
	}
	t.Logf("the largest record of %d reservations encodes to %d of %d bytes", senderbudget.MaxOpenReservations, len(raw), listenerwire.CatchupBudgetRecordMaxBytes)
	record.Reservations = append(record.Reservations, listenerwire.CatchupBudgetReservation{PublicationID: fmt.Sprintf("%032x", senderbudget.MaxOpenReservations), Charge: 1, ReservedAt: longest})
	if raw, err := listenerwire.EncodeCatchup(record); err == nil {
		t.Errorf("the largest record of %d reservations encodes to %d bytes, want it past the bound, so the cap is the most that fit", senderbudget.MaxOpenReservations+1, len(raw))
	}
}
