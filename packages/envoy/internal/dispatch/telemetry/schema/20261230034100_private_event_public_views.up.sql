CREATE OR REPLACE VIEW events.dispatch_events_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at
FROM events.dispatch_events
PREWHERE project_key IN (SELECT project_key FROM events.public_projects)
    AND NOT startsWith(subject, 'private.')
    AND (type NOT IN ('result.recorded', 'result.retracted') OR JSONExtractString(payload, 'issue') = ''
        OR splitByChar('-', JSONExtractString(payload, 'issue'))[1] IN (SELECT project_key FROM events.public_projects))
    AND (type NOT IN ('issue.updated', 'issue.closed') OR JSONExtractString(payload, 'cause', 'kind') != 'status'
        OR splitByChar('-', JSONExtractString(payload, 'cause', 'issue'))[1] IN (SELECT project_key FROM events.public_projects));

CREATE OR REPLACE VIEW events.project_deploys_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, d.1 AS deploy_id, d.15 AS repo, d.16 AS program, d.2 AS commit_sha, d.3 AS deployed_at, d.4 AS source, d.5 AS run_id,
    d.6 AS run_attempt, d.7 AS url, d.8 AS recorded_at, d.9 AS recorded_by, d.10 AS generation, d.11 AS image_digest,
    d.12 AS config_fingerprint, d.13 AS written_at, d.14 AS event_id, toUInt8(d.1 = current_id) AS current
FROM (
    SELECT project,
        groupArrayIf(CAST((deploy_id, commit_sha, deployed_at, source, run_id, run_attempt, url, recorded_at, recorded_by,
                generation, image_digest, config_fingerprint, written_at, last_event_id, repo, program)
            AS Tuple(UInt64, String, DateTime64(6, 'UTC'), String, Nullable(UInt64), Nullable(UInt32), String,
                DateTime64(6, 'UTC'), String, Nullable(UInt64), Nullable(String), Nullable(String), DateTime64(3, 'UTC'), UInt64,
                String, String)), NOT hidden) AS deploys,
        argMax(deploy_id, (deployed_at, deploy_id)) AS current_id
    FROM (
        SELECT project, JSONExtractUInt(payload, 'id') AS deploy_id,
            argMax(payload, event_id) AS last_payload,
            startsWith(argMax(subject, event_id), 'private.') AS hidden,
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
            JSONExtract(last_payload, 'config_fingerprint', 'Nullable(String)') AS config_fingerprint
        FROM events.dispatch_events FINAL
        PREWHERE project IN (SELECT project_key FROM events.public_projects)
        WHERE issue_key = '' AND type = 'deploy.written'
        GROUP BY project, deploy_id
    )
    GROUP BY project, repo, program
)
ARRAY JOIN deploys AS d;
