-- 20261214090207_capture_records.up.sql
--
-- The capture records: the exact input of each document version and of each current decision
-- Keep, the mechanism of each carried approval, and the terminal classification of a version
-- whose input cannot be recovered, so that a later release compares versions and Keeps by their
-- content and not by their rendered text. store's version_sources.go, keep_inputs.go and
-- review_capture.go write and read them.
--
-- artifact_version_sources holds one row for each Markdown version (artifact_id, version_number)
-- whose input was captured or recovered:
--
--   markdown_sha256         the SHA-256 of the Markdown the version row stores, which binds the
--                           source to that text.
--   codec_revision,         the source codec's revision and its encoding of the version's whole
--   source_bytes            native tree, block ids and server-owned state included.
--   content_digest,         the version's content digest and the revision it was computed at:
--   content_revision_p/s    P, the content projection's model rules, and S, its serialization for
--                           hashing (pmdoc.ContentRevision); a later revision re-derives the
--                           digest from source_bytes.
--   basis                   written (the writer's own tree), auth_direct_cut (a tree rebuilt
--                           through the version's cursor and proved against its stamp) or
--                           upload_positive_origin (the read-back of a committed upload). Only
--                           written is full-id input; the other two compare as recovered content.
--   recording_build         the build that wrote the row.
--   insert_txid             the transaction that inserted the row, never a reconstructed writer.
--   original_upload_bytes   the upload's own bytes, present exactly for upload_positive_origin.
--   qualification_evidence  what qualifies a recovered reading, required for each basis but
--                           written.
--
-- version_source_classifications holds the terminal record of a version whose every recovery
-- route failed: the stored Markdown's SHA-256, its bucket (pre_migration, written before this
-- migration, or b_to_bprime_window, written after it by an earlier build, which captures nothing),
-- the render stamp observed on the version row (head_version, doc_update_row, document_token,
-- renderer_version, null where the row holds none), the cut state, each route tried with its exact
-- failure (attempts, a non-empty list), the DisplayVersion binding status, and the observer that
-- classified it: the build, the display mode and the stamp or producer context that selected that
-- mode.
--
-- decision_keep_inputs holds the input each current Keep consumed, keyed like decision_keeps and
-- bound to the fields of the decision_keeps row it was written with (changed_version, kept_by,
-- kept_at, text_sha256) and to its writer transaction (writer_txid). basis is native (the Keep's
-- own consumed input), recorded_text (historical bytes that matched the Keep's sum under their
-- selection and serialization) or unconfirmed_shown_changed (terminal: no input and no digest).
-- An input holds the consumed bytes, the reader and renderer identities, the selector and context
-- that repeat the selection, and the DecisionContentDigest with its (P, S) revision; a native input
-- also holds its encoded unprojected source where one is available. A conversion's input also
-- holds the original Keep it carries (the original artifact, block and Keep fields, the qualifying
-- decision.kept event and its actor where one proves the keeper) and its transfer outcome, matched
-- or unconfirmed. An unconfirmed transfer can hold a real input; a matched one holds an input.
--
-- decision_keep_owed holds each Keep whose current input is owed: another transaction wrote its
-- decision_keeps row after the input, or wrote it with none. Its foreign key into decision_keeps
-- takes the owed row with the Keep's.
--
-- artifact_review_capture holds, for each carried review (review_id, artifact_reviews.id), the
-- mechanism that carried it, same_text_restore or structural with the ordered set of the named
-- structural cases that decided, the version the carry compared, and the writer transaction.
-- artifact_review_carry_witness holds a structural carry's versioned witness, a row of its own so
-- that a structural capture with no witness can be found.
--
-- The hashes are bytea, held to their 32 bytes. No capture table has a foreign key to its owner
-- (artifact_versions, decision_keeps, artifact_reviews) or to artifacts: a physical removal of the
-- owner leaves its capture rows as orphans for the orphan cleanup, and a deleted document's mark
-- (artifact_deletions) removes nothing. 20261214090324_capture_lifetime_guards keeps a capture row
-- while its owner stands.
--
-- Locks. Every table is new, so nothing existing is read or rewritten. decision_keep_owed's
-- foreign key takes SHARE ROW EXCLUSIVE on decision_keeps until the migration commits, which waits
-- for the Keep writes in flight under the runner's lock_timeout. The release before this one
-- neither reads nor writes these tables, so it rolls beside this one (cmd/dispatch/README.md,
-- "Database migrations").
create table artifact_version_sources (
    artifact_id uuid not null,
    -- artifact_versions.number is an integer.
    -- squawk-ignore prefer-bigint-over-int
    version_number integer not null,
    markdown_sha256 bytea not null,
    codec_revision bigint not null,
    source_bytes bytea not null,
    content_digest bytea not null,
    content_revision_p bigint not null,
    content_revision_s bigint not null,
    basis text not null,
    recording_build text not null,
    insert_txid xid8 not null default pg_current_xact_id(),
    original_upload_bytes bytea,
    qualification_evidence jsonb,
    primary key (artifact_id, version_number),
    constraint artifact_version_sources_basis_check
        check (basis in ('written', 'auth_direct_cut', 'upload_positive_origin')),
    constraint artifact_version_sources_hash_lengths
        check (octet_length(markdown_sha256) = 32 and octet_length(content_digest) = 32),
    constraint artifact_version_sources_revisions
        check (codec_revision > 0 and content_revision_p > 0 and content_revision_s > 0),
    constraint artifact_version_sources_payload
        check (octet_length(source_bytes) > 0 and recording_build <> ''),
    constraint artifact_version_sources_basis_evidence check (
        (basis = 'written' and original_upload_bytes is null and qualification_evidence is null)
        or (basis = 'auth_direct_cut' and original_upload_bytes is null and qualification_evidence is not null)
        or (basis = 'upload_positive_origin' and original_upload_bytes is not null and qualification_evidence is not null)),
    constraint artifact_version_sources_evidence_object
        check (qualification_evidence is null or jsonb_typeof(qualification_evidence) = 'object')
);

create table version_source_classifications (
    artifact_id uuid not null,
    -- artifact_versions.number is an integer.
    -- squawk-ignore prefer-bigint-over-int
    version_number integer not null,
    markdown_sha256 bytea not null,
    bucket text not null,
    head_version bigint,
    doc_update_row text,
    document_token text,
    -- artifact_versions.renderer_version is an integer.
    -- squawk-ignore prefer-bigint-over-int
    renderer_version integer,
    cut_state text not null,
    attempts jsonb not null,
    display_binding_status text not null,
    classifying_build text not null,
    display_mode text not null,
    observer_context jsonb not null,
    classified_txid xid8 not null default pg_current_xact_id(),
    primary key (artifact_id, version_number),
    constraint version_source_classifications_bucket_check
        check (bucket in ('pre_migration', 'b_to_bprime_window')),
    constraint version_source_classifications_markdown_sha256_length
        check (octet_length(markdown_sha256) = 32),
    -- jsonb_array_length raises on a non-array, so the case tests the type first.
    constraint version_source_classifications_attempts
        check (case when jsonb_typeof(attempts) = 'array' then jsonb_array_length(attempts) > 0 else false end),
    constraint version_source_classifications_observation check (
        cut_state <> '' and display_binding_status <> '' and classifying_build <> '' and display_mode <> ''
        and jsonb_typeof(observer_context) = 'object')
);

create table decision_keep_inputs (
    artifact_id uuid not null,
    block_id text not null,
    -- decision_keeps.changed_version is an integer.
    -- squawk-ignore prefer-bigint-over-int
    changed_version integer not null,
    kept_by text not null,
    kept_at timestamptz not null,
    text_sha256 text not null,
    writer_txid xid8 not null default pg_current_xact_id(),
    basis text not null,
    consumed_bytes bytea,
    reader_identity text,
    renderer_identity text,
    source_codec_revision bigint,
    source_bytes bytea,
    selector jsonb,
    content_digest bytea,
    content_revision_p bigint,
    content_revision_s bigint,
    original_artifact_id uuid,
    original_block_id text,
    -- decision_keeps.changed_version is an integer.
    -- squawk-ignore prefer-bigint-over-int
    original_changed_version integer,
    original_kept_by text,
    original_kept_at timestamptz,
    original_text_sha256 text,
    original_event_id bigint,
    original_actor jsonb,
    transfer_outcome text,
    primary key (artifact_id, block_id),
    constraint decision_keep_inputs_basis_check
        check (basis in ('native', 'recorded_text', 'unconfirmed_shown_changed')),
    constraint decision_keep_inputs_transfer_outcome_check
        check (transfer_outcome in ('matched', 'unconfirmed')),
    constraint decision_keep_inputs_basis_input check (case basis
        when 'native' then num_nulls(consumed_bytes, reader_identity, renderer_identity, selector, content_digest) = 0
        when 'recorded_text' then num_nulls(consumed_bytes, reader_identity, renderer_identity, selector, content_digest) = 0
            and source_bytes is null
        when 'unconfirmed_shown_changed'
            then num_nonnulls(consumed_bytes, reader_identity, renderer_identity, selector, source_bytes, content_digest) = 0
    end),
    constraint decision_keep_inputs_digest check (
        num_nulls(content_digest, content_revision_p, content_revision_s) in (0, 3)
        and (content_digest is null
            or (octet_length(content_digest) = 32 and content_revision_p > 0 and content_revision_s > 0))),
    constraint decision_keep_inputs_source check (
        num_nulls(source_bytes, source_codec_revision) in (0, 2)
        and (source_codec_revision is null or source_codec_revision > 0)),
    constraint decision_keep_inputs_input_shape check (
        reader_identity <> '' and renderer_identity <> ''
        and (selector is null or jsonb_typeof(selector) = 'object')),
    constraint decision_keep_inputs_original_keep check (case
        when transfer_outcome is null then num_nonnulls(original_artifact_id, original_block_id, original_changed_version,
            original_kept_by, original_kept_at, original_text_sha256, original_event_id, original_actor) = 0
        else num_nulls(original_artifact_id, original_block_id, original_changed_version, original_kept_by,
                original_kept_at, original_text_sha256) = 0
            and num_nulls(original_event_id, original_actor) in (0, 2)
            and (original_actor is null or jsonb_typeof(original_actor) = 'object')
    end),
    constraint decision_keep_inputs_matched_input
        check (transfer_outcome is distinct from 'matched' or basis <> 'unconfirmed_shown_changed')
);

create table decision_keep_owed (
    artifact_id uuid not null,
    block_id text not null,
    owed_txid xid8 not null default pg_current_xact_id(),
    primary key (artifact_id, block_id),
    foreign key (artifact_id, block_id) references decision_keeps (artifact_id, block_id)
        on delete cascade on update cascade
);

-- A check constraint cannot hold a subquery, so the distinctness of a carry's cases is a function.
create function artifact_review_capture_cases_distinct(cases text[]) returns boolean
    language sql immutable strict parallel safe
    as $$ select cardinality(cases) = (select count(distinct c) from unnest(cases) as c) $$;

create table artifact_review_capture (
    review_id uuid primary key,
    mechanism text not null,
    structural_cases text[],
    -- artifact_reviews.version is an integer.
    -- squawk-ignore prefer-bigint-over-int
    compared_version integer not null,
    writer_txid xid8 not null default pg_current_xact_id(),
    constraint artifact_review_capture_mechanism_check
        check (mechanism in ('same_text_restore', 'structural')),
    constraint artifact_review_capture_structural_cases_check
        check (structural_cases <@ array['conversionCase', 'restoreCase', 'answerCase', 'checkMarksCase',
            'readingCase', 'attributeRemovalCase']),
    constraint artifact_review_capture_mechanism_cases check (case mechanism
        when 'same_text_restore' then structural_cases is null
        when 'structural' then coalesce(cardinality(structural_cases) > 0 and array_ndims(structural_cases) = 1
            and artifact_review_capture_cases_distinct(structural_cases), false)
    end),
    constraint artifact_review_capture_compared_version check (compared_version > 0)
);

create table artifact_review_carry_witness (
    review_id uuid primary key,
    witness_revision bigint not null,
    witness jsonb not null,
    constraint artifact_review_carry_witness_revision check (witness_revision > 0),
    constraint artifact_review_carry_witness_object check (jsonb_typeof(witness) = 'object')
);
