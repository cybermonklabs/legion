-- Every deploy Dispatch records, as each project that names its repository holds it. Dispatch
-- appends a deploy.written in the transaction of each write of a deploy row (delivery/deploys.go):
-- a deploy the deploys route records, and each row the delivery timeline writes or a production
-- run's rerun moves. It appends one on each project that names the deploy's repository as its
-- default or as one of its issues' own, and none on any other project. Its payload is the row as
-- the write left it, the shape GET /api/v1/deploys answers, so the store holds every deploy, where
-- deploy.recorded (20261222070702_acceptance_edges) reaches only the open issues that check the
-- program live. REFERENCE.md says what each view answers and what each column holds.
--
-- events.project_deploys is a plain view, as the timeline's (20261222030000_issue_timeline) are: a
-- reader names the projects in its WHERE, and ClickHouse moves that filter into
-- events.dispatch_events, which the view reads by its sort key (project, issue_key), because each
-- step of the view groups by project. It reads the live table alone: deploy.written is newer than
-- the history load (events.dispatch_events_history), which holds none.
--
-- The view runs as its definer and reads every project's rows: legion_dispatch_reader reads it. Its
-- twin events.project_deploys_public keeps only the rows of projects marked public
-- (events.public_projects), and legion_reader reads that twin alone.
--
-- Every statement can run again over what it made: CREATE OR REPLACE VIEW and a GRANT.

-- One row for each project and deploy, the row as its newest deploy.written left it (the greatest
-- event id). current is 1 for each program's deployed build as GET /api/v1/deploys reads it
-- (delivery.CurrentDeploys): of the deploys of its repository and program the project holds, the
-- greatest deployed_at, then the greatest id. A deploy recorded before the release that appends
-- deploy.written has no event, so no row. The tuples hold, by position: (deploy_id, commit_sha,
-- deployed_at, source, run_id, run_attempt, url, recorded_at, recorded_by, generation,
-- image_digest, config_fingerprint, written_at, event_id).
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
        argMax(deploy_id, (deployed_at, deploy_id)) AS current_id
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
            JSONExtract(last_payload, 'config_fingerprint', 'Nullable(String)') AS config_fingerprint
        FROM events.dispatch_events FINAL
        WHERE issue_key = '' AND type = 'deploy.written'
        GROUP BY project, deploy_id
    )
    GROUP BY project, repo, program
)
ARRAY JOIN deploys AS d;

-- The view legion_reader reads: the one above, keeping the rows of projects marked public
-- (events.public_projects). A reader's filter on project reaches through it to the view under it.
CREATE OR REPLACE VIEW events.project_deploys_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.project_deploys
WHERE project IN (SELECT project_key FROM events.public_projects);

-- legion_dispatch_reader reads both views, legion_reader the public one alone
-- (20261217065554_events_store says why each statement runs ON CLUSTER events).
GRANT ON CLUSTER events SELECT ON events.project_deploys TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.project_deploys_public TO legion_reader, legion_dispatch_reader;
