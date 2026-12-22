-- Keep a terminal wake's identity through edits that do not change what the item waits on.
CREATE TABLE plan_goal_wakes (
    wake_id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    goal_id uuid NOT NULL REFERENCES dispatch_goals (goal_id) ON DELETE CASCADE,
    issue_key text NOT NULL REFERENCES issues (key) ON DELETE CASCADE,
    item_id uuid NOT NULL REFERENCES plan_owner_items (item_id) ON DELETE CASCADE,
    revision bigint NOT NULL CHECK (revision > 0),
    terminal boolean NOT NULL,
    reason text,
    due_at timestamptz,
    wait_started_at timestamptz,
    event_id bigint UNIQUE,
    holder_session text NOT NULL DEFAULT '',
    architect_route boolean NOT NULL DEFAULT false,
    delivery_session text,
    target_kind text,
    target_ref text,
    CHECK (terminal OR due_at IS NOT NULL),
    CHECK (terminal = (wait_started_at IS NOT NULL))
);

CREATE UNIQUE INDEX plan_goal_terminal_wake ON plan_goal_wakes (goal_id, item_id, revision) WHERE terminal;
CREATE UNIQUE INDEX plan_goal_check_wake ON plan_goal_wakes (goal_id, item_id, revision, due_at) WHERE NOT terminal;
CREATE INDEX plan_goal_wake_due ON plan_goal_wakes (due_at, wake_id) WHERE event_id IS NULL AND due_at IS NOT NULL;
CREATE INDEX plan_goal_wake_pending_item ON plan_goal_wakes (item_id) WHERE event_id IS NULL;
CREATE INDEX plan_goal_wake_pending_goal ON plan_goal_wakes (goal_id) WHERE event_id IS NULL;

CREATE TABLE plan_goal_wait_inputs (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    kind text NOT NULL CHECK (kind IN ('ask', 'issue', 'pull_request')),
    ref text NOT NULL,
    reason text NOT NULL,
    happened_at timestamptz NOT NULL
);

CREATE FUNCTION notify_plan_goal_wakes() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM inserted) THEN
        PERFORM pg_notify('plan_goal_wakes', '');
    END IF;
    RETURN NULL;
END;
$$;

CREATE TRIGGER wake_plan_goal_due AFTER INSERT ON plan_goal_wakes
    REFERENCING NEW TABLE AS inserted FOR EACH STATEMENT EXECUTE FUNCTION notify_plan_goal_wakes();
CREATE TRIGGER wake_plan_goal_input AFTER INSERT ON plan_goal_wait_inputs
    REFERENCING NEW TABLE AS inserted FOR EACH STATEMENT EXECUTE FUNCTION notify_plan_goal_wakes();

CREATE FUNCTION plan_goal_wait_event_input() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.type = 'issue.closed' AND NEW.issue_key IS NOT NULL THEN
        INSERT INTO plan_goal_wait_inputs (kind, ref, reason, happened_at)
        VALUES ('issue', NEW.issue_key, 'issue_done', NEW.created_at);
    ELSIF (NEW.payload->>'id') IS NOT NULL AND NEW.type IN ('ask.answered', 'ask.resolved') THEN
        INSERT INTO plan_goal_wait_inputs (kind, ref, reason, happened_at)
        VALUES ('ask', NEW.payload->>'id', replace(NEW.type, '.', '_'), NEW.created_at);
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER remember_plan_goal_wait_event AFTER INSERT ON events FOR EACH ROW
    WHEN (NEW.type IN ('ask.answered', 'ask.resolved', 'issue.closed'))
    EXECUTE FUNCTION plan_goal_wait_event_input();

CREATE FUNCTION plan_goal_wait_head_input() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE' AND OLD.state = NEW.state THEN
        RETURN NEW;
    END IF;
    INSERT INTO plan_goal_wait_inputs (kind, ref, reason, happened_at)
    VALUES ('pull_request', lower(NEW.repo) || '#' || NEW.number,
            CASE NEW.state WHEN 'merged' THEN 'pr_merged' ELSE 'pr_closed' END, clock_timestamp());
    RETURN NEW;
END;
$$;

CREATE TRIGGER remember_plan_goal_wait_head AFTER INSERT OR UPDATE OF state ON pull_request_heads FOR EACH ROW
    WHEN (NEW.state IN ('merged', 'closed')) EXECUTE FUNCTION plan_goal_wait_head_input();

-- The initial terminal probe runs after the owner's write commits. A concurrent terminal
-- transition records its own input. At least one pass then sees both committed records.
CREATE FUNCTION arm_plan_goal_item_wakes() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    active_goal uuid;
    previous_due timestamptz;
    previous_reason text;
    unchanged_wait boolean := false;
    writing_holder text;
BEGIN
    IF TG_OP = 'UPDATE' THEN
        IF OLD.revision = NEW.revision AND OLD.archived_at IS NOT DISTINCT FROM NEW.archived_at THEN
            RETURN NEW;
        END IF;
        unchanged_wait := OLD.state = 'waiting' AND NEW.state = 'waiting'
            AND OLD.waits_on = NEW.waits_on AND OLD.check_at = NEW.check_at
            AND OLD.holder_session = NEW.holder_session
            AND OLD.archived_at IS NULL AND NEW.archived_at IS NULL;
    END IF;
    SELECT goal_id INTO active_goal FROM dispatch_goals
        WHERE issue_key = NEW.issue_key AND ended_at IS NULL;
    IF unchanged_wait AND active_goal IS NOT NULL THEN
        SELECT due_at, reason INTO previous_due, previous_reason FROM plan_goal_wakes
            WHERE item_id = NEW.item_id AND goal_id = active_goal AND NOT terminal AND event_id IS NULL
            ORDER BY due_at LIMIT 1;
        UPDATE plan_goal_wakes SET revision = NEW.revision
            WHERE item_id = NEW.item_id AND goal_id = active_goal AND terminal AND event_id IS NULL;
    END IF;
    IF TG_OP = 'UPDATE' THEN
        DELETE FROM plan_goal_wakes WHERE item_id = NEW.item_id AND event_id IS NULL
            AND (NOT terminal OR NOT unchanged_wait);
    END IF;
    IF NEW.state <> 'waiting' OR NEW.archived_at IS NOT NULL OR active_goal IS NULL THEN
        RETURN NEW;
    END IF;
    IF NOT unchanged_wait AND NEW.waits_on->>'kind' <> 'time' THEN
        INSERT INTO plan_goal_wakes (goal_id, issue_key, item_id, revision, terminal, due_at, wait_started_at)
        VALUES (active_goal, NEW.issue_key, NEW.item_id, NEW.revision, true, clock_timestamp(), NEW.updated_at)
        ON CONFLICT DO NOTHING;
    END IF;
    writing_holder := CASE
        WHEN NEW.updated_by->>'kind' = 'session' AND NEW.updated_by->>'proven' = 'true'
            THEN NEW.updated_by->>'id'
        WHEN NEW.updated_by->>'kind' = 'user' AND NEW.updated_by->'act'->>'session_proven' = 'true'
            THEN NEW.updated_by->'act'->>'session'
    END;
    -- A holder who checked in after the first reminder stops its repeats unless the wait changed.
    -- An unrelated edit must not rewind the already armed hourly clock.
    IF previous_reason IS DISTINCT FROM 'check_repeat' OR writing_holder IS DISTINCT FROM NEW.holder_session THEN
        IF previous_due IS NOT NULL OR NOT unchanged_wait OR NOT EXISTS (
            SELECT 1 FROM plan_goal_wakes WHERE goal_id = active_goal AND item_id = NEW.item_id
                AND NOT terminal AND event_id IS NOT NULL AND due_at >= NEW.check_at
        ) THEN
            INSERT INTO plan_goal_wakes (goal_id, issue_key, item_id, revision, terminal, reason, due_at)
            VALUES (active_goal, NEW.issue_key, NEW.item_id, NEW.revision, false,
                    coalesce(previous_reason, 'check_due'), coalesce(previous_due, NEW.check_at))
            ON CONFLICT DO NOTHING;
        END IF;
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER arm_plan_goal_wait AFTER INSERT OR UPDATE OF revision, archived_at ON plan_owner_items
    FOR EACH ROW EXECUTE FUNCTION arm_plan_goal_item_wakes();

CREATE FUNCTION arm_plan_goal_wakes() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.ended_at IS NOT NULL THEN
        DELETE FROM plan_goal_wakes WHERE goal_id = NEW.goal_id AND event_id IS NULL;
        RETURN NEW;
    END IF;
    INSERT INTO plan_goal_wakes (goal_id, issue_key, item_id, revision, terminal, reason, due_at, wait_started_at)
    SELECT NEW.goal_id, i.issue_key, i.item_id, i.revision, lane.terminal,
           CASE WHEN NOT lane.terminal THEN 'check_due' END,
           CASE WHEN lane.terminal THEN clock_timestamp() ELSE i.check_at END,
           CASE WHEN lane.terminal THEN i.updated_at END
    FROM plan_owner_items i CROSS JOIN (VALUES (false), (true)) AS lane(terminal)
    WHERE i.issue_key = NEW.issue_key AND i.state = 'waiting' AND i.archived_at IS NULL
      AND (NOT lane.terminal OR i.waits_on->>'kind' <> 'time')
    ON CONFLICT DO NOTHING;
    RETURN NEW;
END;
$$;

CREATE TRIGGER arm_plan_goal_wakes AFTER INSERT OR UPDATE OF ended_at ON dispatch_goals
    FOR EACH ROW EXECUTE FUNCTION arm_plan_goal_wakes();

-- A Dispatch that already issued goals can have waits when this migration first runs.
INSERT INTO plan_goal_wakes (goal_id, issue_key, item_id, revision, terminal, reason, due_at, wait_started_at)
SELECT g.goal_id, i.issue_key, i.item_id, i.revision, lane.terminal,
       CASE WHEN NOT lane.terminal THEN 'check_due' END,
       CASE WHEN lane.terminal THEN clock_timestamp() ELSE i.check_at END,
       CASE WHEN lane.terminal THEN i.updated_at END
FROM plan_owner_items i JOIN dispatch_goals g USING (issue_key)
CROSS JOIN (VALUES (false), (true)) AS lane(terminal)
WHERE i.state = 'waiting' AND i.archived_at IS NULL AND g.ended_at IS NULL
  AND (NOT lane.terminal OR i.waits_on->>'kind' <> 'time')
ON CONFLICT DO NOTHING;
