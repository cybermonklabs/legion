// Package inboxstore owns the Inbox's stored gate-detail statements.
package inboxstore

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var gateReviews = store.NewStatement("inbox.gateReviews", inboxsql.GateReviews, store.Read)
var gateOpenAsks = store.NewStatement("inbox.gateOpenAsks", inboxsql.GateOpenAsks, store.Read)
var gateOpenAsksAtCut = store.NewStatement("inbox.gateOpenAsksAtCut", inboxsql.GateOpenAsksAtCut, store.Read)
var gateVersions = store.NewStatement("inbox.gateVersions", inboxsql.GateVersions, store.Read)

// GateReview is a stored review with its actor left encoded for the caller's model.
type GateReview struct {
	ID, ArtifactID                     string
	Version                            int
	State, Kind                        string
	CarriesVersion                     *int
	Actor                              json.RawMessage
	Reason, AskID                      *string
	CreatedAt                          time.Time
	EventSeq                           *int64
	ContentSHA256, ContentSHA256Source *string
	ParentIssueKey                     *string
}

// GateRequest is a stored approval request with its model values left encoded.
type GateRequest struct {
	ID         string
	Author     json.RawMessage
	ArtifactID string
	Documents  json.RawMessage
	WaitingOn  string
}

// GateVersion identifies an issue's gate document and its current version.
type GateVersion struct {
	Key                   string
	Steps                 []string
	ArtifactID            *string
	Primary, Verification bool
	Latest                *int
	Retired               bool
}

// GateDetails receives the three queued results when the caller sends its batch.
type GateDetails struct {
	Reviews  []GateReview
	Requests []GateRequest
	Versions []GateVersion
}

// QueueGateDetails adds gate reads to the caller's atomic batch without exposing database rows.
func QueueGateDetails(batch *store.Batch, keys []string, atCut bool) *GateDetails {
	details := &GateDetails{}
	if len(keys) == 0 {
		return details
	}
	batch.Queue(gateReviews, keys).Query(func(rows pgx.Rows) error {
		if err := rows.Err(); err != nil {
			return fmt.Errorf("load latest reviews: %w", err)
		}
		var err error
		details.Reviews, err = pgx.CollectRows(rows, pgx.RowToStructByPos[GateReview])
		return err
	})
	readRequests := func(rows pgx.Rows) error {
		if err := rows.Err(); err != nil {
			return fmt.Errorf("load open approval asks: %w", err)
		}
		var err error
		details.Requests, err = pgx.CollectRows(rows, pgx.RowToStructByPos[GateRequest])
		return err
	}
	if atCut {
		batch.Queue(gateOpenAsksAtCut, keys).Query(readRequests)
	} else {
		batch.Queue(gateOpenAsks, keys).Query(readRequests)
	}
	batch.Queue(gateVersions, keys).Query(func(rows pgx.Rows) error {
		var err error
		details.Versions, err = pgx.CollectRows(rows, pgx.RowToStructByPos[GateVersion])
		return err
	})
	return details
}
