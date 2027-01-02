-- Each record of events.authoritative_reads keeps each object its listing returned as GitHub
-- returned it (INFRA-3663, plan row delivery-ledger-completeness). objects keeps only the keys the
-- checks read, so a job's name, head_sha, check_run_url and steps, and every other field GitHub
-- returned, were lost. returned keeps the whole JSON text of each element of objects, at the same
-- place; the checks still read objects alone, so no record's reason changes. No stored field is
-- built from others: trial_measure compares the check_run_url GitHub returned with the URL it
-- builds from the repository and the job id, and a built value would pass that check every time.
-- REFERENCE.md ("The delivery ledger") says what each column and view holds.
--
-- 20270101115533_delivery_ledger is in the releases from legion-envoy-v92.0.0 on, so it stays as it
-- shipped and this change is a migration of its own.
--
-- Every statement can run again over what it made: ADD COLUMN IF NOT EXISTS with a MODIFY ORDER BY
-- to the key the table then has, ADD CONSTRAINT IF NOT EXISTS, CREATE OR REPLACE VIEW and a GRANT.

-- returned is part of the sort key, as objects is: a read recorded again with the same read_id,
-- started_at and objects but other returned objects is a row of its own, so it cannot erase what an
-- earlier one returned. A record whose writer sends no returned objects holds an empty array.
ALTER TABLE events.authoritative_reads
    ADD COLUMN IF NOT EXISTS returned Array(String) AFTER objects,
    MODIFY ORDER BY (repository, toDate(started_at), kind, login, read_id, started_at,
        cityHash64((request, created_from, created_to, run_id, run_attempt, attempt_status, per_page, total_count, finished_at, pages, objects)),
        cityHash64(returned));

-- A record that returns objects returns one for each element of objects, at its place: a JSON object
-- that holds that element's id and run_attempt (as integers), status (a string) and conclusion (a
-- string, or null where the element's is ''), a job the record's run_id, and a run its created_at
-- (null where the element's is). So a reader that reads a returned object reads the run or job that
-- the checks counted, and objects holds no key the writer built otherwise. JSONType names a missing
-- key 'Null', so JSONHas tells a null from no key. Each of those integers is at least 0: JSONType
-- names -1 'Int64' and JSONExtractUInt reads it as 0, so an 'Int64' must read at least 0 with
-- JSONExtractInt; an integer past Int64's range is 'UInt64'.
ALTER TABLE events.authoritative_reads
    ADD CONSTRAINT IF NOT EXISTS returned_are_the_listed_objects CHECK empty(returned) OR (length(returned) = length(objects)
        AND arrayAll(i -> isValidJSON(returned[i]) AND JSONType(returned[i]) = 'Object'
            AND (JSONType(returned[i], 'id') = 'UInt64' OR (JSONType(returned[i], 'id') = 'Int64' AND JSONExtractInt(returned[i], 'id') >= 0))
            AND JSONExtractUInt(returned[i], 'id') = objects[i].id
            AND (JSONType(returned[i], 'run_attempt') = 'UInt64' OR (JSONType(returned[i], 'run_attempt') = 'Int64' AND JSONExtractInt(returned[i], 'run_attempt') >= 0))
            AND JSONExtractUInt(returned[i], 'run_attempt') = objects[i].run_attempt
            AND JSONType(returned[i], 'status') = 'String' AND JSONExtractString(returned[i], 'status') = objects[i].status
            AND JSONHas(returned[i], 'conclusion') AND if(JSONType(returned[i], 'conclusion') = 'Null', objects[i].conclusion = '',
                JSONType(returned[i], 'conclusion') = 'String' AND JSONExtractString(returned[i], 'conclusion') = objects[i].conclusion)
            AND (kind != 'workflow_job'
                OR ((JSONType(returned[i], 'run_id') = 'UInt64' OR (JSONType(returned[i], 'run_id') = 'Int64' AND JSONExtractInt(returned[i], 'run_id') >= 0))
                    AND JSONExtractUInt(returned[i], 'run_id') = run_id))
            AND (kind != 'workflow_run' OR (JSONHas(returned[i], 'created_at') AND if(objects[i].created_at IS NULL,
                JSONType(returned[i], 'created_at') = 'Null',
                JSONType(returned[i], 'created_at') = 'String'
                    AND ifNull(parseDateTimeBestEffortOrNull(JSONExtractString(returned[i], 'created_at'), 'UTC') = objects[i].created_at, 0)))),
            arrayEnumerate(returned)));

-- authoritative_read_checks of 20270101115533_delivery_ledger, with each record's returned objects.
CREATE OR REPLACE VIEW events.authoritative_read_checks
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    ifNull(r.total_count, 0) AS total,
    if(r.per_page = 0, toUInt64(0), greatest(toUInt64(1), intDiv(total + r.per_page - 1, r.per_page))) AS expected_pages,
    arrayMap(p -> p.page, r.pages) AS page_numbers,
    arrayMap(o -> o.page, r.objects) AS object_pages,
    extractURLParameterNames(r.request) AS parameters,
    (r.login, r.kind) IN (SELECT login, kind FROM events.delivery_reader_kinds(repository = {repository:String})) AS scoped,
    protocol(r.request) = 'https' AND domain(r.request) = 'api.github.com'
        AND length(arrayDistinct(parameters)) = length(parameters)
        AND has(parameters, 'per_page') AND extractURLParameter(r.request, 'per_page') = toString(r.per_page)
        AND multiIf(
            r.kind = 'workflow_run',
                lower(path(r.request)) = concat('/repos/', r.repository, '/actions/runs')
                AND hasAll(['created', 'exclude_pull_requests', 'per_page'], parameters) AND has(parameters, 'created')
                AND decodeURLComponent(extractURLParameter(r.request, 'created')) = concat(formatDateTime(assumeNotNull(r.created_from), '%Y-%m-%dT%H:%i:%SZ'),
                    '..', formatDateTime(assumeNotNull(r.created_to), '%Y-%m-%dT%H:%i:%SZ')),
            r.kind = 'workflow_job',
                lower(path(r.request)) = concat('/repos/', r.repository, '/actions/runs/', toString(r.run_id), '/attempts/', toString(r.run_attempt), '/jobs')
                AND parameters = ['per_page'],
            false) AS names_the_listing,
    r.created_from IS NOT NULL AND r.created_to IS NOT NULL AND r.created_from <= r.created_to
        AND toDateTime64(r.created_to, 3, 'UTC') + INTERVAL 5 MINUTE <= r.started_at
        AND r.run_id = 0 AND r.run_attempt = 0
        AND arrayAll(o -> o.created_at IS NOT NULL AND o.created_at >= r.created_from AND o.created_at <= r.created_to AND o.run_attempt >= 1, r.objects) AS closed_range,
    r.run_id > 0 AND r.run_attempt > 0 AND r.attempt_status = 'completed' AND r.created_from IS NULL AND r.created_to IS NULL
        AND arrayAll(o -> o.status = 'completed' AND o.run_attempt = r.run_attempt, r.objects) AS closed_attempt
SELECT
    r.repository AS repository, r.kind AS kind, r.login AS login, r.read_id AS read_id, r.request AS request,
    r.created_from AS created_from, r.created_to AS created_to, r.run_id AS run_id, r.run_attempt AS run_attempt,
    r.attempt_status AS attempt_status, r.per_page AS per_page, r.total_count AS total_count,
    r.started_at AS started_at, r.finished_at AS finished_at, r.recorded_at AS recorded_at, r.pages AS pages, r.objects AS objects,
    r.returned AS returned,
    toUInt8(scoped) AS in_scope,
    toUInt8(scoped AND r.kind IN ('workflow_run', 'workflow_job') AND names_the_listing) AS lists_objects,
    multiIf(
        NOT scoped, 'out of scope',
        r.kind NOT IN ('workflow_run', 'workflow_job'), 'unknown kind',
        NOT names_the_listing, 'other request',
        arrayExists(p -> p.status != 200, r.pages), 'refused page',
        r.total_count IS NULL OR r.per_page = 0, 'no total count',
        toUInt64(length(r.pages)) != expected_pages OR arraySort(page_numbers) != arrayEnumerate(page_numbers), 'missing pages',
        arrayExists(p -> isNull(p.total_count) OR assumeNotNull(p.total_count) != total, r.pages), 'inconsistent totals',
        length(arrayDistinct(arrayMap(o -> o.id, r.objects))) != length(r.objects), 'duplicate identities',
        toUInt64(length(r.objects)) != total OR (r.kind = 'workflow_run' AND total >= 1000), 'short record',
        arraySum(arrayMap(p -> toUInt64(p.objects), r.pages)) != length(r.objects)
            OR arrayExists(p -> p.objects != countEqual(object_pages, p.page) OR (p.page < expected_pages AND p.objects != r.per_page), r.pages), 'page sizes',
        r.started_at > r.finished_at OR r.finished_at > r.recorded_at, 'open interval',
        r.kind = 'workflow_run' AND NOT closed_range, 'open interval',
        r.kind = 'workflow_job' AND NOT closed_attempt, 'open interval',
        '') AS reason,
    reason = '' AS complete
FROM events.authoritative_reads AS r FINAL
WHERE r.repository = lower({repository:String}) AND r.started_at >= {since:DateTime64(3, 'UTC')};

-- delivery_record_objects of 20270101115533_delivery_ledger, with object: the object as GitHub
-- returned it, the element of returned at its place, or '' where the record returned none.
CREATE OR REPLACE VIEW events.delivery_record_objects
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT l.repository AS repository, l.kind AS kind, l.login AS login, l.read_id AS read_id, l.complete AS complete,
    l.started_at AS started_at, l.run_id AS run_id, l.run_attempt AS run_attempt, l.job_id AS job_id,
    l.listed_status AS listed_status, l.listed_conclusion AS listed_conclusion, l.created_at AS created_at,
    l.window_start AS window_start, l.listed_rank AS listed_rank,
    toUInt8(if(l.kind = 'workflow_run', has(arrayMap(a -> a.1, s.attempts), l.run_attempt), ifNull(j.present, 0) = 1)) AS stored,
    toUInt8(if(l.kind = 'workflow_run', arrayFirst(a -> a.1 = l.run_attempt, s.attempts).2, ifNull(j.stored_rank, 0))) AS stored_rank,
    l.object AS object
FROM (
    SELECT repository, kind, login, read_id, complete, started_at,
        if(kind = 'workflow_run', o.id, run_id) AS run_id, o.run_attempt AS run_attempt,
        if(kind = 'workflow_job', o.id, toUInt64(0)) AS job_id,
        o.status AS listed_status, o.conclusion AS listed_conclusion, o.created_at AS created_at,
        if(kind = 'workflow_run' AND o.created_at IS NOT NULL, toStartOfInterval(assumeNotNull(o.created_at), INTERVAL 15 MINUTE), NULL) AS window_start,
        toUInt8(if(kind = 'workflow_run',
            multiIf(o.status = 'completed', 3, o.status = 'in_progress', 2, 1),
            multiIf(o.status = 'completed', 4, o.status = 'in_progress', 3, o.status = 'waiting', 2, 1))) AS listed_rank,
        returned[i] AS object
    FROM events.authoritative_read_checks(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')})
    ARRAY JOIN objects AS o, arrayEnumerate(objects) AS i
    WHERE lists_objects = 1 AND has(arrayMap(p -> p.page, arrayFilter(p -> p.status = 200, pages)), o.page)
) AS l
LEFT JOIN (
    SELECT run_id, groupArray((run_attempt, stored_rank)) AS attempts
    FROM (
        SELECT run_id, run_attempt, max(action_rank) AS stored_rank
        FROM events.ci_runs
        WHERE repository = lower({repository:String}) AND run_id IN (
            SELECT arrayJoin(arrayMap(o -> o.id, objects)) FROM events.authoritative_reads
            WHERE repository = lower({repository:String}) AND kind = 'workflow_run' AND started_at >= {since:DateTime64(3, 'UTC')})
        GROUP BY run_id, run_attempt)
    GROUP BY run_id
) AS s ON s.run_id = l.run_id
LEFT JOIN (
    SELECT 'workflow_job' AS kind, run_id, run_attempt, job_id, max(action_rank) AS stored_rank, toUInt8(1) AS present
    FROM events.ci_jobs
    WHERE repository = lower({repository:String}) AND (run_id, run_attempt) IN (
        SELECT run_id, arrayJoin(arrayDistinct(arrayMap(o -> o.run_attempt, objects))) FROM events.authoritative_reads
        WHERE repository = lower({repository:String}) AND kind = 'workflow_job' AND started_at >= {since:DateTime64(3, 'UTC')})
    GROUP BY run_id, run_attempt, job_id
) AS j ON j.kind = l.kind AND j.run_id = l.run_id AND j.run_attempt = l.run_attempt AND j.job_id = l.job_id
SETTINGS join_use_nulls = 0;

-- delivery_absent_objects of 20270101115533_delivery_ledger, with newest_listed_object: the object as
-- the newest record returned it (the record of newest_read_id), or '' where that record returned none.
CREATE OR REPLACE VIEW events.delivery_absent_objects
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT repository, kind, run_id, run_attempt, job_id,
    if(max(o.stored) = 0, 'no delivery', 'behind the record') AS reason,
    max(o.listed_rank) AS highest_listed_rank, max(o.stored_rank) AS store_rank,
    argMax(o.listed_status, o.started_at) AS newest_listed_status, argMax(o.listed_conclusion, o.started_at) AS newest_listed_conclusion,
    any(o.window_start) AS run_window_start, uniqExact(o.login, o.read_id, o.started_at) AS records,
    argMax(o.login, o.started_at) AS newest_login, argMax(o.read_id, o.started_at) AS newest_read_id, max(o.started_at) AS newest_started_at,
    argMax(o.object, o.started_at) AS newest_listed_object
FROM events.delivery_record_objects(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}) AS o
WHERE o.stored_rank < o.listed_rank
GROUP BY repository, kind, run_id, run_attempt, job_id;

-- The top-level fields of each kind's objects that each reader's code reads from its main read (the
-- listing or the one run's read a record stands in for), so that a reader takes an object from a
-- record only where GitHub returned each of them; a nested field (head_repository.full_name) counts
-- as its top-level one. They are read from each reader's code at agent-infra commit 0859dd6a. A
-- login and kind with no row here answers no record. A later migration replaces the view to change one.
CREATE OR REPLACE VIEW events.delivery_reader_fields
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT login, kind, arrayJoin(fields) AS field
FROM VALUES('login String, kind String, fields Array(String)',
    ('spend_loader', 'workflow_run', ['id', 'workflow_id', 'path', 'status', 'created_at', 'updated_at',
        'conclusion', 'run_attempt', 'head_sha', 'event', 'head_branch', 'pull_requests',
        'referenced_workflows', 'repository', 'head_repository', 'name', 'actor', 'triggering_actor',
        'check_suite_node_id']),
    ('spend_loader', 'workflow_job', ['id', 'status', 'started_at', 'completed_at', 'labels', 'runner_name',
        'runner_group_name', 'conclusion', 'name', 'created_at']),
    ('ci_lane_alert', 'workflow_run', ['id', 'status', 'conclusion', 'head_branch', 'head_repository',
        'event', 'display_title', 'actor', 'path', 'head_sha', 'run_attempt', 'node_id',
        'check_suite_node_id', 'created_at']),
    ('ci_lane_alert', 'workflow_job', ['id', 'run_id', 'run_attempt', 'name', 'status', 'conclusion',
        'completed_at', 'steps']),
    ('deploy_state', 'workflow_run', ['id', 'run_attempt', 'status', 'conclusion', 'actor', 'display_title',
        'head_branch', 'head_sha', 'event']),
    ('deploy_state', 'workflow_job', ['id', 'run_attempt', 'name', 'status', 'conclusion', 'runner_name',
        'steps']),
    ('trial_measure', 'workflow_run', ['id', 'workflow_id', 'run_number', 'head_sha', 'path', 'event',
        'created_at', 'run_attempt', 'check_suite_id', 'status', 'conclusion', 'pull_requests']),
    ('trial_measure', 'workflow_job', ['id', 'name', 'run_id', 'run_attempt', 'head_sha', 'check_run_url',
        'status', 'conclusion']));

-- Each object of delivery_record_objects, for the reader login: the fields of its kind that login's
-- code reads (delivery_reader_fields) where login's scope names the kind for the repository, and
-- none where it does not; the fields of those that the object as GitHub returned it lacks (missing,
-- in order of name); and answers, 1 only where the record is complete, returned the object, the
-- login reads at least one listed field of its kind, and the object lacks none. Each other object
-- answers 0: of an incomplete record, of a record that returned none (which lacks each field), of a
-- kind outside the login's scope, or of a kind with no field listed for the login. A reader takes a
-- run or a job from a record only where answers is 1; where it is 0, the record is no answer for that
-- reader, which sends its main read. login is the login that recorded the read, reader the login the
-- view is read for.
CREATE OR REPLACE VIEW events.delivery_record_answers
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT o.repository AS repository, o.kind AS kind, {login:String} AS reader, o.login AS login, o.read_id AS read_id,
    o.complete AS complete, o.started_at AS started_at, o.run_id AS run_id, o.run_attempt AS run_attempt, o.job_id AS job_id,
    o.object AS object, arrayFilter(f -> NOT JSONHas(o.object, f), c.fields) AS missing,
    toUInt8(o.complete = 1 AND o.object != '' AND notEmpty(c.fields) AND empty(missing)) AS answers
FROM events.delivery_record_objects(repository = {repository:String}, since = {since:DateTime64(3, 'UTC')}) AS o
LEFT JOIN (
    SELECT k.kind AS kind, arraySort(groupArrayIf(f.field, f.field != '')) AS fields
    FROM events.delivery_reader_kinds(repository = {repository:String}) AS k
    LEFT JOIN events.delivery_reader_fields AS f ON f.login = k.login AND f.kind = k.kind
    WHERE k.login = {login:String}
    GROUP BY k.kind
) AS c ON c.kind = o.kind
SETTINGS join_use_nulls = 0;

GRANT ON CLUSTER events SELECT ON events.delivery_reader_fields, SELECT ON events.delivery_record_answers TO legion_dispatch_reader;
