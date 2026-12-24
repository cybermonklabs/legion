-- The operator can change the mode of new issues. Projects with no state row default to A1.
CREATE TABLE project_engine_state (
    project_key text PRIMARY KEY REFERENCES projects(key) ON DELETE CASCADE,
    default_mode text NOT NULL DEFAULT 'a1'
);
