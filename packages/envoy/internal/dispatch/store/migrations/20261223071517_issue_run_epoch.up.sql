-- Missing engine state means A1 and epoch 1, including for issues an earlier release creates.
CREATE TABLE issue_engine_state (
    issue_key text PRIMARY KEY REFERENCES issues(key) ON DELETE CASCADE,
    run_epoch bigint NOT NULL DEFAULT 1,
    mode text NOT NULL DEFAULT 'a1',
    mode_epoch bigint NOT NULL DEFAULT 1
);
