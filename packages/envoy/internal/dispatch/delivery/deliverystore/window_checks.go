package deliverystore

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var windowEvidenceRead = store.NewStatement("delivery.windowEvidenceRead", `select to_jsonb(e) from ci_window_evidence_stamp($1, $2) e`, store.Read)
var windowLegacyChecksInsert = store.NewStatement("delivery.windowLegacyChecksInsert", `insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks) values ($1, $2, $3, $4, $5) on conflict (repo, number, head_sha) do nothing`, store.Write)
var windowLegacyChecksLock = store.NewStatement("delivery.windowLegacyChecksLock", `select settlement, unread from pull_request_window_checks where repo = $1 and number = $2 and head_sha = $3 for update`, store.Lock)
var windowLegacyChecksUpdate = store.NewStatement("delivery.windowLegacyChecksUpdate", `update pull_request_window_checks set settlement = $4, failed_checks = $5, unread = false, updated_at = now() where repo = $1 and number = $2 and head_sha = $3`, store.Write)
var windowEventChecksInsert = store.NewStatement("delivery.windowEventChecksInsert", `insert into pull_request_event_window_checks (repo, number, head_sha, settlement, failed_checks)
	select $1, $2, $3, $4, $5 where ci_window_evidence_current($1, $3, $4) on conflict (repo, number, head_sha) do nothing`, store.Write)
var windowEventChecksLock = store.NewStatement("delivery.windowEventChecksLock", `select settlement is distinct from $4::jsonb, unread from pull_request_event_window_checks where repo = $1 and number = $2 and head_sha = $3 for update`, store.Lock)
var windowEventChecksCurrent = store.NewStatement("delivery.windowEventChecksCurrent", `select ci_window_evidence_current($1, $2, $3)`, store.Read)
var windowEventChecksReplace = store.NewStatement("delivery.windowEventChecksReplace", `update pull_request_event_window_checks set settlement = $4, failed_checks = $5, unread = false, updated_at = now() where repo = $1 and number = $2 and head_sha = $3`, store.Write)
var windowEventChecksMarkRead = store.NewStatement("delivery.windowEventChecksMarkRead", `update pull_request_event_window_checks set unread = false, updated_at = now() where repo = $1 and number = $2 and head_sha = $3`, store.Write)

func ReadWindowEvidence(ctx context.Context, db any, repo, sha string) (json.RawMessage, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (json.RawMessage, error) {
		var evidence json.RawMessage
		err := windowEvidenceRead.QueryRow(ctx, tx, repo, sha).Scan(&evidence)
		return evidence, err
	})
}
func InsertLegacyWindowChecks(ctx context.Context, tx pgx.Tx, repo string, number int, head string, settlement []byte, failed []string) (bool, error) {
	tag, err := windowLegacyChecksInsert.Exec(ctx, tx, repo, number, head, settlement, failed)
	return tag.RowsAffected() == 1, err
}
func LockLegacyWindowChecks(ctx context.Context, tx pgx.Tx, repo string, number int, head string) ([]byte, bool, error) {
	var raw []byte
	var unread bool
	err := windowLegacyChecksLock.QueryRow(ctx, tx, repo, number, head).Scan(&raw, &unread)
	return raw, unread, err
}
func UpdateLegacyWindowChecks(ctx context.Context, tx pgx.Tx, repo string, number int, head string, settlement []byte, failed []string) error {
	_, err := windowLegacyChecksUpdate.Exec(ctx, tx, repo, number, head, settlement, failed)
	return err
}
func InsertEventWindowChecks(ctx context.Context, tx pgx.Tx, repo string, number int, head string, settlement []byte, failed []string) (bool, error) {
	tag, err := windowEventChecksInsert.Exec(ctx, tx, repo, number, head, settlement, failed)
	return tag.RowsAffected() == 1, err
}
func LockEventWindowChecks(ctx context.Context, tx pgx.Tx, repo string, number int, head string, settlement []byte) (found, replace, unread bool, err error) {
	err = windowEventChecksLock.QueryRow(ctx, tx, repo, number, head, settlement).Scan(&replace, &unread)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, false, nil
	}
	return err == nil, replace, unread, err
}
func EventWindowEvidenceCurrent(ctx context.Context, tx pgx.Tx, repo, head string, settlement []byte) (bool, error) {
	var current bool
	err := windowEventChecksCurrent.QueryRow(ctx, tx, repo, head, settlement).Scan(&current)
	return current, err
}
func ReplaceEventWindowChecks(ctx context.Context, tx pgx.Tx, repo string, number int, head string, settlement []byte, failed []string) error {
	_, err := windowEventChecksReplace.Exec(ctx, tx, repo, number, head, settlement, failed)
	return err
}
func MarkEventWindowChecksRead(ctx context.Context, tx pgx.Tx, repo string, number int, head string) error {
	_, err := windowEventChecksMarkRead.Exec(ctx, tx, repo, number, head)
	return err
}
