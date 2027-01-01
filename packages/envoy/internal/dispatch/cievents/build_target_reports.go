package cievents

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func init() {
	Register(Handler{Kind: contracts.BuildTargetReportsKind, Effect: "merge_bot_target_reports", Version: 1, Apply: applyBuildTargetReportChunk})
}

func applyBuildTargetReportChunk(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
	if msg.Repair == nil || msg.Envelope.Source != contracts.CIRepairSource || msg.Repair.Reason != contracts.RepairColdStart {
		return Applied{}, fmt.Errorf("%w: target reports require a Dispatch CI repair envelope", ErrPoison)
	}
	r := msg.Repair
	owner, name, ok := strings.Cut(r.Repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") || msg.Subject != contracts.GithubCIRepairSubject(owner, name) {
		return Applied{}, fmt.Errorf("%w: target report repository does not match the CI repair subject", ErrPoison)
	}
	if !isBuildReportHex(r.HeadSHA, 40) && !isBuildReportHex(r.HeadSHA, 64) {
		return Applied{}, fmt.Errorf("%w: a target report has no staging commit", ErrPoison)
	}
	var chunk contracts.BuildTargetReportChunk
	if err := json.Unmarshal(r.Body, &chunk); err != nil {
		return Applied{}, fmt.Errorf("%w: decode target report segment: %v", ErrPoison, err)
	}
	id, ordinal, hasPush := strings.Cut(chunk.Run, "/")
	staging, stagingErr := uuid.Parse(id)
	push, pushErr := strconv.ParseInt(ordinal, 10, 32)
	if !hasPush || stagingErr != nil || staging.Version() != 7 || id != staging.String() || pushErr != nil || push < 1 || strconv.FormatInt(push, 10) != ordinal {
		return Applied{}, fmt.Errorf("%w: invalid target report run %q", ErrPoison, chunk.Run)
	}
	if !isBuildReportHex(chunk.Digest, 64) || msg.ID != chunk.MessageID(r.Repo) ||
		chunk.Count < 1 || chunk.Count > contracts.MaxBuildTargetReportChunks || chunk.Index < 0 || chunk.Index >= chunk.Count ||
		len(chunk.Data) == 0 || len(chunk.Data) > contracts.BuildTargetReportChunkBytes {
		return Applied{}, fmt.Errorf("%w: invalid target report segment for run %s", ErrPoison, chunk.Run)
	}
	_, err := tx.Exec(ctx, `insert into merge_bot_target_report_chunks (repo, commit_sha, staging, push, digest, chunk_index, chunk_count, data)
		values ($1,$2,$3,$4,$5,$6,$7,$8) on conflict do nothing`, r.Repo, r.HeadSHA, staging, int32(push), chunk.Digest, chunk.Index, chunk.Count, chunk.Data)
	return Applied{}, err
}

func isBuildReportHex(value string, length int) bool {
	if len(value) != length || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}
