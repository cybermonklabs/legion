-- A plan block may disappear or reuse an id without erasing the work or its revisions.
CREATE TABLE plan_owner_items (
    item_id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    issue_key text NOT NULL REFERENCES issues (key) ON DELETE CASCADE,
    block_id text NOT NULL,
    title text NOT NULL,
    state text NOT NULL CHECK (state IN ('open', 'waiting', 'done', 'dropped')),
    holder_session text NOT NULL DEFAULT '',
    waits_on jsonb,
    check_at timestamptz,
    evidence_url text NOT NULL DEFAULT '',
    reason text NOT NULL DEFAULT '',
    decided_by jsonb,
    requested_by jsonb,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    removed_at timestamptz,
    archived_at timestamptz,
    updated_at timestamptz NOT NULL,
    updated_by jsonb NOT NULL,
    CONSTRAINT plan_owner_items_wait_facts CHECK (
        state <> 'waiting' OR (check_at IS NOT NULL AND waits_on IS NOT NULL
            AND COALESCE(waits_on->>'kind', '') IN ('ask', 'issue', 'pull_request', 'time')
            AND ((waits_on->>'kind' = 'time') = (COALESCE(waits_on->>'ref', '') = '')))
    ),
    CONSTRAINT plan_owner_items_done_facts CHECK (state <> 'done' OR evidence_url <> ''),
    CONSTRAINT plan_owner_items_drop_facts CHECK (
        state <> 'dropped' OR (reason <> '' AND decided_by IS NOT NULL
            AND COALESCE(decided_by->>'person', '') <> '' AND COALESCE(decided_by->>'link', '') <> '')
    )
);

CREATE UNIQUE INDEX plan_owner_items_current_block ON plan_owner_items (issue_key, block_id) WHERE archived_at IS NULL;

CREATE TABLE plan_owner_item_history (
    item_id uuid NOT NULL REFERENCES plan_owner_items (item_id) ON DELETE CASCADE,
    revision bigint NOT NULL,
    changed_at timestamptz NOT NULL,
    actor jsonb NOT NULL,
    item jsonb NOT NULL,
    PRIMARY KEY (item_id, revision)
);

-- The cursor distinguishes an already processed version from one written by an older build.
CREATE TABLE plan_owner_sources (
    issue_key text PRIMARY KEY REFERENCES issues (key) ON DELETE CASCADE,
    artifact_id uuid NOT NULL,
    version integer NOT NULL CHECK (version > 0)
);
