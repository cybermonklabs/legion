package hostedci

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"time"
)

var receiptListings = []string{"history", "requested", "pending", "queued", "waiting", "in_progress"}

// ValidateReceipt judges a census receipt against the census contract's version 1: the version 1;
// the census's id; request_ids, each named once, equal as a set to the census's members; the
// census's exact scope; started_at and finished_at as RFC 3339 times with the start not after the
// finish; history_start as an RFC 3339 time; listings holding exactly history, requested, pending,
// queued, waiting and in_progress, each with an integer count equal to its runs array's length;
// and attempt_reads as an array. It answers a *ReceiptError naming the first rule broken.
func ValidateReceipt(body []byte, census Census, members []string) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var receipt struct {
		Version      json.RawMessage            `json:"version"`
		CensusID     string                     `json:"census_id"`
		RequestIDs   []string                   `json:"request_ids"`
		Scope        *Scope                     `json:"scope"`
		StartedAt    string                     `json:"started_at"`
		FinishedAt   string                     `json:"finished_at"`
		HistoryStart string                     `json:"history_start"`
		Listings     map[string]json.RawMessage `json:"listings"`
		AttemptReads json.RawMessage            `json:"attempt_reads"`
	}
	if err := decoder.Decode(&receipt); err != nil {
		return &ReceiptError{Reason: "is not a JSON object of the census contract"}
	}
	if decoder.More() {
		return &ReceiptError{Reason: "has text after its object"}
	}
	if string(bytes.TrimSpace(receipt.Version)) != "1" {
		return &ReceiptError{Reason: "is not version 1"}
	}
	if receipt.CensusID != census.ID {
		return &ReceiptError{Reason: "names another census"}
	}
	seen := make(map[string]bool, len(receipt.RequestIDs))
	for _, id := range receipt.RequestIDs {
		if seen[id] {
			return &ReceiptError{Reason: "names a request twice"}
		}
		seen[id] = true
	}
	if !maps.Equal(seen, setOf(members)) {
		return &ReceiptError{Reason: "names other requests than the census bound"}
	}
	if receipt.Scope == nil || *receipt.Scope != census.Scope {
		return &ReceiptError{Reason: "names another scope than the census's"}
	}
	started, startErr := time.Parse(time.RFC3339, receipt.StartedAt)
	finished, finishErr := time.Parse(time.RFC3339, receipt.FinishedAt)
	if startErr != nil || finishErr != nil {
		return &ReceiptError{Reason: "has a started_at or finished_at that is not an RFC 3339 time"}
	}
	if started.After(finished) {
		return &ReceiptError{Reason: "starts after it finishes"}
	}
	if _, err := time.Parse(time.RFC3339, receipt.HistoryStart); err != nil {
		return &ReceiptError{Reason: "has a history_start that is not an RFC 3339 time"}
	}
	if !slices.Equal(slices.Sorted(maps.Keys(receipt.Listings)), slices.Sorted(slices.Values(receiptListings))) {
		return &ReceiptError{Reason: "does not hold exactly the listings history, requested, pending, queued, waiting and in_progress"}
	}
	for _, name := range receiptListings {
		if err := checkListing(receipt.Listings[name]); err != nil {
			err.Reason = "listing " + name + " " + err.Reason
			return err
		}
	}
	var reads []json.RawMessage
	if len(receipt.AttemptReads) == 0 || bytes.Equal(bytes.TrimSpace(receipt.AttemptReads), []byte("null")) ||
		json.Unmarshal(receipt.AttemptReads, &reads) != nil {
		return &ReceiptError{Reason: "has no attempt_reads array"}
	}
	return nil
}

func checkListing(raw json.RawMessage) *ReceiptError {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var listing struct {
		Count json.RawMessage    `json:"count"`
		Runs  *[]json.RawMessage `json:"runs"`
	}
	if err := decoder.Decode(&listing); err != nil {
		return &ReceiptError{Reason: "is not an object of count and runs"}
	}
	if listing.Runs == nil || *listing.Runs == nil {
		return &ReceiptError{Reason: "has no runs array"}
	}
	if listing.Count == nil {
		return &ReceiptError{Reason: "has no count"}
	}
	count, err := strconv.ParseInt(string(bytes.TrimSpace(listing.Count)), 10, 64)
	if err != nil || count != int64(len(*listing.Runs)) {
		return &ReceiptError{Reason: "has a count that is not the number of its runs"}
	}
	return nil
}

func setOf(values []string) map[string]bool {
	set := make(map[string]bool, len(values))
	for _, value := range values {
		set[value] = true
	}
	return set
}

// CanonicalReceipt is body in one form for the same data, whatever its layout or member order, and
// the hex SHA-256 of that form: two publications of a census are the same receipt when their sums
// are equal. Numbers keep their digits.
func CanonicalReceipt(body []byte) ([]byte, string, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, "", &ReceiptError{Reason: "is not JSON"}
	}
	if decoder.More() {
		return nil, "", &ReceiptError{Reason: "has text after its value"}
	}
	canonical, err := json.Marshal(value)
	if err != nil {
		return nil, "", &ReceiptError{Reason: "cannot be written again as JSON"}
	}
	sum := sha256.Sum256(canonical)
	return canonical, hex.EncodeToString(sum[:]), nil
}
