-- events.project_deploys chooses how it reads current by the newest deploy.written of each
-- repository and program a project holds.
--
-- While a rollout serves an older Dispatch release beside one that writes the selection fact, the
-- older release still writes deploy rows and appends deploy.written payloads without current. Its
-- rerun can move a row behind another and append an event for that row alone, so the other row's
-- newest payload can still say current false from a write of the newer release. Read by the
-- selection fact alone, the view would then name the moved row, while the older release's reader
-- names the other.
--
-- So where the newest event of a program (the greatest event id of its rows) carries no current,
-- current_id is the greatest (deployed_at, deploy_id) of all its rows, as the older release reads
-- current. Where that event carries current, current_id is what 20261229070239_project_deploys_selection_fact
-- chose: the greatest (deployed_at, deploy_id) of the rows whose newest payload does not say current
-- false, and none where every row says it.
--
-- The columns, the rows and the twin events.project_deploys_public are the ones
-- 20261222073103_project_deploys makes: the twin reads this view as its definer, and legion_reader
-- reads the twin alone. REFERENCE.md says what each view answers and what each column holds.
--
-- The one statement is a CREATE OR REPLACE VIEW, which can run again and keeps the grants.
CREATE OR REPLACE VIEW events.project_deploys
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, d.1 AS deploy_id, repo, program, d.2 AS commit_sha, d.3 AS deployed_at, d.4 AS source, d.5 AS run_id,
    d.6 AS run_attempt, d.7 AS url, d.8 AS recorded_at, d.9 AS recorded_by, d.10 AS generation, d.11 AS image_digest,
    d.12 AS config_fingerprint, d.13 AS written_at, d.14 AS event_id, toUInt8(d.1 = current_id) AS current
FROM (
    SELECT project, repo, program,
        groupArray(CAST((deploy_id, commit_sha, deployed_at, source, run_id, run_attempt, url, recorded_at, recorded_by,
                generation, image_digest, config_fingerprint, written_at, last_event_id)
            AS Tuple(UInt64, String, DateTime64(6, 'UTC'), String, Nullable(UInt64), Nullable(UInt32), String,
                DateTime64(6, 'UTC'), String, Nullable(UInt64), Nullable(String), Nullable(String), DateTime64(3, 'UTC'), UInt64))) AS deploys,
        if(argMax(JSONHas(last_payload, 'current'), last_event_id),
            argMaxIf(deploy_id, (deployed_at, deploy_id), selected),
            argMax(deploy_id, (deployed_at, deploy_id))) AS current_id
    FROM (
        SELECT project, JSONExtractUInt(payload, 'id') AS deploy_id,
            argMax(payload, event_id) AS last_payload,
            max(event_id) AS last_event_id,
            argMax(issued_at, event_id) AS written_at,
            JSONExtractString(last_payload, 'repo') AS repo,
            JSONExtractString(last_payload, 'program') AS program,
            JSONExtractString(last_payload, 'commit') AS commit_sha,
            parseDateTime64BestEffort(JSONExtractString(last_payload, 'deployed_at'), 6, 'UTC') AS deployed_at,
            JSONExtractString(last_payload, 'source') AS source,
            JSONExtract(last_payload, 'run_id', 'Nullable(UInt64)') AS run_id,
            JSONExtract(last_payload, 'run_attempt', 'Nullable(UInt32)') AS run_attempt,
            JSONExtractString(last_payload, 'url') AS url,
            parseDateTime64BestEffort(JSONExtractString(last_payload, 'recorded_at'), 6, 'UTC') AS recorded_at,
            concat(JSONExtractString(last_payload, 'recorded_by', 'kind'), ':', JSONExtractString(last_payload, 'recorded_by', 'id'))
                AS recorded_by,
            JSONExtract(last_payload, 'generation', 'Nullable(UInt64)') AS generation,
            JSONExtract(last_payload, 'image_digest', 'Nullable(String)') AS image_digest,
            JSONExtract(last_payload, 'config_fingerprint', 'Nullable(String)') AS config_fingerprint,
            (NOT JSONHas(last_payload, 'current') OR JSONExtractBool(last_payload, 'current')) AS selected
        FROM events.dispatch_events FINAL
        WHERE issue_key = '' AND type = 'deploy.written'
        GROUP BY project, deploy_id
    )
    GROUP BY project, repo, program
)
ARRAY JOIN deploys AS d;
