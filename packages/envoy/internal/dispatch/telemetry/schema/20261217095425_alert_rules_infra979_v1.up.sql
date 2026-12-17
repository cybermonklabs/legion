-- Version 1 of the rule set of owner infra979: one rule, infra979.dispatch-rollback.
--
-- A rule set is one owner's, every rule's name begins with its owner and a dot, and the runner
-- runs the rows of each owner's newest version alone. A later version of this set is a migration
-- of its own that writes every rule of that version again; a rule it leaves out stops running,
-- since the runner reads no row of an older version.
--
-- infra979.dispatch-rollback: Dispatch's fleet announces the build every live process serves on
-- notifications.dispatch.server.started, and the announcement says which of the Legion records
-- that build publishes (its emits list, cybermonklabs/legion#9599). A build that served after the
-- first announcement holding both step.recorded and plan.recorded, and holds neither, wrote its
-- steps and plans into no event, so the history load must read that build's window again from
-- Dispatch's own tables: AT-3 of dispatch://LINUX-2194/artifact/plan-md#b-e4-fill-steps, which is
-- idempotent by the record id. One item for each such announcement, keyed by its event id
-- (dispatch-server-started-<commit>-<seq>): a rollback to a build the fleet announced before is
-- announced again under a new seq, so each time a build serves again is an item of its own with
-- its own window. The INFRA controller is told once for each, and once more if it is still
-- returned a day later.
--
-- The window is the one dispatch://INFRA-979/artifact/plan-md#b-t-history states: from the
-- announced_at of the announcement before that build, less 10 minutes, to the later of the
-- announced_at and the publication of the next announcement that holds both events, plus 10
-- minutes. The store holds no publication time of its own, so the row's written_at, when
-- ClickHouse wrote the message, stands for it; it is later than the publication by the reader's
-- own lag alone, and the window is widened by 10 minutes on each side for exactly such slack.
-- With no announcement before the build, the build's own announced_at opens the window; with no
-- later announcement holding both events, the window is open and ends at the run's own time.

INSERT INTO events.alert_rules (name, owner, version, schedule, route, sources, query) VALUES
('infra979.dispatch-rollback', 'infra979', 1, '1h', 'legion-infra-controller', ['store:self'],
$query$SELECT
    event_id AS item,
    'INFRA-979' AS issue_key,
    concat('Dispatch build ', substring(commit, 1, 7), ' served without step.recorded and plan.recorded. ',
        'Load the steps and plans of its window again (AT-3, dispatch://LINUX-2194/artifact/plan-md#b-e4-fill-steps, idempotent by the record id): from ',
        formatDateTime(window_from - INTERVAL 10 MINUTE, '%Y-%m-%dT%H:%i:%SZ', 'UTC'), ' to ',
        formatDateTime(window_until + INTERVAL 10 MINUTE, '%Y-%m-%dT%H:%i:%SZ', 'UTC'), '.') AS detail
FROM (
    SELECT
        event_id,
        commit,
        announced_at,
        if(before_at = toDateTime64(0, 3, 'UTC'), announced_at, before_at) AS window_from,
        if(later_both = 0, now64(3, 'UTC'), next_both_end) AS window_until
    FROM (
        SELECT
            event_id,
            commit,
            announced_at,
            emits_both,
            lagInFrame(announced_at) OVER (ORDER BY announced_at, event_id ROWS BETWEEN 1 PRECEDING AND CURRENT ROW) AS before_at,
            max(emits_both) OVER (ORDER BY announced_at, event_id ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING) AS both_before,
            countIf(emits_both) OVER (ORDER BY announced_at, event_id ROWS BETWEEN 1 FOLLOWING AND UNBOUNDED FOLLOWING) AS later_both,
            argMin(greatest(announced_at, written_at), if(emits_both, announced_at, toDateTime64('2200-01-01 00:00:00.000', 3, 'UTC')))
                OVER (ORDER BY announced_at, event_id ROWS BETWEEN 1 FOLLOWING AND UNBOUNDED FOLLOWING) AS next_both_end
        FROM (
            SELECT
                JSONExtractString(body, 'event_id') AS event_id,
                JSONExtractString(JSONExtractString(body, 'payload'), 'commit') AS commit,
                parseDateTime64BestEffortOrZero(JSONExtractString(JSONExtractString(body, 'payload'), 'started_at'), 3, 'UTC') AS announced_at,
                written_at,
                hasAll(JSONExtract(JSONExtractString(body, 'payload'), 'emits', 'Array(String)'), ['step.recorded', 'plan.recorded']) AS emits_both
            FROM events.bus
            WHERE stream = 'ENVOY_NOTIFICATIONS'
                AND subject = 'notifications.dispatch.server.started'
                AND JSONExtractString(body, 'source') = 'dispatch'
                AND JSONExtractString(JSONExtractString(body, 'payload'), 'commit') != ''
            ORDER BY event_id, written_at
            LIMIT 1 BY event_id
        )
    )
    WHERE NOT emits_both AND both_before
)
ORDER BY announced_at$query$);
