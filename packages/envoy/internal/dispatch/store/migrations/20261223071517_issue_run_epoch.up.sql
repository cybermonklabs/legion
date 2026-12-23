-- Record each issue's workflow mode and epochs. Constant defaults initialize existing issues
-- and let an earlier Dispatch build continue to insert issues during a rolling release.
ALTER TABLE issues
    ADD COLUMN run_epoch bigint NOT NULL DEFAULT 1,
    ADD COLUMN mode text NOT NULL DEFAULT 'a1',
    ADD COLUMN mode_epoch bigint NOT NULL DEFAULT 1,
    ADD COLUMN mode_state text NOT NULL DEFAULT 'active';
