CREATE TABLE dispatch_goals (
    goal_id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    issue_key text NOT NULL REFERENCES issues (key) ON DELETE CASCADE,
    holder_kind text NOT NULL,
    holder_session text,
    started_by jsonb NOT NULL,
    started_at timestamptz NOT NULL,
    ended_at timestamptz,
    end_reason text,
    open_item_ids text[] NOT NULL DEFAULT '{}',
    CONSTRAINT dispatch_goals_holder_check CHECK (
        (holder_kind = 'session' AND COALESCE(holder_session, '') <> '')
        OR (holder_kind = 'architect_role' AND holder_session IS NULL)
    ),
    CONSTRAINT dispatch_goals_end_check CHECK ((ended_at IS NULL) = (end_reason IS NULL))
);

CREATE UNIQUE INDEX dispatch_goals_active_issue ON dispatch_goals (issue_key) WHERE ended_at IS NULL;
CREATE UNIQUE INDEX dispatch_goals_active_session ON dispatch_goals (holder_session)
    WHERE ended_at IS NULL AND holder_kind = 'session';
CREATE INDEX dispatch_goals_issue_history ON dispatch_goals (issue_key, started_at DESC, goal_id DESC);

CREATE TABLE dispatch_goal_local_ends (
    goal_id uuid NOT NULL REFERENCES dispatch_goals (goal_id) ON DELETE CASCADE,
    session_id text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('complete', 'drop')),
    host_goal_id text NOT NULL,
    recorded_at timestamptz NOT NULL,
    PRIMARY KEY (goal_id, session_id, host_goal_id, kind)
);
