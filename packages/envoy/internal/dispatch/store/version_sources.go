package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// version_sources.go holds the capture records of a document version: its source
// (artifact_version_sources) and the terminal classification of a version whose input no route
// recovered (version_source_classifications). Migration 20261214090207 says what each column
// holds, and 20261214090324 how long a row lives. A record holds encoded bytes: the store decodes
// no tree.

// ErrMalformedCaptureRecord is wrapped by each read of a capture record whose stored row breaks
// what its kind means, so a reader gets an error and never a record made up from such a row.
var ErrMalformedCaptureRecord = errors.New("malformed capture record")

func malformed(record, fault string, args ...any) error {
	return fmt.Errorf("%w: %s: %s", ErrMalformedCaptureRecord, record, fmt.Sprintf(fault, args...))
}

// SourceBasis is how a version's source was captured or recovered.
type SourceBasis string

const (
	// SourceWritten is the native tree its writer wrote: the one full-id input.
	SourceWritten SourceBasis = "written"
	// SourceAuthDirectCut is a native tree rebuilt through the version's cursor and proved against
	// its stamp, which compares as content and is never full-id input.
	SourceAuthDirectCut SourceBasis = "auth_direct_cut"
	// SourceUploadPositiveOrigin is the qualified reading of a committed upload's own bytes, a
	// byte-derived source apart from the native ones.
	SourceUploadPositiveOrigin SourceBasis = "upload_positive_origin"
)

// SourceBases are the bases artifact_version_sources stores.
var SourceBases = []SourceBasis{SourceWritten, SourceAuthDirectCut, SourceUploadPositiveOrigin}

// VersionSource is the captured input of one Markdown version.
type VersionSource struct {
	ArtifactID            string
	VersionNumber         int
	MarkdownSHA256        [32]byte
	CodecRevision         int
	SourceBytes           []byte
	ContentDigest         [32]byte
	ContentRevisionP      int
	ContentRevisionS      int
	Basis                 SourceBasis
	RecordingBuild        string
	InsertTxID            uint64          // read back; the insert takes pg_current_xact_id()
	OriginalUploadBytes   []byte          // exactly for SourceUploadPositiveOrigin
	QualificationEvidence json.RawMessage // required for every basis but SourceWritten
}

// QueueVersionSource queues the source's insert on b, so it commits with the version insert queued
// before it on the same batch, in queued and in immediate mode alike. inserted, unless nil, is
// handed the insert's own time once it has run, which the statement reads on the server: from its
// start to its row and index entries written, before its end-of-statement and commit-time checks.
// The client cannot time it, since a batch's results are read only once all of its statements
// have run (WriteBatch).
func QueueVersionSource(b *WriteBatch, src VersionSource, inserted func(took time.Duration)) {
	queued := b.Queue("record the version's source", `
		insert into artifact_version_sources (artifact_id, version_number, markdown_sha256, codec_revision,
			source_bytes, content_digest, content_revision_p, content_revision_s, basis, recording_build,
			original_upload_bytes, qualification_evidence)
		values ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		returning (extract(epoch from clock_timestamp() - statement_timestamp()) * 1000000)::bigint`,
		src.ArtifactID, src.VersionNumber, src.MarkdownSHA256[:], src.CodecRevision, src.SourceBytes,
		src.ContentDigest[:], src.ContentRevisionP, src.ContentRevisionS, string(src.Basis), src.RecordingBuild,
		src.OriginalUploadBytes, src.QualificationEvidence)
	queued.QueryRow(func(row pgx.Row) error {
		var micros int64
		if err := row.Scan(&micros); err != nil {
			return err
		}
		if inserted != nil {
			inserted(time.Duration(micros) * time.Microsecond)
		}
		return nil
	})
}

// ReadVersionSource reads the source of version of artifactID: false means no row; a malformed row
// is an error, never a fabricated source.
func ReadVersionSource(ctx context.Context, q Queryer, artifactID string, version int) (VersionSource, bool, error) {
	src := VersionSource{ArtifactID: artifactID, VersionNumber: version}
	var markdown, digest, evidence []byte
	var basis string
	err := q.QueryRow(ctx, `
		select markdown_sha256, codec_revision, source_bytes, content_digest, content_revision_p, content_revision_s,
			basis, recording_build, insert_txid, original_upload_bytes, qualification_evidence
		from artifact_version_sources where artifact_id = $1::uuid and version_number = $2`, artifactID, version).
		Scan(&markdown, &src.CodecRevision, &src.SourceBytes, &digest, &src.ContentRevisionP, &src.ContentRevisionS,
			&basis, &src.RecordingBuild, &src.InsertTxID, &src.OriginalUploadBytes, &evidence)
	if errors.Is(err, pgx.ErrNoRows) {
		return VersionSource{}, false, nil
	}
	if err != nil {
		return VersionSource{}, false, fmt.Errorf("read the source of version %d of %s: %w", version, artifactID, err)
	}
	record := fmt.Sprintf("the source of version %d of %s", version, artifactID)
	var ok bool
	if src.MarkdownSHA256, ok = sum32(markdown); !ok {
		return VersionSource{}, false, malformed(record, "its Markdown hash holds %d bytes", len(markdown))
	}
	if src.ContentDigest, ok = sum32(digest); !ok {
		return VersionSource{}, false, malformed(record, "its content digest holds %d bytes", len(digest))
	}
	src.Basis = SourceBasis(basis)
	if evidence != nil {
		src.QualificationEvidence = json.RawMessage(evidence)
	}
	if fault := src.fault(); fault != "" {
		return VersionSource{}, false, malformed(record, "%s", fault)
	}
	return src, true, nil
}

// fault is what src breaks of what a source means, or "" for a well-formed source.
func (src VersionSource) fault() string {
	switch {
	case src.CodecRevision < 1 || src.ContentRevisionP < 1 || src.ContentRevisionS < 1:
		return fmt.Sprintf("codec revision %d and content revision (%d, %d)", src.CodecRevision, src.ContentRevisionP, src.ContentRevisionS)
	case len(src.SourceBytes) == 0:
		return "it holds no source bytes"
	case src.RecordingBuild == "":
		return "it names no recording build"
	case src.QualificationEvidence != nil && !isJSONObject(src.QualificationEvidence):
		return "its qualification evidence is no JSON object"
	}
	switch src.Basis {
	case SourceWritten:
		if src.OriginalUploadBytes != nil || src.QualificationEvidence != nil {
			return "a written source holds upload bytes or qualification evidence"
		}
	case SourceAuthDirectCut:
		if src.OriginalUploadBytes != nil || src.QualificationEvidence == nil {
			return "an auth_direct_cut source holds upload bytes or lacks its qualification evidence"
		}
	case SourceUploadPositiveOrigin:
		if src.OriginalUploadBytes == nil || src.QualificationEvidence == nil {
			return "an upload_positive_origin source lacks its upload bytes or its qualification evidence"
		}
	default:
		return fmt.Sprintf("basis %q", src.Basis)
	}
	return ""
}

// ClassificationBucket is when a classified version was written: before the capture's migration,
// or after it by an earlier build, which captures nothing.
type ClassificationBucket string

const (
	BucketPreMigration    ClassificationBucket = "pre_migration"
	BucketBToBPrimeWindow ClassificationBucket = "b_to_bprime_window"
)

// ClassificationBuckets are the buckets version_source_classifications stores.
var ClassificationBuckets = []ClassificationBucket{BucketPreMigration, BucketBToBPrimeWindow}

// ClassificationAttempt is one recovery route a classification tried and its exact failure.
type ClassificationAttempt struct {
	Route   string `json:"route"`
	Failure string `json:"failure"`
}

// VersionClassification is the terminal classification of a Markdown version whose every
// recovery route failed: what it observed of the version and the observer that classified it.
// The stamp fields are the version row's render stamp as observed, nil where the row held none.
type VersionClassification struct {
	ArtifactID           string
	VersionNumber        int
	MarkdownSHA256       [32]byte
	Bucket               ClassificationBucket
	HeadVersion          *int64
	DocUpdateRow         *string
	DocumentToken        *string
	RendererVersion      *int
	CutState             string
	Attempts             []ClassificationAttempt
	DisplayBindingStatus string
	ClassifyingBuild     string
	DisplayMode          string
	ObserverContext      json.RawMessage
	ClassifiedTxID       uint64
}

// ReadVersionClassification reads the classification of version of artifactID: false means no
// row; a malformed row is an error, never a fabricated classification.
func ReadVersionClassification(ctx context.Context, q Queryer, artifactID string, version int) (VersionClassification, bool, error) {
	c := VersionClassification{ArtifactID: artifactID, VersionNumber: version}
	var markdown, attempts, observer []byte
	var bucket string
	err := q.QueryRow(ctx, `
		select markdown_sha256, bucket, head_version, doc_update_row, document_token, renderer_version, cut_state,
			attempts, display_binding_status, classifying_build, display_mode, observer_context, classified_txid
		from version_source_classifications where artifact_id = $1::uuid and version_number = $2`, artifactID, version).
		Scan(&markdown, &bucket, &c.HeadVersion, &c.DocUpdateRow, &c.DocumentToken, &c.RendererVersion, &c.CutState,
			&attempts, &c.DisplayBindingStatus, &c.ClassifyingBuild, &c.DisplayMode, &observer, &c.ClassifiedTxID)
	if errors.Is(err, pgx.ErrNoRows) {
		return VersionClassification{}, false, nil
	}
	if err != nil {
		return VersionClassification{}, false, fmt.Errorf("read the classification of version %d of %s: %w", version, artifactID, err)
	}
	record := fmt.Sprintf("the classification of version %d of %s", version, artifactID)
	var ok bool
	if c.MarkdownSHA256, ok = sum32(markdown); !ok {
		return VersionClassification{}, false, malformed(record, "its Markdown hash holds %d bytes", len(markdown))
	}
	c.Bucket = ClassificationBucket(bucket)
	if !slices.Contains(ClassificationBuckets, c.Bucket) {
		return VersionClassification{}, false, malformed(record, "bucket %q", bucket)
	}
	if err := json.Unmarshal(attempts, &c.Attempts); err != nil || len(c.Attempts) == 0 {
		return VersionClassification{}, false, malformed(record, "its attempts are no list of routes tried: %s", attempts)
	}
	for _, attempt := range c.Attempts {
		if attempt.Route == "" || attempt.Failure == "" {
			return VersionClassification{}, false, malformed(record, "an attempt names no route or no failure: %s", attempts)
		}
	}
	if c.CutState == "" || c.DisplayBindingStatus == "" || c.ClassifyingBuild == "" || c.DisplayMode == "" {
		return VersionClassification{}, false, malformed(record, "it names no cut state, binding status, classifying build or display mode")
	}
	if !isJSONObject(observer) {
		return VersionClassification{}, false, malformed(record, "its observer context is no JSON object")
	}
	c.ObserverContext = json.RawMessage(observer)
	return c, true, nil
}

func sum32(b []byte) ([32]byte, bool) {
	var sum [32]byte
	if len(b) != len(sum) {
		return sum, false
	}
	copy(sum[:], b)
	return sum, true
}

func isJSONObject(raw []byte) bool {
	var object map[string]json.RawMessage
	return json.Unmarshal(raw, &object) == nil && object != nil
}
