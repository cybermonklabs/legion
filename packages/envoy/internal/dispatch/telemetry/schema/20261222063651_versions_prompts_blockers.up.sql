-- INFRA-979 R7's per-issue and per-session measures that the timeline (20261222030000_issue_timeline)
-- does not give, and the hours issues waited on each blocker (LINUX-2194 R26): each version of an
-- issue's spec and plan; each prompt the daemon delivered to a worker, and each worker session's idle
-- releases and the release whose instructions it loaded; each daemon release's window of fresh
-- launches; and each stretch an issue waited on an issue in its blocked_by set. REFERENCE.md says
-- what each view answers and what each column holds.
--
-- The per-issue views of versions, prompts and sessions are plain views, as the timeline's are: a
-- reader names the issues in its WHERE, by project and issue key, and ClickHouse moves that filter
-- into each table the view reads, by its sort key, because each view groups by project and issue_key.
-- The blockers' waits, which read a second issue's life for each blocker, and the window views (each
-- release's window, the blockers' summary) are parameterized views over an issues pattern, so every
-- read of theirs, the blockers' among them, is bounded by the sort key.
--
-- Each view runs as its definer and reads every project's rows: legion_dispatch_reader reads it.
-- Its twin <view>_public keeps only the rows of projects marked public (events.public_projects), and
-- legion_reader reads that twin alone.
--
-- Every statement can run again over what it made: ALTER ... ADD COLUMN IF NOT EXISTS, CREATE OR
-- REPLACE VIEW and a GRANT.

-- The facts of an issue's document versions, as columns of events.issue_facts computed from each
-- event's payload as the timeline's columns are. Dispatch writes an issue's spec (spec.md, its
-- primary document) with the issue: issue.created carries it as primary_artifact_id, and the spec's
-- first version is written in the same transaction with no artifact event of its own. Every later
-- version of a document is an artifact.version event, and a document uploaded later, such as the
-- plan (plan.md), starts with an artifact.created event that carries its first version:
--   artifact_id: issue.created's primary_artifact_id (the spec), artifact.created's artifact.id,
--     artifact.version's artifact_id;
--   artifact_name: the document's name at the event (artifact.created's artifact.name,
--     artifact.version's name);
--   artifact_role: the part the document plays, as Dispatch names it (model.Artifact.Role, and
--     api's isSpecDocument): spec for issue.created and for a primary document, else the role
--     artifact.created carries, else the role its slug names where a release before Role left it
--     unset (plan-md, verification-md); empty for artifact.version, which carries none;
--   version_number: 1 for issue.created, the first version's number for artifact.created, and
--     version.number for artifact.version;
--   version_authors: the version's authors as kind:id (the writer of issue.created).
-- A row an earlier migration stored has these columns empty: REFERENCE.md gives the statement an
-- agent runs once to compute them again from the stored events.
ALTER TABLE events.issue_facts
    ADD COLUMN IF NOT EXISTS artifact_id String DEFAULT multiIf(
        type = 'issue.created', JSONExtractString(payload, 'primary_artifact_id'),
        type = 'artifact.created', JSONExtractString(payload, 'artifact', 'id'),
        type = 'artifact.version', JSONExtractString(payload, 'artifact_id'),
        '') AFTER asked_of,
    ADD COLUMN IF NOT EXISTS artifact_name String DEFAULT multiIf(
        type = 'artifact.created', JSONExtractString(payload, 'artifact', 'name'),
        type = 'artifact.version', JSONExtractString(payload, 'name'),
        '') AFTER artifact_id,
    ADD COLUMN IF NOT EXISTS artifact_role LowCardinality(String) DEFAULT multiIf(
        type = 'issue.created', 'spec',
        type != 'artifact.created', '',
        JSONExtractBool(payload, 'artifact', 'primary'), 'spec',
        JSONExtractString(payload, 'artifact', 'role') != '', JSONExtractString(payload, 'artifact', 'role'),
        JSONExtractString(payload, 'artifact', 'slug') = 'plan-md', 'plan',
        JSONExtractString(payload, 'artifact', 'slug') = 'verification-md', 'verification',
        '') AFTER artifact_name,
    ADD COLUMN IF NOT EXISTS version_number UInt32 DEFAULT multiIf(
        type = 'issue.created', 1,
        type = 'artifact.created', toUInt32(ifNull(nullIf(JSONExtractUInt(payload, 'artifact', 'versions', 1, 'number'), 0), 1)),
        type = 'artifact.version', toUInt32(JSONExtractUInt(payload, 'version', 'number')),
        0) AFTER artifact_role,
    ADD COLUMN IF NOT EXISTS version_authors Array(String) DEFAULT multiIf(
        type = 'issue.created', [concat(toString(actor_kind), ':', actor_id)],
        type = 'artifact.created', arrayMap(a -> concat(JSONExtractString(a, 'kind'), ':', JSONExtractString(a, 'id')),
            JSONExtractArrayRaw(payload, 'artifact', 'versions', 1, 'authors')),
        type = 'artifact.version', arrayMap(a -> concat(JSONExtractString(a, 'kind'), ':', JSONExtractString(a, 'id')),
            JSONExtractArrayRaw(payload, 'version', 'authors')),
        []) AFTER version_number;

-- Each version of each issue's spec and plan, once: the spec's first version at issue.created, and
-- every version an artifact.created or artifact.version event of the issue names. A document is the
-- spec where the issue's issue.created or a primary document's artifact.created names its id, and the
-- plan where an artifact.created of role plan does; an artifact.version of a document whose creation
-- the store does not hold (an issue older than the history load) is the spec or the plan by its name,
-- spec.md or plan.md. A version two events name counts once, at the first of them in the order
-- Dispatch wrote them (issued_at, then event_id). The view gathers each issue's events into one array
-- and works the versions out of it, so a reader's filter on project and issue_key reaches the table.
-- The tuples hold, by position: (at, event_id, type, artifact_id, artifact_name, role, version, author,
-- authors), and the versions (document, artifact_id, version, at, event_id, name, author, authors).
CREATE OR REPLACE VIEW events.document_versions
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, v.1 AS document, v.2 AS artifact_id, v.3 AS version, v.4 AS at, v.6 AS name, v.7 AS author,
    v.8 AS authors, v.5 AS event_id
FROM (
    SELECT project, issue_key,
        arraySort(x -> (x.1, x.2), groupArray(CAST((issued_at, event_id, toString(type), artifact_id, artifact_name, toString(artifact_role),
                version_number, concat(toString(actor_kind), ':', actor_id), version_authors)
            AS Tuple(DateTime64(3, 'UTC'), UInt64, String, String, String, String, UInt32, String, Array(String))))) AS rows,
        arrayDistinct(arrayMap(x -> x.4, arrayFilter(x -> x.3 IN ('issue.created', 'artifact.created') AND x.4 != '', rows))) AS created_ids,
        arrayDistinct(arrayMap(x -> x.4, arrayFilter(x -> x.6 = 'spec' AND x.4 != '', rows))) AS spec_ids,
        arrayDistinct(arrayMap(x -> x.4, arrayFilter(x -> x.6 = 'plan' AND x.4 != '', rows))) AS plan_ids,
        arrayMap(x -> multiIf(x.3 = 'issue.created' OR has(spec_ids, x.4), 'spec', has(plan_ids, x.4), 'plan',
                has(created_ids, x.4), '', x.5 = 'spec.md', 'spec', x.5 = 'plan.md', 'plan', ''), rows) AS documents,
        arraySort(y -> (y.1, y.2, y.3, y.4, y.5),
            arrayMap((x, d) -> (d, x.4, x.7, x.1, x.2, x.5, x.8, x.9), arrayFilter((x, d) -> d != '', rows, documents),
                arrayFilter(d -> d != '', documents))) AS named,
        arrayFilter((y, i) -> i = 1 OR (y.1, y.2, y.3) != (named[i - 1].1, named[i - 1].2, named[i - 1].3), named, arrayEnumerate(named)) AS versions
    FROM events.issue_facts FINAL
    WHERE issue_key != '' AND type IN ('issue.created', 'artifact.created', 'artifact.version')
    GROUP BY project, issue_key
)
ARRAY JOIN versions AS v;

-- Each issue's count of spec and plan versions (INFRA-979 R7, plan and spec versions per issue), with
-- the newest version's number and time of each: the count is the versions the store holds, the number
-- Dispatch's own, so the two differ only where the store lacks a version's event.
CREATE OR REPLACE VIEW events.document_versions_by_issue
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key,
    countIf(document = 'spec') AS spec_versions,
    countIf(document = 'plan') AS plan_versions,
    maxIf(version, document = 'spec') AS spec_latest,
    maxIf(version, document = 'plan') AS plan_latest,
    if(spec_versions = 0, NULL, toNullable(maxIf(at, document = 'spec'))) AS spec_changed_at,
    if(plan_versions = 0, NULL, toNullable(maxIf(at, document = 'plan'))) AS plan_changed_at
FROM events.document_versions
GROUP BY project, issue_key;

-- Each prompt the daemon delivered to a worker, one row for each delivery that reached it, from the
-- worker lane (cybermonklabs/legion#9314's contract, packages/contracts README, "Legion worker
-- events"). One delivery can be sent more than once, after a restart or a lost transport, and the
-- shim answers a send it holds behind an earlier send of the same delivery, or a re-send of one it
-- already ran, with that earlier send's acknowledgement: so a send's `sent` result does not say its
-- own frame reached the worker, and the measure counts deliveries, never sends. A send's facts are
-- paired by its send id, in any order: a send that any refusal names (prompt_refused, or a
-- prompt_result refused) or whose result is an error other than timeout or closed was not delivered;
-- otherwise one with a sent result or a prompt_confirmed was; otherwise it reads unknown. A delivery
-- was delivered when one of its sends was, to that send's session (the earliest such send's, where
-- two went to two sessions). reason is the reason of the delivery's first prompt; outcome says how the
-- daemon learned it was delivered: sent, or confirmed where only a worker's result named a send.
CREATE OR REPLACE VIEW events.prompts
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, role, session, delivery, reason, prompted_at, delivered_at,
    if(sent_sends > 0, 'sent', 'confirmed') AS outcome, sends, delivered_sends
FROM (
    SELECT project, issue_key, delivery,
        argMinIf(role, took_at, delivered) AS role,
        argMinIf(session, took_at, delivered) AS session,
        argMinIf(reason, assumeNotNull(prompt_at), prompt_at IS NOT NULL) AS reason,
        min(prompt_at) AS prompted_at,
        minIf(took_at, delivered) AS delivered_at,
        count() AS sends,
        countIf(delivered) AS delivered_sends,
        countIf(delivered AND sent) AS sent_sends
    FROM (
        SELECT project, issue_key, delivery, send,
            argMin(role, (at, kind != 'prompt')) AS role,
            argMin(session, (at, kind != 'prompt')) AS session,
            argMinIf(reason, at, kind = 'prompt') AS reason,
            if(countIf(kind = 'prompt') = 0, NULL, toNullable(minIf(at, kind = 'prompt'))) AS prompt_at,
            countIf(kind = 'prompt_refused' OR (kind = 'prompt_result' AND outcome NOT IN ('sent', 'timeout', 'closed'))) = 0
                AND countIf((kind = 'prompt_result' AND outcome = 'sent') OR kind = 'prompt_confirmed') > 0 AS delivered,
            countIf(kind = 'prompt_result' AND outcome = 'sent') > 0 AS sent,
            minIf(at, (kind = 'prompt_result' AND outcome = 'sent') OR kind = 'prompt_confirmed') AS took_at
        FROM (
            SELECT project, issue_key, toString(role) AS role, session, at, toString(kind) AS kind,
                JSONExtractString(event, 'delivery') AS delivery, JSONExtractString(event, 'send') AS send,
                JSONExtractString(event, 'reason') AS reason, JSONExtractString(event, 'outcome') AS outcome
            FROM events.legion_worker_events FINAL
            WHERE issue_key != '' AND kind IN ('prompt', 'prompt_result', 'prompt_confirmed', 'prompt_refused')
        )
        WHERE delivery != '' AND send != ''
        GROUP BY project, issue_key, delivery, send
    )
    GROUP BY project, issue_key, delivery
    HAVING delivered_sends > 0
);

-- Each worker session's delivered prompts (INFRA-979 R7, the daemon's prompts per issue and
-- session): their count, the first and last delivery, and the count of each reason.
CREATE OR REPLACE VIEW events.prompts_by_session
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, role, session,
    count() AS prompts,
    min(delivered_at) AS first_delivered_at,
    max(delivered_at) AS last_delivered_at,
    sumMap(map(reason, toUInt64(1))) AS reasons
FROM events.prompts
GROUP BY project, issue_key, role, session;

-- Each worker session of an issue the worker lane names in a launch, a release or an end, with its
-- idle releases (INFRA-979 R7, the daemon's idle releases per issue and session: each `release`
-- event, the daemon freeing the session's pod while the issue is idle) and the release whose
-- instructions it loaded (R7, and INFRA-979 R5: a session's loaded instructions are those of its
-- fresh start). A session launched fresh loaded its own launch's daemon release. A session launched
-- as a resume (start resume) names the session it resumes; it loaded the release of the fresh launch
-- reached through those resumes links, within the issue, and a chain that reaches no fresh launch (a
-- session the lane never saw launched, or a loop) reads an empty loaded_release. A session resumed
-- under its own id has its fresh launch and its resume launch on one row; its first launch decides
-- start, resumes and launch_release. The walk is one step per session of the issue, so it reaches
-- the chain's end however long the chain. The tuples hold, by position: (session, role, launched_at,
-- start, resumes, launch_release, fresh_release, fresh_at, idle_releases, released_at, pods, ended_at).
CREATE OR REPLACE VIEW events.session_releases
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT project, issue_key, s.2 AS role, s.1 AS session, s.3 AS launched_at, s.4 AS start, s.5 AS resumes,
    s.6 AS launch_release, loaded_release, loaded_from, loaded_at,
    s.9 AS idle_releases, s.10 AS released_at, s.11 AS pods, s.12 AS ended_at
FROM (
    SELECT project, issue_key, sessions,
        arrayMap(x -> x.1, sessions) AS names,
        -- Where each session's resumes links end: the first session on the way that has a fresh
        -- launch, else '' (a link to a session the lane holds no row of, or a loop).
        arrayMap(x -> arrayFold((at_session, step) -> if(at_session = '' OR sessions[indexOf(names, at_session)].8 IS NOT NULL, at_session,
                if(indexOf(names, sessions[indexOf(names, at_session)].5) = 0, '', sessions[indexOf(names, at_session)].5)),
            range(length(sessions)), x.1), sessions) AS ends,
        arrayMap(e -> if(e = '' OR sessions[indexOf(names, e)].8 IS NULL, '', e), ends) AS loaded_froms,
        arrayMap(e -> if(e = '', '', sessions[indexOf(names, e)].7), loaded_froms) AS loaded_releases,
        arrayMap(e -> if(e = '', NULL, sessions[indexOf(names, e)].8), loaded_froms) AS loaded_ats
    FROM (
        SELECT project, issue_key,
            groupArray(CAST((session, role, launched_at, start, resumes, launch_release, fresh_release, fresh_at, idle_releases,
                    released_at, pods, ended_at)
                AS Tuple(String, String, Nullable(DateTime64(3, 'UTC')), String, String, String, String, Nullable(DateTime64(3, 'UTC')),
                    UInt64, Array(DateTime64(3, 'UTC')), Array(String), Nullable(DateTime64(3, 'UTC'))))) AS sessions
        FROM (
            SELECT project, issue_key, session,
                argMin(role, (at, outbox_key, event_index)) AS role,
                if(countIf(kind = 'launch') = 0, NULL, toNullable(minIf(at, kind = 'launch'))) AS launched_at,
                argMinIf(lane_start, (at, outbox_key, event_index), kind = 'launch') AS start,
                argMinIf(lane_resumes, (at, outbox_key, event_index), kind = 'launch') AS resumes,
                argMinIf(lane_release, (at, outbox_key, event_index), kind = 'launch') AS launch_release,
                argMinIf(lane_release, (at, outbox_key, event_index), kind = 'launch' AND lane_start = 'fresh') AS fresh_release,
                if(countIf(kind = 'launch' AND lane_start = 'fresh') = 0, NULL, toNullable(minIf(at, kind = 'launch' AND lane_start = 'fresh'))) AS fresh_at,
                countIf(kind = 'release') AS idle_releases,
                arraySort(groupArrayIf(at, kind = 'release')) AS released_at,
                arrayMap(x -> x.2, arraySort(groupArrayIf((at, pod), kind = 'release'))) AS pods,
                if(countIf(kind = 'end') = 0, NULL, toNullable(maxIf(at, kind = 'end'))) AS ended_at
            FROM (
                SELECT project, issue_key, session, toString(role) AS role, at, toString(kind) AS kind, outbox_key, event_index,
                    JSONExtractString(event, 'start') AS lane_start, JSONExtractString(event, 'resumes') AS lane_resumes,
                    JSONExtractString(event, 'release') AS lane_release, JSONExtractString(event, 'pod') AS pod
                FROM events.legion_worker_events FINAL
                WHERE issue_key != '' AND session != '' AND kind IN ('launch', 'release', 'end')
            )
            GROUP BY project, issue_key, session
        )
        GROUP BY project, issue_key
    )
)
ARRAY JOIN sessions AS s, loaded_releases AS loaded_release, loaded_froms AS loaded_from, loaded_ats AS loaded_at;

-- Each daemon release of one project's workers in a window (INFRA-979 t-rollout-measures), from
-- events.session_releases: a session counts when its first launch falls in the window, since
-- included; of those, the first and the last fresh launch under the release, the fresh launches, and
-- the sessions that loaded it, fresh and resumed, in all and by role. A release with no fresh launch
-- in the window has no row: a session resumed under a release loaded its fresh launch's release, and
-- a release whose fresh launches fall before the window is not launched in it. issues is a LIKE
-- pattern over issue keys whose project is its prefix before the first '-' ('ACME-%'; a pattern with
-- no '-' is refused, by a scalar subquery, which ClickHouse runs before the read, so the refusal
-- holds where no row is read), and it reaches events.legion_worker_events by its sort key.
CREATE OR REPLACE VIEW events.release_windows
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    {since:DateTime64(3, 'UTC')} AS since,
    {until:DateTime64(3, 'UTC')} AS until,
    (SELECT throwIf(position({issues:String}, '-') = 0, 'issues is a LIKE pattern of issue keys, such as ACME-%')) AS refused
SELECT project, loaded_release AS release,
    minIf(assumeNotNull(loaded_at), loaded_from = session) AS first_launch_at,
    maxIf(assumeNotNull(loaded_at), loaded_from = session) AS last_launch_at,
    countIf(loaded_from = session) AS fresh_launches,
    count() AS sessions,
    sumMap(map(role, toUInt64(1))) AS sessions_by_role
FROM events.session_releases
WHERE project = splitByChar('-', {issues:String})[1] AND issue_key LIKE {issues:String} AND refused = 0
    AND loaded_release != '' AND launched_at >= since AND launched_at < until
GROUP BY project, loaded_release
HAVING fresh_launches > 0;

-- Each stretch an issue of one project waited on another issue (LINUX-2194 R26, blockers'
-- waiter-hours): from events.issue_lives, the issue (the waiter) waits on a blocker while the blocker
-- is in its blocked_by set, the waiter is not done and the blocker is not done. A blocker the store
-- holds no issue event of is never done (blocker_known 0), and a moment counts once for each blocker
-- in the set. issues is a LIKE pattern over the waiters' keys whose project is its prefix before the
-- first '-' ('ACME-%', or one issue's key; a pattern with no '-' is refused, as
-- events.release_windows refuses it). Every read is bounded by the sort key of events.issue_facts:
-- the waiters' lives by the pattern, the blockers the waiters' blocked_by sets name by the pattern
-- too, and the blockers' own lives (each one's moves to done, a per-blocker value the LEFT JOIN adds)
-- by those blockers' keys, of any project. A stretch that runs now runs to the read (open 1, to_at
-- NULL). The tuples hold, by position: a span (from, to); a stretch (from, to, open).
CREATE OR REPLACE VIEW events.issue_blocker_waits
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    now64(3, 'UTC') AS as_of,
    (SELECT throwIf(position({issues:String}, '-') = 0, 'issues is a LIKE pattern of issue keys, such as ACME-%')) AS refused
SELECT project, issue_key, splitByChar('-', blocker_key)[1] AS blocker_project, blocker_key, blocker_known,
    s.1 AS from_at, if(s.3, NULL, toNullable(s.2)) AS to_at,
    dateDiff('millisecond', s.1, s.2) / 3600000 AS hours, toUInt8(s.3) AS open
FROM (
    SELECT project, issue_key, blocker_key, blocker_known,
        arraySort(arrayDistinct(arrayFilter(t -> t >= in_set[1].1 AND t <= as_of, arrayConcat(
            arrayMap(x -> x.1, in_set), arrayMap(x -> x.2, in_set),
            arrayMap(x -> x.1, waiter_done), arrayMap(x -> x.2, waiter_done),
            arrayMap(x -> x.1, blocker_done), arrayMap(x -> x.2, blocker_done))))) AS cuts,
        arrayMap(j -> fromUnixTimestamp64Milli(intDiv(toUnixTimestamp64Milli(cuts[j]) + toUnixTimestamp64Milli(cuts[j + 1]), 2), 'UTC'),
            range(1, length(cuts))) AS mids,
        arrayMap(m -> arrayExists(x -> x.1 <= m AND m < x.2, in_set) AND NOT arrayExists(x -> x.1 <= m AND m < x.2, waiter_done)
            AND NOT arrayExists(x -> x.1 <= m AND m < x.2, blocker_done), mids) AS waiting,
        arrayFilter(i -> waiting[i] AND (i = 1 OR NOT waiting[i - 1]), arrayEnumerate(waiting)) AS firsts,
        arrayFilter(i -> waiting[i] AND (i = length(waiting) OR NOT waiting[i + 1]), arrayEnumerate(waiting)) AS lasts,
        arrayMap((a, z) -> (cuts[a], cuts[z + 1], cuts[z + 1] = as_of), firsts, lasts) AS stretches
    FROM (
        SELECT w.project AS project, w.issue_key AS issue_key, w.blocker_key AS blocker_key, w.in_set AS in_set,
            w.waiter_done AS waiter_done, b.done AS blocker_done, b.known AS blocker_known
        FROM (
            SELECT project, issue_key, blocker_key,
                arrayMap(j -> (blocked_at[j], if(j < length(blocked_at), blocked_at[j + 1], as_of)),
                    arrayFilter(j -> has(blocked_by[j], blocker_key), arrayEnumerate(blocked_at))) AS in_set,
                arrayMap(k -> (status_at[k], if(k < length(status_at), status_at[k + 1], as_of)),
                    arrayFilter(k -> status_to[k] = 'done', arrayEnumerate(status_at))) AS waiter_done
            FROM events.issue_lives
            ARRAY JOIN arrayDistinct(arrayFlatten(blocked_by)) AS blocker_key
            WHERE project = splitByChar('-', {issues:String})[1] AND issue_key LIKE {issues:String} AND refused = 0
        ) AS w
        LEFT JOIN (
            SELECT issue_key AS blocker_key, toUInt8(1) AS known,
                arrayMap(k -> (status_at[k], if(k < length(status_at), status_at[k + 1], as_of)),
                    arrayFilter(k -> status_to[k] = 'done', arrayEnumerate(status_at))) AS done
            FROM events.issue_lives
            WHERE (project, issue_key) IN (
                SELECT splitByChar('-', blocker)[1], blocker
                FROM events.issue_facts
                ARRAY JOIN blocked_by AS blocker
                WHERE project = splitByChar('-', {issues:String})[1] AND issue_key LIKE {issues:String} AND whole)
        ) AS b ON b.blocker_key = w.blocker_key
    )
)
ARRAY JOIN stretches AS s;

-- The hours one project's issues waited on each blocker in a window (LINUX-2194 R26, the blockers'
-- waiter-hour totals): for each blocker, of any project, the waiters (the issues matching issues with
-- a stretch of events.issue_blocker_waits on it inside the window), their hours inside the window,
-- each stretch clipped to it and an open one run to the read, and the waiters still waiting now.
-- issues is the waiters' pattern, as events.issue_blocker_waits takes it, and since and until bound
-- the window, since included.
CREATE OR REPLACE VIEW events.issue_blocker_waits_summary
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    {since:DateTime64(3, 'UTC')} AS since,
    {until:DateTime64(3, 'UTC')} AS until,
    now64(3, 'UTC') AS as_of
SELECT blocker_project, blocker_key,
    uniqExact(project, issue_key) AS waiters,
    sum(dateDiff('millisecond', greatest(from_at, since), least(ifNull(to_at, as_of), until))) / 3600000 AS waiter_hours,
    uniqExactIf(project, issue_key, open = 1) AS waiting_now
FROM events.issue_blocker_waits(issues = {issues:String})
WHERE from_at < until AND ifNull(to_at, as_of) > since
GROUP BY blocker_project, blocker_key;

-- The views legion_reader reads: each view above, keeping the rows of projects marked public
-- (events.public_projects); a blocker's wait and summary, only where both the waiter's and the
-- blocker's projects are public. A reader's filter on project and issue_key, and a window view's
-- arguments, reach through each to the view under it.
CREATE OR REPLACE VIEW events.document_versions_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.document_versions
WHERE project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.document_versions_by_issue_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.document_versions_by_issue
WHERE project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.prompts_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.prompts
WHERE project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.prompts_by_session_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.prompts_by_session
WHERE project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.session_releases_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.session_releases
WHERE project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.release_windows_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.release_windows(issues = {issues:String}, since = {since:DateTime64(3, 'UTC')}, until = {until:DateTime64(3, 'UTC')})
WHERE project IN (SELECT project_key FROM events.public_projects);

CREATE OR REPLACE VIEW events.issue_blocker_waits_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.issue_blocker_waits(issues = {issues:String})
WHERE project IN (SELECT project_key FROM events.public_projects)
    AND blocker_project IN (SELECT project_key FROM events.public_projects);

-- The public summary sums the public waits alone, so no private issue's wait reaches it.
CREATE OR REPLACE VIEW events.issue_blocker_waits_summary_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    {since:DateTime64(3, 'UTC')} AS since,
    {until:DateTime64(3, 'UTC')} AS until,
    now64(3, 'UTC') AS as_of
SELECT blocker_project, blocker_key,
    uniqExact(project, issue_key) AS waiters,
    sum(dateDiff('millisecond', greatest(from_at, since), least(ifNull(to_at, as_of), until))) / 3600000 AS waiter_hours,
    uniqExactIf(project, issue_key, open = 1) AS waiting_now
FROM events.issue_blocker_waits_public(issues = {issues:String})
WHERE from_at < until AND ifNull(to_at, as_of) > since
GROUP BY blocker_project, blocker_key;

-- legion_dispatch_reader reads every view of this file, legion_reader the public views alone
-- (20261217065554_events_store says why each statement runs ON CLUSTER events, and the timeline
-- migration why each GRANT names many views).
GRANT ON CLUSTER events SELECT ON events.document_versions, SELECT ON events.document_versions_by_issue, SELECT ON events.prompts,
    SELECT ON events.prompts_by_session, SELECT ON events.session_releases, SELECT ON events.release_windows,
    SELECT ON events.issue_blocker_waits, SELECT ON events.issue_blocker_waits_summary
    TO legion_dispatch_reader;

GRANT ON CLUSTER events SELECT ON events.document_versions_public, SELECT ON events.document_versions_by_issue_public,
    SELECT ON events.prompts_public, SELECT ON events.prompts_by_session_public, SELECT ON events.session_releases_public,
    SELECT ON events.release_windows_public, SELECT ON events.issue_blocker_waits_public, SELECT ON events.issue_blocker_waits_summary_public
    TO legion_reader, legion_dispatch_reader;
