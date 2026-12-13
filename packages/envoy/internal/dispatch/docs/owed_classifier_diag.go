package docs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
)

const (
	// OwedClassifierPinnedBaseCommit is the exact server source commit pinned by plan v68 §8.4.
	OwedClassifierPinnedBaseCommit = "de4914008508f10fd3e9c1c29d258890e58fae73"
	// OwedClassifierExpectedMigration is the newest migration embedded in de491400.
	OwedClassifierExpectedMigration = 20261210003352
	// OwedClassifierExpectedMigrationCount is the exact count of *.up.sql migrations in de491400.
	OwedClassifierExpectedMigrationCount = 540
	// OwedClassifierDisposableDatabase is the exact disposable database name permitted for runs.
	OwedClassifierDisposableDatabase = "dispatch_replay_classify_de491400"

	// OwedClassifierMaxDocuments bounds the classifier to the four recorded IDs from cc2mc.
	OwedClassifierMaxDocuments = 4
	// OwedClassifierLockTimeout matches section 8.3's 1 s SQL lock timeout.
	OwedClassifierLockTimeout = 1 * time.Second
	// OwedClassifierStatementTimeout matches section 8.3's 15 s SQL statement timeout.
	OwedClassifierStatementTimeout = 15 * time.Second
	// OwedClassifierQueryTimeout matches section 8.3's 20 s per-document SQL read bound.
	OwedClassifierQueryTimeout = 20 * time.Second
	// OwedClassifierPerDocHardTimeout is the OS child-process kill bound per document (4 * 25s = 100s <= 120s total).
	OwedClassifierPerDocHardTimeout = 25 * time.Second
	// OwedClassifierTotalHardTimeout preserves the proposed 120 s overall hard wall-time bound.
	OwedClassifierTotalHardTimeout = 120 * time.Second
	// OwedClassifierKillGraceSeconds is the outer timeout -k grace interval.
	OwedClassifierKillGraceSeconds = 2
	// OwedClassifierMaxUpdateBytes is the hard per-document doc_updates byte cap (64 MiB).
	OwedClassifierMaxUpdateBytes int64 = 64 << 20
	// OwedClassifierMaxOutputBytes is the hard cap on serialized metadata JSON (64 KiB).
	OwedClassifierMaxOutputBytes = 65536
)

// OwedClassifierAllowedIDs is the exact four-document allowlist from cc2mc-preparation-diagnostic-json@v1.
var OwedClassifierAllowedIDs = [OwedClassifierMaxDocuments]string{
	"6d24d231-20c9-41b1-9d43-8ac68d79b843",
	"8d394b39-3288-41c8-b7c9-b3ddd3374ae6",
	"ab484197-58f4-4279-bcbb-ec453dbb47ac",
	"ec571e3c-d70e-4ea1-abdb-997dc40d3321",
}

// OwedClassifierOptions configures verified identity checks and bounds for the classifier.
type OwedClassifierOptions struct {
	ClassifierPatchSHA256      string
	SeedDumpSHA256             string
	ExpectedDatabase           string
	ExpectedMigration          int
	MaxUpdateBytes             int64
	PerDocHardTimeout          time.Duration
	TotalHardTimeout           time.Duration
	SkipSchemaInstall          bool
	skipEmbeddedMigrationParse bool
}

// OwedClassifierPreflight is the verified database identity returned before classifying documents.
type OwedClassifierPreflight struct {
	Status                   string
	DatabaseState            string
	ReadOnlyVerified         bool
	DatabaseNameVerified     bool
	ObservedDatabase         string
	ObservedMigration        int
	ExpectedMigration        int
	UnappliedMigrationsCount int
	BlockSchemaInstalled     bool
	StoreBlockSchemaVersion  int
}

// OwedClassificationReport is the closed metadata-only output schema.
// Every field is a fixed key, integer, boolean, RFC3339 timestamp, 64-hex SHA-256,
// one of the four allowed document UUIDs, or a closed status/class enum.
type OwedClassificationReport struct {
	Record                   string                       `json:"record"`
	RecordedAt               string                       `json:"recorded_at"`
	Status                   string                       `json:"status"`
	PinnedBaseCommit         string                       `json:"pinned_base_commit"`
	ClassifierPatchSHA256    string                       `json:"classifier_patch_sha256"`
	SeedDumpSHA256           string                       `json:"seed_dump_sha256"`
	DatabaseState            string                       `json:"database_state"`
	DatabaseNameVerified     bool                         `json:"database_name_verified"`
	ObservedDatabase         string                       `json:"observed_database"`
	ReadOnlyVerified         bool                         `json:"read_only_verified"`
	ObservedMigration        int                          `json:"observed_migration"`
	ExpectedMigration        int                          `json:"expected_migration"`
	UnappliedMigrationsCount int                          `json:"unapplied_migrations_count"`
	BlockSchemaInstalled     bool                         `json:"block_schema_installed"`
	StoreBlockSchemaVersion  int                          `json:"store_block_schema_version"`
	BuiltRendererVersion     int                          `json:"built_renderer_version"`
	DocumentsRequested       int                          `json:"documents_requested"`
	DocumentsClassified      int                          `json:"documents_classified"`
	DocumentsMissing         int                          `json:"documents_missing"`
	DocumentsPartialOrFailed int                          `json:"documents_partial_or_failed"`
	RawTextAndErrorsPolicy   string                       `json:"raw_text_and_errors_policy"`
	Bounds                   OwedClassifierBounds         `json:"bounds"`
	Documents                []OwedDocumentClassification `json:"documents"`
}

// OwedClassifierBounds records the actual numeric limits enforced by the run.
type OwedClassifierBounds struct {
	MaxDocuments             int   `json:"max_documents"`
	LockTimeoutMS            int64 `json:"lock_timeout_ms"`
	StatementTimeoutMS       int64 `json:"statement_timeout_ms"`
	QueryTimeoutSeconds      int   `json:"query_timeout_seconds"`
	PerDocHardTimeoutSeconds int   `json:"per_doc_hard_timeout_seconds"`
	TotalHardTimeoutSeconds  int   `json:"total_hard_timeout_seconds"`
	KillGraceSeconds         int   `json:"kill_grace_seconds"`
	FoldBufferBytes          int64 `json:"fold_buffer_bytes"`
	MaxUpdateBytes           int64 `json:"max_update_bytes"`
	MaxOutputBytes           int   `json:"max_output_bytes"`
}

// OwedDocumentClassification is the closed per-document metadata classification.
type OwedDocumentClassification struct {
	ArtifactID string `json:"artifact_id"`
	Status     string `json:"status"`

	// Snapshot SQL metadata (single REPEATABLE READ READ ONLY transaction)
	ArtifactExists                    bool   `json:"artifact_exists"`
	ArtifactKind                      string `json:"artifact_kind"`
	HasIssueOwner                     bool   `json:"has_issue_owner"`
	HasProjectOwner                   bool   `json:"has_project_owner"`
	Retired                           bool   `json:"retired"`
	BlockVersionRowExists             bool   `json:"block_version_row_exists"`
	IndexedVersion                    *int   `json:"indexed_version"`
	StoreVersion                      *int   `json:"store_version"`
	StoreOwed                         bool   `json:"store_owed"`
	SettlementPending                 bool   `json:"settlement_pending"`
	HasPruneCheckpoint                bool   `json:"has_prune_checkpoint"`
	PruneCeiling                      *int64 `json:"prune_ceiling"`
	VersionCount                      int    `json:"version_count"`
	HasLatestMarkdownVersion          bool   `json:"has_latest_markdown_version"`
	LatestVersion                     *int   `json:"latest_version"`
	LatestMarkdownBytes               *int   `json:"latest_markdown_bytes"`
	LatestContentIsNull               *bool  `json:"latest_content_is_null"`
	LatestRendererVersion             *int   `json:"latest_renderer_version"`
	LatestDocUpdateVersion            *int64 `json:"latest_doc_update_version"`
	LatestRecordedHeadVersion         *int64 `json:"latest_recorded_head_version"`
	LatestRecordedDocUpdateRowPresent *bool  `json:"latest_recorded_doc_update_row_present"`
	LatestRecordedDocUpdateRowMatches *bool  `json:"latest_recorded_doc_update_row_matches_stamp"`

	// Real state metadata (from doc_updates via readStoredLog)
	StateHeadVersion                  int64  `json:"state_head_version"`
	StateUpdateRowCount               int    `json:"state_update_row_count"`
	StateUpdateTotalBytes             int64  `json:"state_update_total_bytes"`
	StateMaxUpdateVersion             int64  `json:"state_max_update_version"`
	StateUpdatesAboveHead             int    `json:"state_updates_above_head"`
	StateUpdatesAfterDocUpdateVersion *int   `json:"state_updates_after_doc_update_version"`
	StateContentUpdatesAfterDocUpdate *int   `json:"state_content_updates_after_doc_update_version"`
	VersionStateHeadRelation          string `json:"version_state_head_relation"`
	RecordedHeadRelation              string `json:"recorded_head_relation"`

	// Real de491400 fold and render path (documentThrough -> foldLoaded)
	FoldStatus         string `json:"fold_status"`
	FoldFallbackMerged bool   `json:"fold_fallback_to_merged"`
	StateReadStatus    string `json:"state_read_status"`
	HasState           bool   `json:"has_state"`
	LiveMarkdownBytes  *int   `json:"live_markdown_bytes"`
	LiveBlockCount     *int   `json:"live_block_count"`

	// Exact de491400 holdsRendering decomposition
	BuiltRendererVersion  int    `json:"built_renderer_version"`
	ByteEqual             *bool  `json:"byte_equal"`
	SameRenderingDirect   *bool  `json:"same_rendering_direct"`
	OtherRenderer         *bool  `json:"other_renderer"`
	HoldsRendering        *bool  `json:"holds_rendering"`
	ReadbackParseStatus   string `json:"readback_parse_status"`
	ReadbackRenderStatus  string `json:"readback_render_status"`
	ReadbackSameRendering *bool  `json:"readback_same_rendering"`
	ReadbackByteEqLive    *bool  `json:"readback_byte_equal_to_live"`
	ReadbackByteEqStored  *bool  `json:"readback_byte_equal_to_stored"`
	ReadbackMarkdownBytes *int   `json:"readback_markdown_bytes"`

	// Live re-render symmetry check (distinguishes renderer readback asymmetry from content divergence)
	LiveRerenderParseStatus    string `json:"live_rerender_parse_status"`
	LiveRerenderRenderStatus   string `json:"live_rerender_render_status"`
	ReadbackEqualsLiveRerender *bool  `json:"readback_equals_live_rerender"`

	// Purely numeric + static-enum structural summary (zero text/body/attribute values)
	StoredLineCount             *int   `json:"stored_line_count"`
	LiveLineCount               *int   `json:"live_line_count"`
	ReadbackLineCount           *int   `json:"readback_line_count"`
	StoredTrailingLFCount       *int   `json:"stored_trailing_lf_count"`
	LiveTrailingLFCount         *int   `json:"live_trailing_lf_count"`
	ReadbackTrailingLFCount     *int   `json:"readback_trailing_lf_count"`
	FirstDiffByteStoredVsLive   *int   `json:"first_diff_byte_stored_vs_live"`
	FirstDiffByteReadbackVsLive *int   `json:"first_diff_byte_readback_vs_live"`
	LiveTopBlockCount           *int   `json:"live_top_block_count"`
	ReadbackTopBlockCount       *int   `json:"readback_top_block_count"`
	LiveTotalNodeCount          *int   `json:"live_total_node_count"`
	ReadbackTotalNodeCount      *int   `json:"readback_total_node_count"`
	FirstDiffTopBlockIndex      *int   `json:"first_diff_top_block_index"`
	FirstDiffLiveNodeType       string `json:"first_diff_live_node_type"`
	FirstDiffReadbackNodeType   string `json:"first_diff_readback_node_type"`
	LiveHeadingCount            *int   `json:"live_heading_count"`
	ReadbackHeadingCount        *int   `json:"readback_heading_count"`
	LiveHardBreakCount          *int   `json:"live_hard_break_count"`
	ReadbackHardBreakCount      *int   `json:"readback_hard_break_count"`
	LiveTableCount              *int   `json:"live_table_count"`
	ReadbackTableCount          *int   `json:"readback_table_count"`
	LiveTypedBlockCount         *int   `json:"live_typed_block_count"`
	ReadbackTypedBlockCount     *int   `json:"readback_typed_block_count"`
}

// OwedSnapshotInput is a single-snapshot document state handed to ClassifyOwedSnapshot.
type OwedSnapshotInput struct {
	ArtifactExists                    bool
	ArtifactKindRaw                   string
	HasIssueOwner                     bool
	HasProjectOwner                   bool
	Retired                           bool
	BlockVersionRowExists             bool
	IndexedVersion                    *int
	StoreVersion                      *int
	StoreOwed                         bool
	SettlementPending                 bool
	HasPruneCheckpoint                bool
	PruneCeiling                      *int64
	VersionCount                      int
	HasLatestMarkdownVersion          bool
	LatestVersion                     *int
	StoredMarkdown                    string
	LatestContentIsNull               *bool
	LatestRendererVersion             *int
	LatestDocUpdateVersion            *int64
	LatestRecordedHeadVersion         *int64
	LatestRecordedDocUpdateRow        *string
	StateStamp                        DocumentStamp
	StateUpdateRowCount               int
	StateUpdateTotalBytes             int64
	StateMaxUpdateVersion             int64
	StateUpdatesAboveHead             int
	StateUpdatesAfterDocUpdateVersion *int
	StateContentUpdatesAfterDocUpdate *int
	Updates                           updateSource
	FoldStatusOverride                string
}

// IsAllowedOwedArtifactID reports whether id is one of the four recorded cc2mc IDs.
func IsAllowedOwedArtifactID(id string) bool {
	for _, allowed := range OwedClassifierAllowedIDs {
		if id == allowed {
			return true
		}
	}
	return false
}

// NewOwedClassificationReport initializes a report from verified preflight results and options.
func NewOwedClassificationReport(pre OwedClassifierPreflight, requested int, opts OwedClassifierOptions) OwedClassificationReport {
	expectedMigration := opts.ExpectedMigration
	if expectedMigration == 0 {
		expectedMigration = OwedClassifierExpectedMigration
	}
	maxUpdateBytes := opts.MaxUpdateBytes
	if maxUpdateBytes <= 0 {
		maxUpdateBytes = OwedClassifierMaxUpdateBytes
	}
	perDocSec := int(OwedClassifierPerDocHardTimeout.Seconds())
	if opts.PerDocHardTimeout > 0 {
		perDocSec = max(1, int((opts.PerDocHardTimeout+time.Second-1)/time.Second))
	}
	totalSec := int(OwedClassifierTotalHardTimeout.Seconds())
	if opts.TotalHardTimeout > 0 {
		totalSec = max(1, int((opts.TotalHardTimeout+time.Second-1)/time.Second))
	}
	obsDB := pre.ObservedDatabase
	if obsDB == "" {
		obsDB = "withheld"
	}
	dbState := pre.DatabaseState
	if dbState == "" {
		dbState = "unverified"
	}
	status := pre.Status
	if status == "" {
		status = "ok"
	}
	return OwedClassificationReport{
		Record:                   "owed-document-classification",
		RecordedAt:               time.Now().UTC().Format(time.RFC3339),
		Status:                   status,
		PinnedBaseCommit:         OwedClassifierPinnedBaseCommit,
		ClassifierPatchSHA256:    sanitizeHex64OrUnknown(opts.ClassifierPatchSHA256),
		SeedDumpSHA256:           sanitizeHex64OrUnknown(opts.SeedDumpSHA256),
		DatabaseState:            dbState,
		DatabaseNameVerified:     pre.DatabaseNameVerified,
		ObservedDatabase:         obsDB,
		ReadOnlyVerified:         pre.ReadOnlyVerified,
		ObservedMigration:        pre.ObservedMigration,
		ExpectedMigration:        expectedMigration,
		UnappliedMigrationsCount: pre.UnappliedMigrationsCount,
		BlockSchemaInstalled:     pre.BlockSchemaInstalled,
		StoreBlockSchemaVersion:  pre.StoreBlockSchemaVersion,
		BuiltRendererVersion:     pmdoc.RendererVersion,
		DocumentsRequested:       requested,
		RawTextAndErrorsPolicy:   "withheld-by-policy",
		Bounds: OwedClassifierBounds{
			MaxDocuments:             OwedClassifierMaxDocuments,
			LockTimeoutMS:            OwedClassifierLockTimeout.Milliseconds(),
			StatementTimeoutMS:       OwedClassifierStatementTimeout.Milliseconds(),
			QueryTimeoutSeconds:      int(OwedClassifierQueryTimeout.Seconds()),
			PerDocHardTimeoutSeconds: perDocSec,
			TotalHardTimeoutSeconds:  totalSec,
			KillGraceSeconds:         OwedClassifierKillGraceSeconds,
			FoldBufferBytes:          foldBufferBytes,
			MaxUpdateBytes:           maxUpdateBytes,
			MaxOutputBytes:           OwedClassifierMaxOutputBytes,
		},
		Documents: make([]OwedDocumentClassification, 0, OwedClassifierMaxDocuments),
	}
}

// EmptyOwedDocumentClassification creates a safe fixed-status entry (for example after an OS
// process kill on per_document_deadline_exceeded or worker failure).
func EmptyOwedDocumentClassification(artifactID, status string) OwedDocumentClassification {
	if !IsAllowedOwedArtifactID(artifactID) {
		return emptyClassification("unexpected_artifact_id_refused", "unexpected_artifact_id_refused")
	}
	return emptyClassification(artifactID, status)
}

// PreflightOwedClassifierDB verifies read-only session enforcement, exact current_database(),
// exact migration 20261210003352 with zero unapplied migrations, and optionally reads/installs
// the store block schema (read-only). It performs zero writes.
func PreflightOwedClassifierDB(ctx context.Context, conn *pgx.Conn, opts OwedClassifierOptions) OwedClassifierPreflight {
	expectedMigration := opts.ExpectedMigration
	if expectedMigration == 0 {
		expectedMigration = OwedClassifierExpectedMigration
	}
	expectedDB := opts.ExpectedDatabase
	if expectedDB == "" {
		expectedDB = OwedClassifierDisposableDatabase
	}

	pre := OwedClassifierPreflight{
		Status:            "ok",
		DatabaseState:     "unverified",
		ObservedDatabase:  "withheld",
		ExpectedMigration: expectedMigration,
	}

	checkCtx, cancel := context.WithTimeout(ctx, OwedClassifierQueryTimeout)
	defer cancel()

	tx, err := conn.BeginTx(checkCtx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		pre.Status = classifyDatabaseStatus(err, "db_tx_begin_failed")
		return pre
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	ro, err := pinReadOnlyBounds(checkCtx, tx)
	if err != nil {
		pre.Status = classifyDatabaseStatus(err, "db_session_pin_failed")
		return pre
	}
	if ro != "on" {
		pre.Status = "read_only_not_enforced"
		return pre
	}
	pre.ReadOnlyVerified = true

	var currentDB string
	var maxVersion int
	var recordedCount int
	if err := tx.QueryRow(checkCtx, `select current_database(), coalesce((select max(version) from public.schema_migrations), 0), (select count(*)::int from public.schema_migrations)`).Scan(&currentDB, &maxVersion, &recordedCount); err != nil {
		pre.Status = classifyDatabaseStatus(err, "schema_version_read_failed")
		return pre
	}
	pre.ObservedMigration = maxVersion
	if currentDB != expectedDB {
		pre.Status = "disallowed_database_name"
		return pre
	}
	pre.DatabaseNameVerified = true
	pre.ObservedDatabase = classifyObservedDatabase(currentDB)

	if recordedCount < OwedClassifierExpectedMigrationCount {
		pre.UnappliedMigrationsCount = OwedClassifierExpectedMigrationCount - recordedCount
	}
	if pre.UnappliedMigrationsCount > 0 || maxVersion != expectedMigration {
		pre.Status = "schema_not_migrated"
		return pre
	}
	_ = tx.Rollback(context.Background())

	if !opts.SkipSchemaInstall {
		schemaCtx, cancelSchema := context.WithTimeout(ctx, OwedClassifierQueryTimeout)
		schemaVal, err := schemanodes.Read(schemaCtx, conn)
		cancelSchema()
		if err != nil {
			pre.Status = classifyDatabaseStatus(err, "block_schema_read_failed")
			return pre
		}
		if err := pmdoc.Install(schemaVal); err != nil {
			pre.Status = "block_schema_install_failed"
			return pre
		}
		pre.BlockSchemaInstalled = true
		pre.StoreBlockSchemaVersion = schemaVal.Version
	}

	if currentDB == OwedClassifierDisposableDatabase {
		pre.DatabaseState = "verified_disposable_copy_migrated_to_de491400"
	} else {
		pre.DatabaseState = "verified_synthetic_test_database_at_de491400"
	}
	return pre
}

// ClassifySingleOwedDocument runs PreflightOwedClassifierDB and classifies one allowed artifact ID
// in its own single REPEATABLE READ READ ONLY snapshot. Intended for per-document child worker
// processes killed via SIGKILL by the coordinator if CPU-bound rendering exceeds its hard bound.
func ClassifySingleOwedDocument(ctx context.Context, conn *pgx.Conn, artifactID string, opts OwedClassifierOptions) OwedDocumentClassification {
	if !IsAllowedOwedArtifactID(artifactID) {
		return emptyClassification("unexpected_artifact_id_refused", "unexpected_artifact_id_refused")
	}
	opts.skipEmbeddedMigrationParse = true
	pre := PreflightOwedClassifierDB(ctx, conn, opts)
	if pre.Status != "ok" {
		return emptyClassification(artifactID, pre.Status)
	}
	maxUpdateBytes := opts.MaxUpdateBytes
	if maxUpdateBytes <= 0 {
		maxUpdateBytes = OwedClassifierMaxUpdateBytes
	}
	return classifyOneFromDB(ctx, conn, artifactID, maxUpdateBytes)
}

// ClassifyOwedDocuments runs PreflightOwedClassifierDB and classifies the requested allowed IDs
// in-process. Hard OS-level CPU deadline enforcement is performed by cmd/dispatch-classify-owed-docs
// via isolated per-document child processes (kill and reap), with the outer timeout reaching their group.
func ClassifyOwedDocuments(ctx context.Context, conn *pgx.Conn, ids []string, opts OwedClassifierOptions) OwedClassificationReport {
	if len(ids) == 0 {
		ids = OwedClassifierAllowedIDs[:]
	}
	if len(ids) > OwedClassifierMaxDocuments {
		return NewOwedClassificationReport(OwedClassifierPreflight{Status: "too_many_documents_refused"}, len(ids), opts)
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !IsAllowedOwedArtifactID(id) || seen[id] {
			return NewOwedClassificationReport(OwedClassifierPreflight{Status: "unexpected_artifact_id_refused"}, len(ids), opts)
		}
		seen[id] = true
	}

	totalTimeout := opts.TotalHardTimeout
	if totalTimeout <= 0 {
		totalTimeout = OwedClassifierTotalHardTimeout
	}
	totalCtx, cancelTotal := context.WithTimeout(ctx, totalTimeout)
	defer cancelTotal()

	pre := PreflightOwedClassifierDB(totalCtx, conn, opts)
	report := NewOwedClassificationReport(pre, len(ids), opts)
	if pre.Status != "ok" {
		return report
	}

	maxUpdateBytes := opts.MaxUpdateBytes
	if maxUpdateBytes <= 0 {
		maxUpdateBytes = OwedClassifierMaxUpdateBytes
	}

	for _, id := range ids {
		docClass := classifyOneFromDB(totalCtx, conn, id, maxUpdateBytes)
		AppendOwedDocumentClassification(&report, docClass)
	}
	return report
}

// AppendOwedDocumentClassification appends docClass to report and updates summary counters/status.
func AppendOwedDocumentClassification(report *OwedClassificationReport, docClass OwedDocumentClassification) {
	report.Documents = append(report.Documents, docClass)
	switch docClass.Status {
	case "classified":
		report.DocumentsClassified++
	case "artifact_missing":
		report.DocumentsMissing++
	default:
		report.DocumentsPartialOrFailed++
	}
	if report.Status == "ok" && (report.DocumentsPartialOrFailed > 0 || report.DocumentsMissing > 0) {
		report.Status = "partial"
	}
}

func classifyObservedDatabase(name string) string {
	switch {
	case name == OwedClassifierDisposableDatabase:
		return OwedClassifierDisposableDatabase
	case strings.HasPrefix(name, "classify_synth_"):
		return "synthetic_test_database"
	default:
		return "withheld"
	}
}

func pinReadOnlyBounds(ctx context.Context, tx pgx.Tx) (string, error) {
	var ro string
	err := tx.QueryRow(ctx, `
		select current_setting('transaction_read_only')
		from (select set_config('lock_timeout', $1, true), set_config('statement_timeout', $2, true)) s
	`, fmt.Sprintf("%dms", OwedClassifierLockTimeout.Milliseconds()),
		fmt.Sprintf("%dms", OwedClassifierStatementTimeout.Milliseconds())).Scan(&ro)
	return ro, err
}

func classifyOneFromDB(ctx context.Context, conn *pgx.Conn, artifactID string, maxUpdateBytes int64) (result OwedDocumentClassification) {
	if !IsAllowedOwedArtifactID(artifactID) {
		return emptyClassification("unexpected_artifact_id_refused", "unexpected_artifact_id_refused")
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			result = emptyClassification(artifactID, "partial")
			result.StateReadStatus = "panic"
		}
	}()

	sqlCtx, cancelSQL := context.WithTimeout(ctx, OwedClassifierQueryTimeout)
	defer cancelSQL()

	tx, err := conn.BeginTx(sqlCtx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return emptyClassification(artifactID, classifyDatabaseStatus(err, "db_tx_begin_failed"))
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	ro, err := pinReadOnlyBounds(sqlCtx, tx)
	if err != nil {
		return emptyClassification(artifactID, classifyDatabaseStatus(err, "db_session_pin_failed"))
	}
	if ro != "on" {
		return emptyClassification(artifactID, "read_only_not_enforced")
	}

	var snap OwedSnapshotInput
	var kindRaw *string
	var storedMarkdown *string
	var latestVersion *int
	var contentIsNull *bool
	var docUpdateVersion *int64

	err = tx.QueryRow(sqlCtx, `
		select
			(a.id is not null) as artifact_exists,
			a.kind,
			(a.issue_key is not null) as has_issue_owner,
			(a.project_key is not null) as has_project_owner,
			exists(select 1 from public.artifact_retirements r where r.artifact_id = $1::uuid) as retired,
			(b.artifact_id is not null) as block_version_row_exists,
			b.version as indexed_version,
			b.store_version,
			(b.store_owed_at is not null) as store_owed,
			exists(select 1 from public.doc_settlements_pending p where p.artifact_id = $1::uuid) as settlement_pending,
			(cp.artifact_id is not null) as has_prune_checkpoint,
			cp.ceiling as prune_ceiling,
			(select count(*)::int from public.artifact_versions av where av.artifact_id = $1::uuid) as version_count,
			v.number as latest_version,
			v.markdown as stored_markdown,
			(v.content is null) as latest_content_is_null,
			v.renderer_version,
			v.doc_update_version,
			v.head_version,
			v.doc_update_row
		from (select $1::uuid as id) target
		left join public.artifacts a on a.id = target.id
		left join public.document_block_versions b on b.artifact_id = target.id
		left join public.doc_checkpoints cp on cp.artifact_id = target.id
		left join lateral (
			select number, markdown, content, renderer_version, doc_update_version, head_version, doc_update_row
			from public.artifact_versions
			where artifact_id = target.id and markdown is not null
			order by number desc limit 1
		) v on true
	`, artifactID).Scan(
		&snap.ArtifactExists,
		&kindRaw,
		&snap.HasIssueOwner,
		&snap.HasProjectOwner,
		&snap.Retired,
		&snap.BlockVersionRowExists,
		&snap.IndexedVersion,
		&snap.StoreVersion,
		&snap.StoreOwed,
		&snap.SettlementPending,
		&snap.HasPruneCheckpoint,
		&snap.PruneCeiling,
		&snap.VersionCount,
		&latestVersion,
		&storedMarkdown,
		&contentIsNull,
		&snap.LatestRendererVersion,
		&docUpdateVersion,
		&snap.LatestRecordedHeadVersion,
		&snap.LatestRecordedDocUpdateRow,
	)
	if err != nil {
		return emptyClassification(artifactID, classifyDatabaseStatus(err, "metadata_query_failed"))
	}
	if kindRaw != nil {
		snap.ArtifactKindRaw = *kindRaw
	}
	if latestVersion != nil && storedMarkdown != nil {
		snap.HasLatestMarkdownVersion = true
		snap.LatestVersion = latestVersion
		snap.StoredMarkdown = *storedMarkdown
		snap.LatestContentIsNull = contentIsNull
		snap.LatestDocUpdateVersion = docUpdateVersion
	}

	// Read real document state stamp and counts in the SAME REPEATABLE READ snapshot using de491400's readStoredLog.
	storedLog, err := readStoredLog(sqlCtx, tx, artifactID)
	if err != nil {
		return emptyClassification(artifactID, classifyDatabaseStatus(err, "state_log_query_failed"))
	}
	snap.StateStamp = storedLog.stamp
	snap.StateUpdateRowCount = storedLog.rows
	snap.StateUpdateTotalBytes = storedLog.bytes

	var afterCount, afterContentCount *int
	err = tx.QueryRow(sqlCtx, `
		select
			coalesce(max(version), 0)::bigint,
			count(*) filter (where version > $2)::int,
			case when $3::bigint is null then null else count(*) filter (where version > $3 and version <= $2)::int end,
			case when $3::bigint is null then null else count(*) filter (where version > $3 and version <= $2 and content_changed)::int end
		from public.doc_updates
		where artifact_id = $1::uuid
	`, artifactID, storedLog.stamp.Version, snap.LatestDocUpdateVersion).Scan(
		&snap.StateMaxUpdateVersion,
		&snap.StateUpdatesAboveHead,
		&afterCount,
		&afterContentCount,
	)
	if err != nil {
		return emptyClassification(artifactID, classifyDatabaseStatus(err, "state_counts_query_failed"))
	}
	snap.StateUpdatesAfterDocUpdateVersion = afterCount
	snap.StateContentUpdatesAfterDocUpdate = afterContentCount

	if !snap.ArtifactExists {
		res := ClassifyOwedSnapshot(ctx, artifactID, snap)
		res.Status = "artifact_missing"
		return res
	}

	if storedLog.stamp.Version > 0 {
		if storedLog.bytes > maxUpdateBytes {
			snap.FoldStatusOverride = "state_bytes_over_limit"
			return ClassifyOwedSnapshot(ctx, artifactID, snap)
		}
		head := persistence.Version(storedLog.stamp.Version)
		if storedLog.bytes <= foldBufferBytes {
			updates := make([][]byte, 0, storedLog.rows)
			if err := eachUpdateThrough(sqlCtx, tx, artifactID, head, func(update []byte) error {
				cp := make([]byte, len(update))
				copy(cp, update)
				updates = append(updates, cp)
				return nil
			}); err != nil {
				return emptyClassification(artifactID, classifyDatabaseStatus(err, "state_updates_read_failed"))
			}
			// End read-only tx before folding buffered updates in memory.
			_ = tx.Rollback(context.Background())
			snap.Updates = memoryUpdates(ctx, updates)
			return ClassifyOwedSnapshot(ctx, artifactID, snap)
		}
		// Large log between 32 MiB and 64 MiB: stream inside the same REPEATABLE READ READ ONLY tx.
		snap.Updates = storedUpdates(ctx, tx, artifactID, head)
		return ClassifyOwedSnapshot(ctx, artifactID, snap)
	}

	return ClassifyOwedSnapshot(ctx, artifactID, snap)
}

// ClassifyOwedSnapshot runs de491400's exact fold, render, holdsRendering, and readback checks
// against an already-captured single-snapshot input. Purely in-memory; writes nothing.
//
// Cooperative ctx checks guard each stage boundary; because Go cannot preempt inside a single
// synchronous pmdoc.ParseRendering/pmdoc.Render call, hard wall-time enforcement for CPU-bound
// work is performed by cmd/dispatch-classify-owed-docs killing and reaping the worker.
// Workers inherit the coordinator's process group; the outer timeout includes its kill grace in the total bound.
func ClassifyOwedSnapshot(ctx context.Context, artifactID string, snap OwedSnapshotInput) (out OwedDocumentClassification) {
	if !IsAllowedOwedArtifactID(artifactID) {
		return emptyClassification("unexpected_artifact_id_refused", "unexpected_artifact_id_refused")
	}

	out = OwedDocumentClassification{
		ArtifactID:                        artifactID,
		Status:                            "classified",
		ArtifactExists:                    snap.ArtifactExists,
		ArtifactKind:                      classifyArtifactKind(snap.ArtifactExists, snap.ArtifactKindRaw),
		HasIssueOwner:                     snap.HasIssueOwner,
		HasProjectOwner:                   snap.HasProjectOwner,
		Retired:                           snap.Retired,
		BlockVersionRowExists:             snap.BlockVersionRowExists,
		IndexedVersion:                    snap.IndexedVersion,
		StoreVersion:                      snap.StoreVersion,
		StoreOwed:                         snap.StoreOwed,
		SettlementPending:                 snap.SettlementPending,
		HasPruneCheckpoint:                snap.HasPruneCheckpoint,
		PruneCeiling:                      snap.PruneCeiling,
		VersionCount:                      snap.VersionCount,
		HasLatestMarkdownVersion:          snap.HasLatestMarkdownVersion,
		LatestVersion:                     snap.LatestVersion,
		LatestContentIsNull:               snap.LatestContentIsNull,
		LatestRendererVersion:             snap.LatestRendererVersion,
		LatestDocUpdateVersion:            snap.LatestDocUpdateVersion,
		LatestRecordedHeadVersion:         snap.LatestRecordedHeadVersion,
		StateHeadVersion:                  snap.StateStamp.Version,
		StateUpdateRowCount:               snap.StateUpdateRowCount,
		StateUpdateTotalBytes:             snap.StateUpdateTotalBytes,
		StateMaxUpdateVersion:             snap.StateMaxUpdateVersion,
		StateUpdatesAboveHead:             snap.StateUpdatesAboveHead,
		StateUpdatesAfterDocUpdateVersion: snap.StateUpdatesAfterDocUpdateVersion,
		StateContentUpdatesAfterDocUpdate: snap.StateContentUpdatesAfterDocUpdate,
		VersionStateHeadRelation:          classifyVersionStateRelation(snap.HasLatestMarkdownVersion, snap.LatestDocUpdateVersion, snap.StateStamp.Version),
		RecordedHeadRelation:              classifyRecordedHeadRelation(snap.LatestRecordedHeadVersion, snap.StateStamp.Version),
		FoldStatus:                        "not_attempted",
		StateReadStatus:                   "not_attempted",
		BuiltRendererVersion:              pmdoc.RendererVersion,
		ReadbackParseStatus:               "not_attempted",
		ReadbackRenderStatus:              "not_attempted",
		LiveRerenderParseStatus:           "not_attempted",
		LiveRerenderRenderStatus:          "not_attempted",
		FirstDiffLiveNodeType:             "none",
		FirstDiffReadbackNodeType:         "none",
	}

	defer func() {
		if recovered := recover(); recovered != nil {
			out.Status = "partial"
			out.StateReadStatus = "panic"
		}
	}()

	if snap.HasLatestMarkdownVersion {
		mdBytes := len(snap.StoredMarkdown)
		out.LatestMarkdownBytes = &mdBytes
		storedLines := countLines(snap.StoredMarkdown)
		out.StoredLineCount = &storedLines
		storedLFs := countTrailingLFs(snap.StoredMarkdown)
		out.StoredTrailingLFCount = &storedLFs
		rowPresent := snap.LatestRecordedDocUpdateRow != nil
		out.LatestRecordedDocUpdateRowPresent = &rowPresent
		if snap.LatestRecordedDocUpdateRow != nil && snap.StateStamp.Version > 0 {
			matches := *snap.LatestRecordedDocUpdateRow == snap.StateStamp.Row
			out.LatestRecordedDocUpdateRowMatches = &matches
		}
		other := pmdoc.OtherRenderer(snap.LatestRendererVersion)
		out.OtherRenderer = &other
	}

	if !snap.ArtifactExists {
		out.Status = "artifact_missing"
		return out
	}

	if err := ctx.Err(); err != nil {
		out.Status = classifyDatabaseStatus(err, "context_deadline_exceeded")
		return out
	}

	// Step 1: Fold stored doc_updates using exact de491400 documentThrough.
	var doc *crdt.Doc
	switch {
	case snap.FoldStatusOverride != "":
		out.FoldStatus = snap.FoldStatusOverride
		out.Status = "partial"
		return out
	case snap.StateStamp.Version == 0 || snap.Updates == nil:
		out.FoldStatus = "no_state"
		out.StateReadStatus = "no_state"
		out.HasState = false
	default:
		detector := &misreadDetectHandler{}
		foldedDoc, err := documentThrough(slog.New(detector), artifactID, persistence.Version(snap.StateStamp.Version), snap.Updates, maxUpdateItems)
		out.FoldFallbackMerged = detector.sawMisread
		if err != nil {
			out.FoldStatus = classifyFoldError(err)
			out.StateReadStatus = "fold_failed"
			out.HasState = false
			if out.FoldStatus != "unloadable" {
				out.Status = "partial"
			}
			return out
		}
		if foldedDoc == nil {
			out.FoldStatus = "no_state"
			out.StateReadStatus = "no_state"
			out.HasState = false
		} else {
			out.FoldStatus = "ok"
			doc = foldedDoc
		}
	}

	if err := ctx.Err(); err != nil {
		out.Status = classifyDatabaseStatus(err, "context_deadline_exceeded")
		return out
	}

	// Step 2: Render folded CRDT state using exact de491400 foldLoaded + textWithBlocksAndState fallback.
	var liveMarkdown string
	var liveTree *pmdoc.Node
	if doc != nil {
		fold, _ := foldLoaded(artifactID, LoadedDocument{Doc: doc, Stamp: snap.StateStamp})
		switch {
		case fold.treeErr != nil:
			out.StateReadStatus = classifyStateReadError(fold.treeErr)
			out.HasState = false
		case fold.read != nil:
			out.StateReadStatus = "ok"
			out.HasState = true
			liveMarkdown = fold.read.markdown
			liveTree = fold.tree
			lb := len(fold.read.blocks)
			out.LiveBlockCount = &lb
		case fold.tree != nil:
			md, blocks, err := documentBlocks(fold.tree)
			if err != nil {
				out.StateReadStatus = classifyStateReadError(err)
				out.HasState = false
			} else {
				out.StateReadStatus = "ok"
				out.HasState = true
				liveMarkdown = md
				liveTree = fold.tree
				lb := len(blocks)
				out.LiveBlockCount = &lb
			}
		default:
			out.StateReadStatus = "no_state"
			out.HasState = false
		}
	}

	if out.HasState {
		liveBytes := len(liveMarkdown)
		out.LiveMarkdownBytes = &liveBytes
		liveLines := countLines(liveMarkdown)
		out.LiveLineCount = &liveLines
		liveLFs := countTrailingLFs(liveMarkdown)
		out.LiveTrailingLFCount = &liveLFs
		if liveTree != nil {
			stats := summarizeTree(liveTree)
			out.LiveTopBlockCount = &stats.topBlocks
			out.LiveTotalNodeCount = &stats.totalNodes
			out.LiveHeadingCount = &stats.headings
			out.LiveHardBreakCount = &stats.hardBreaks
			out.LiveTableCount = &stats.tables
			out.LiveTypedBlockCount = &stats.typedBlocks
		}
	}

	if !snap.HasLatestMarkdownVersion {
		return out
	}

	if err := ctx.Err(); err != nil {
		out.Status = classifyDatabaseStatus(err, "context_deadline_exceeded")
		return out
	}

	// Step 3: Exact holdsRendering and readback decomposition.
	if out.HasState {
		byteEq := snap.StoredMarkdown == liveMarkdown
		out.ByteEqual = &byteEq
		sameDirect := pmdoc.SameRendering(snap.StoredMarkdown, liveMarkdown)
		out.SameRenderingDirect = &sameDirect
		holds := holdsRendering(snap.StoredMarkdown, snap.LatestRendererVersion, liveMarkdown)
		out.HoldsRendering = &holds
		out.FirstDiffByteStoredVsLive = firstDiffByte(snap.StoredMarkdown, liveMarkdown)
	}

	if err := ctx.Err(); err != nil {
		out.Status = classifyDatabaseStatus(err, "context_deadline_exceeded")
		return out
	}

	// Always attempt readback decomposition on stored markdown to distinguish parse vs render vs SameRendering.
	parsedTree, parseErr := pmdoc.ParseRendering(snap.StoredMarkdown)
	if parseErr != nil {
		out.ReadbackParseStatus = classifyPMDocError(parseErr)
	} else {
		out.ReadbackParseStatus = "ok"
		rbStats := summarizeTree(parsedTree)
		out.ReadbackTopBlockCount = &rbStats.topBlocks
		out.ReadbackTotalNodeCount = &rbStats.totalNodes
		out.ReadbackHeadingCount = &rbStats.headings
		out.ReadbackHardBreakCount = &rbStats.hardBreaks
		out.ReadbackTableCount = &rbStats.tables
		out.ReadbackTypedBlockCount = &rbStats.typedBlocks

		if err := ctx.Err(); err != nil {
			out.Status = classifyDatabaseStatus(err, "context_deadline_exceeded")
			return out
		}

		again, renderErr := pmdoc.Render(parsedTree)
		if renderErr != nil {
			out.ReadbackRenderStatus = classifyPMDocError(renderErr)
		} else {
			out.ReadbackRenderStatus = "ok"
			rbBytes := len(again)
			out.ReadbackMarkdownBytes = &rbBytes
			rbLines := countLines(again)
			out.ReadbackLineCount = &rbLines
			rbLFs := countTrailingLFs(again)
			out.ReadbackTrailingLFCount = &rbLFs
			eqStored := again == snap.StoredMarkdown
			out.ReadbackByteEqStored = &eqStored

			if out.HasState {
				sameRB := pmdoc.SameRendering(again, liveMarkdown)
				out.ReadbackSameRendering = &sameRB
				eqLive := again == liveMarkdown
				out.ReadbackByteEqLive = &eqLive
				out.FirstDiffByteReadbackVsLive = firstDiffByte(again, liveMarkdown)

				if err := ctx.Err(); err != nil {
					out.Status = classifyDatabaseStatus(err, "context_deadline_exceeded")
					return out
				}

				// Symmetry check: does Parsing+Rendering liveMarkdown agree with readback of stored?
				liveParsed, liveParseErr := pmdoc.ParseRendering(liveMarkdown)
				if liveParseErr != nil {
					out.LiveRerenderParseStatus = classifyPMDocError(liveParseErr)
				} else {
					out.LiveRerenderParseStatus = "ok"
					liveAgain, liveRenderErr := pmdoc.Render(liveParsed)
					if liveRenderErr != nil {
						out.LiveRerenderRenderStatus = classifyPMDocError(liveRenderErr)
					} else {
						out.LiveRerenderRenderStatus = "ok"
						eqRerender := pmdoc.SameRendering(again, liveAgain)
						out.ReadbackEqualsLiveRerender = &eqRerender
					}
				}

				if err := ctx.Err(); err != nil {
					out.Status = classifyDatabaseStatus(err, "context_deadline_exceeded")
					return out
				}

				// Structural top-level block diff (pure index + closed static node-type enum).
				if liveTree != nil && !sameRB {
					idx, liveNT, rbNT := firstDiffTopBlock(liveTree, parsedTree)
					out.FirstDiffTopBlockIndex = idx
					out.FirstDiffLiveNodeType = liveNT
					out.FirstDiffReadbackNodeType = rbNT
				}
			}
		}
	}

	return out
}

func emptyClassification(artifactID, status string) OwedDocumentClassification {
	return OwedDocumentClassification{
		ArtifactID:                artifactID,
		Status:                    status,
		ArtifactKind:              "unavailable",
		VersionStateHeadRelation:  "unavailable",
		RecordedHeadRelation:      "unavailable",
		FoldStatus:                "not_attempted",
		StateReadStatus:           "not_attempted",
		BuiltRendererVersion:      pmdoc.RendererVersion,
		ReadbackParseStatus:       "not_attempted",
		ReadbackRenderStatus:      "not_attempted",
		LiveRerenderParseStatus:   "not_attempted",
		LiveRerenderRenderStatus:  "not_attempted",
		FirstDiffLiveNodeType:     "none",
		FirstDiffReadbackNodeType: "none",
	}
}

type misreadDetectHandler struct {
	sawMisread bool
}

func (h *misreadDetectHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *misreadDetectHandler) Handle(_ context.Context, r slog.Record) error {
	if strings.HasPrefix(r.Message, misreadWarning) {
		h.sawMisread = true
	}
	return nil
}
func (h *misreadDetectHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *misreadDetectHandler) WithGroup(string) slog.Handler      { return h }

type treeSummary struct {
	topBlocks   int
	totalNodes  int
	headings    int
	hardBreaks  int
	tables      int
	typedBlocks int
}

func summarizeTree(root *pmdoc.Node) treeSummary {
	if root == nil {
		return treeSummary{}
	}
	var s treeSummary
	s.topBlocks = len(root.Children)
	var walk func(n *pmdoc.Node)
	walk = func(n *pmdoc.Node) {
		if n == nil {
			return
		}
		s.totalNodes++
		switch n.Type {
		case "heading":
			s.headings++
		case "hardbreak":
			s.hardBreaks++
		case "table":
			s.tables++
		default:
			if isKnownTypedBlockType(n.Type) {
				s.typedBlocks++
			}
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(root)
	return s
}

func firstDiffTopBlock(liveRoot, rbRoot *pmdoc.Node) (*int, string, string) {
	if liveRoot == nil || rbRoot == nil {
		return nil, "none", "none"
	}
	n := len(liveRoot.Children)
	if len(rbRoot.Children) < n {
		n = len(rbRoot.Children)
	}
	for i := range n {
		lm, lerr := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{liveRoot.Children[i]}})
		rm, rerr := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{rbRoot.Children[i]}})
		if lerr != nil || rerr != nil || !pmdoc.SameRendering(lm, rm) {
			idx := i
			return &idx, classifyNodeType(liveRoot.Children[i].Type), classifyNodeType(rbRoot.Children[i].Type)
		}
	}
	if len(liveRoot.Children) != len(rbRoot.Children) {
		idx := n
		lt, rt := "none", "none"
		if n < len(liveRoot.Children) {
			lt = classifyNodeType(liveRoot.Children[n].Type)
		}
		if n < len(rbRoot.Children) {
			rt = classifyNodeType(rbRoot.Children[n].Type)
		}
		return &idx, lt, rt
	}
	return nil, "none", "none"
}

func isKnownTypedBlockType(t string) bool {
	switch t {
	case "ask", "requirement", "check", "decision", "plan_task", "claim", "hypothesis", "finding", "question", "evidence", "option", "callout", "note":
		return true
	default:
		return false
	}
}

func classifyNodeType(t string) string {
	switch t {
	case "":
		return "none"
	case "doc", "paragraph", "heading", "blockquote", "bullet_list", "ordered_list", "list_item",
		"code_block", "hr", "frontmatter", "table", "table_row", "table_cell", "table_header",
		"footnote_definition", "hardbreak", "text":
		return t
	default:
		if isKnownTypedBlockType(t) {
			return "typed_block"
		}
		return "unknown_node_type_withheld"
	}
}

func classifyArtifactKind(exists bool, raw string) string {
	if !exists {
		return "missing"
	}
	switch raw {
	case "doc", "file", "image":
		return raw
	default:
		return "other_withheld"
	}
}

func classifyVersionStateRelation(hasVersion bool, docUpdateVer *int64, stateHead int64) string {
	if !hasVersion || docUpdateVer == nil {
		return "no_version"
	}
	if stateHead == 0 {
		return "no_state"
	}
	switch {
	case stateHead == *docUpdateVer:
		return "equal"
	case stateHead > *docUpdateVer:
		return "state_ahead_of_version"
	default:
		return "state_behind_version"
	}
}

func classifyRecordedHeadRelation(recordedHead *int64, stateHead int64) string {
	if recordedHead == nil {
		return "null_recorded_head"
	}
	if stateHead == 0 {
		return "no_state"
	}
	switch {
	case stateHead == *recordedHead:
		return "equal"
	case stateHead > *recordedHead:
		return "state_ahead_of_recorded_head"
	default:
		return "state_behind_recorded_head"
	}
}

func classifyFoldError(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, ErrDocumentUnloadable):
		return "unloadable"
	case errors.Is(err, context.DeadlineExceeded):
		return "context_deadline_exceeded"
	case errors.Is(err, context.Canceled):
		return "context_canceled"
	default:
		return "other_error"
	}
}

func classifyStateReadError(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, ErrDocNewerContent), errors.Is(err, pmdoc.ErrUnknownElement):
		return "newer_content"
	case errors.Is(err, ErrDocOutsideSchema):
		return "outside_schema"
	case errors.Is(err, ErrDocSchema), errors.Is(err, pmdoc.ErrSchema):
		return "doc_schema"
	case errors.Is(err, ErrDocumentTooLarge), errors.Is(err, pmdoc.ErrTooManyElements):
		return "too_large"
	case errors.Is(err, pmdoc.ErrPanic):
		return "panic"
	default:
		return "other_error"
	}
}

func classifyPMDocError(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, pmdoc.ErrBlockHTML):
		return "err_block_html"
	case errors.Is(err, pmdoc.ErrTablePadding):
		return "err_table_padding"
	case errors.Is(err, pmdoc.ErrUnknownElement):
		return "err_unknown_element"
	case errors.Is(err, pmdoc.ErrTooManyElements):
		return "err_too_many_elements"
	case errors.Is(err, pmdoc.ErrMisreadRendering):
		return "err_misread_rendering"
	case errors.Is(err, pmdoc.ErrRenderingRefused):
		return "err_rendering_refused"
	case errors.Is(err, pmdoc.ErrSchema):
		return "err_schema"
	case errors.Is(err, pmdoc.ErrPanic):
		return "err_panic"
	default:
		return "other_error"
	}
}

func classifyDatabaseStatus(err error, fallback string) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "context_deadline_exceeded"
	case errors.Is(err, context.Canceled):
		return "context_canceled"
	default:
		return fallback
	}
}

func countLines(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(s, "\n") + 1
}

func countTrailingLFs(s string) int {
	n := 0
	for i := len(s) - 1; i >= 0 && s[i] == '\n'; i-- {
		n++
	}
	return n
}

func firstDiffByte(a, b string) *int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	for i := range n {
		if a[i] != b[i] {
			idx := i
			return &idx
		}
	}
	if len(a) != len(b) {
		idx := n
		return &idx
	}
	return nil
}

func sanitizeHex64OrUnknown(s string) string {
	if isLowerHex(s, 64) {
		return s
	}
	return "not_provided"
}

func isLowerHex(s string, wantLen int) bool {
	if len(s) != wantLen {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

var allowedDocFieldSpec = map[string]string{
	"artifact_id":                                    "allowed_uuid",
	"status":                                         "enum:classified,artifact_missing,partial,per_document_deadline_exceeded,worker_process_failed,worker_output_withheld,unexpected_artifact_id_refused,disallowed_database_name,read_only_not_enforced,schema_not_migrated,db_tx_begin_failed,db_session_pin_failed,schema_version_read_failed,schema_version_check_failed,block_schema_read_failed,block_schema_install_failed,metadata_query_failed,state_log_query_failed,state_counts_query_failed,state_updates_read_failed,context_deadline_exceeded,context_canceled",
	"artifact_exists":                                "bool",
	"artifact_kind":                                  "enum:doc,file,image,other_withheld,missing,unavailable",
	"has_issue_owner":                                "bool",
	"has_project_owner":                              "bool",
	"retired":                                        "bool",
	"block_version_row_exists":                       "bool",
	"indexed_version":                                "opt_int",
	"store_version":                                  "opt_int",
	"store_owed":                                     "bool",
	"settlement_pending":                             "bool",
	"has_prune_checkpoint":                           "bool",
	"prune_ceiling":                                  "opt_int",
	"version_count":                                  "int",
	"has_latest_markdown_version":                    "bool",
	"latest_version":                                 "opt_int",
	"latest_markdown_bytes":                          "opt_int",
	"latest_content_is_null":                         "opt_bool",
	"latest_renderer_version":                        "opt_int",
	"latest_doc_update_version":                      "opt_int",
	"latest_recorded_head_version":                   "opt_int",
	"latest_recorded_doc_update_row_present":         "opt_bool",
	"latest_recorded_doc_update_row_matches_stamp":   "opt_bool",
	"state_head_version":                             "int",
	"state_update_row_count":                         "int",
	"state_update_total_bytes":                       "int",
	"state_max_update_version":                       "int",
	"state_updates_above_head":                       "int",
	"state_updates_after_doc_update_version":         "opt_int",
	"state_content_updates_after_doc_update_version": "opt_int",
	"version_state_head_relation":                    "enum:no_version,no_state,equal,state_ahead_of_version,state_behind_version,unavailable",
	"recorded_head_relation":                         "enum:null_recorded_head,no_state,equal,state_ahead_of_recorded_head,state_behind_recorded_head,unavailable",
	"fold_status":                                    "enum:not_attempted,ok,no_state,unloadable,state_bytes_over_limit,context_deadline_exceeded,context_canceled,other_error",
	"fold_fallback_to_merged":                        "bool",
	"state_read_status":                              "enum:not_attempted,ok,no_state,fold_failed,newer_content,outside_schema,doc_schema,too_large,panic,other_error",
	"has_state":                                      "bool",
	"live_markdown_bytes":                            "opt_int",
	"live_block_count":                               "opt_int",
	"built_renderer_version":                         "int",
	"byte_equal":                                     "opt_bool",
	"same_rendering_direct":                          "opt_bool",
	"other_renderer":                                 "opt_bool",
	"holds_rendering":                                "opt_bool",
	"readback_parse_status":                          "enum:not_attempted,ok,err_block_html,err_table_padding,err_unknown_element,err_too_many_elements,err_misread_rendering,err_rendering_refused,err_schema,err_panic,other_error",
	"readback_render_status":                         "enum:not_attempted,ok,err_block_html,err_table_padding,err_unknown_element,err_too_many_elements,err_misread_rendering,err_rendering_refused,err_schema,err_panic,other_error",
	"readback_same_rendering":                        "opt_bool",
	"readback_byte_equal_to_live":                    "opt_bool",
	"readback_byte_equal_to_stored":                  "opt_bool",
	"readback_markdown_bytes":                        "opt_int",
	"live_rerender_parse_status":                     "enum:not_attempted,ok,err_block_html,err_table_padding,err_unknown_element,err_too_many_elements,err_misread_rendering,err_rendering_refused,err_schema,err_panic,other_error",
	"live_rerender_render_status":                    "enum:not_attempted,ok,err_block_html,err_table_padding,err_unknown_element,err_too_many_elements,err_misread_rendering,err_rendering_refused,err_schema,err_panic,other_error",
	"readback_equals_live_rerender":                  "opt_bool",
	"stored_line_count":                              "opt_int",
	"live_line_count":                                "opt_int",
	"readback_line_count":                            "opt_int",
	"stored_trailing_lf_count":                       "opt_int",
	"live_trailing_lf_count":                         "opt_int",
	"readback_trailing_lf_count":                     "opt_int",
	"first_diff_byte_stored_vs_live":                 "opt_int",
	"first_diff_byte_readback_vs_live":               "opt_int",
	"live_top_block_count":                           "opt_int",
	"readback_top_block_count":                       "opt_int",
	"live_total_node_count":                          "opt_int",
	"readback_total_node_count":                      "opt_int",
	"first_diff_top_block_index":                     "opt_int",
	"first_diff_live_node_type":                      "enum:none,doc,paragraph,heading,blockquote,bullet_list,ordered_list,list_item,code_block,hr,frontmatter,table,table_row,table_cell,table_header,footnote_definition,hardbreak,text,typed_block,unknown_node_type_withheld",
	"first_diff_readback_node_type":                  "enum:none,doc,paragraph,heading,blockquote,bullet_list,ordered_list,list_item,code_block,hr,frontmatter,table,table_row,table_cell,table_header,footnote_definition,hardbreak,text,typed_block,unknown_node_type_withheld",
	"live_heading_count":                             "opt_int",
	"readback_heading_count":                         "opt_int",
	"live_hard_break_count":                          "opt_int",
	"readback_hard_break_count":                      "opt_int",
	"live_table_count":                               "opt_int",
	"readback_table_count":                           "opt_int",
	"live_typed_block_count":                         "opt_int",
	"readback_typed_block_count":                     "opt_int",
}

// ValidateOwedDocumentClassification validates a single serialized OwedDocumentClassification JSON.
func ValidateOwedDocumentClassification(raw []byte) error {
	if len(raw) == 0 || len(raw) > OwedClassifierMaxOutputBytes {
		return errors.New("document classification size out of bounds")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var docObj map[string]any
	if err := dec.Decode(&docObj); err != nil {
		return errors.New("document classification json decode failed")
	}
	return validateExactObject(docObj, allowedDocFieldSpec)
}

// ValidateOwedClassificationReport parses marshaled JSON back into generic maps and refuses
// any unrecognized key, unexpected type, unapproved UUID, arbitrary string, or oversized output.
func ValidateOwedClassificationReport(raw []byte) error {
	if len(raw) == 0 || len(raw) > OwedClassifierMaxOutputBytes {
		return errors.New("report size out of bounds")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var root map[string]any
	if err := dec.Decode(&root); err != nil {
		return errors.New("report json decode failed")
	}
	allowedTop := map[string]string{
		"record":                      "const:owed-document-classification",
		"recorded_at":                 "rfc3339",
		"status":                      "enum:ok,partial,too_many_documents_refused,unexpected_artifact_id_refused,disallowed_database_name,read_only_not_enforced,schema_not_migrated,db_tx_begin_failed,db_session_pin_failed,schema_version_read_failed,schema_version_check_failed,block_schema_read_failed,block_schema_install_failed,context_deadline_exceeded,context_canceled",
		"pinned_base_commit":          "const:" + OwedClassifierPinnedBaseCommit,
		"classifier_patch_sha256":     "hex64_or_not_provided",
		"seed_dump_sha256":            "hex64_or_not_provided",
		"database_state":              "enum:unverified,verified_disposable_copy_migrated_to_de491400,verified_synthetic_test_database_at_de491400",
		"database_name_verified":      "bool",
		"observed_database":           "enum:dispatch_replay_classify_de491400,synthetic_test_database,withheld",
		"read_only_verified":          "bool",
		"observed_migration":          "int",
		"expected_migration":          "int",
		"unapplied_migrations_count":  "int",
		"block_schema_installed":      "bool",
		"store_block_schema_version":  "int",
		"built_renderer_version":      "int",
		"documents_requested":         "int",
		"documents_classified":        "int",
		"documents_missing":           "int",
		"documents_partial_or_failed": "int",
		"raw_text_and_errors_policy":  "const:withheld-by-policy",
		"bounds":                      "bounds",
		"documents":                   "documents",
	}
	if err := validateExactObject(root, allowedTop); err != nil {
		return err
	}
	boundsObj, ok := root["bounds"].(map[string]any)
	if !ok {
		return errors.New("bounds not object")
	}
	allowedBounds := map[string]string{
		"max_documents":                "int",
		"lock_timeout_ms":              "int",
		"statement_timeout_ms":         "int",
		"query_timeout_seconds":        "int",
		"per_doc_hard_timeout_seconds": "int",
		"total_hard_timeout_seconds":   "int",
		"kill_grace_seconds":           "int",
		"fold_buffer_bytes":            "int",
		"max_update_bytes":             "int",
		"max_output_bytes":             "int",
	}
	if err := validateExactObject(boundsObj, allowedBounds); err != nil {
		return err
	}
	docsList, ok := root["documents"].([]any)
	if !ok || len(docsList) > OwedClassifierMaxDocuments {
		return errors.New("documents list invalid")
	}
	for _, item := range docsList {
		docObj, ok := item.(map[string]any)
		if !ok {
			return errors.New("document entry not object")
		}
		if err := validateExactObject(docObj, allowedDocFieldSpec); err != nil {
			return err
		}
	}
	return nil
}

func validateExactObject(obj map[string]any, spec map[string]string) error {
	if len(obj) != len(spec) {
		return errors.New("unexpected or missing keys")
	}
	for k, rule := range spec {
		val, exists := obj[k]
		if !exists {
			return errors.New("missing key")
		}
		if err := validateValue(val, rule); err != nil {
			return err
		}
	}
	return nil
}

func validateValue(val any, rule string) error {
	switch {
	case rule == "bounds" || rule == "documents":
		return nil
	case rule == "bool":
		_, ok := val.(bool)
		if !ok {
			return errors.New("expected bool")
		}
		return nil
	case rule == "opt_bool":
		if val == nil {
			return nil
		}
		_, ok := val.(bool)
		if !ok {
			return errors.New("expected optional bool")
		}
		return nil
	case rule == "int":
		n, ok := val.(json.Number)
		if !ok {
			return errors.New("expected int")
		}
		if _, err := n.Int64(); err != nil {
			return errors.New("non-integer number")
		}
		return nil
	case rule == "opt_int":
		if val == nil {
			return nil
		}
		n, ok := val.(json.Number)
		if !ok {
			return errors.New("expected optional int")
		}
		if _, err := n.Int64(); err != nil {
			return errors.New("non-integer optional number")
		}
		return nil
	case rule == "rfc3339":
		s, ok := val.(string)
		if !ok {
			return errors.New("expected timestamp")
		}
		if _, err := time.Parse(time.RFC3339, s); err != nil {
			return errors.New("invalid timestamp")
		}
		return nil
	case rule == "allowed_uuid":
		s, ok := val.(string)
		if !ok || !IsAllowedOwedArtifactID(s) {
			return errors.New("disallowed artifact id")
		}
		return nil
	case rule == "hex64_or_not_provided":
		s, ok := val.(string)
		if !ok || (s != "not_provided" && !isLowerHex(s, 64)) {
			return errors.New("invalid hex64")
		}
		return nil
	case strings.HasPrefix(rule, "const:"):
		want := strings.TrimPrefix(rule, "const:")
		s, ok := val.(string)
		if !ok || s != want {
			return errors.New("const mismatch")
		}
		return nil
	case strings.HasPrefix(rule, "enum:"):
		s, ok := val.(string)
		if !ok {
			return errors.New("expected enum string")
		}
		for _, opt := range strings.Split(strings.TrimPrefix(rule, "enum:"), ",") {
			if s == opt {
				return nil
			}
		}
		return errors.New("unexpected enum value")
	default:
		return errors.New("unknown validation rule")
	}
}

// EncodeSyntheticMarkdownUpdateForDiag encodes a synthetic markdown document into a CRDT update
// for isolated classifier tests.
func EncodeSyntheticMarkdownUpdateForDiag(markdown string) ([]byte, error) {
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		return nil, err
	}
	return encodeDocumentTree(tree)
}

// OwedClassifierFoldBufferBytes returns de491400's foldBufferBytes constant for report bounds.
func OwedClassifierFoldBufferBytes() int64 { return foldBufferBytes }

// NewSyntheticUpdatesForDiag wraps in-memory synthetic updates for ClassifyOwedSnapshot tests.
func NewSyntheticUpdatesForDiag(ctx context.Context, updates [][]byte) updateSource {
	return memoryUpdates(ctx, updates)
}
