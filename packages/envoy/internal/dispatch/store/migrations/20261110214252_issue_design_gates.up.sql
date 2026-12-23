-- replaces: 20261110214252_issue_design_gates.up.sql sha256:7177437d6d78c81ab8bbbe7ae05ab0bc3c7b7da99453a725a739d0f71ee5ba97
--
-- 20261110214252_issue_design_gates.up.sql — the document each design-gate step records on an issue.
--
-- INFRA-1727: a project's row names the steps the Legion deployment that serves it gates, in the
-- order it gates them (projects.gated_steps, 20261105204141_project_gated_steps.up.sql). This
-- table names, issue by issue, which document each of those steps records there: `criteria` the
-- issue's Verification document, `spec` its primary document, and, when this migration shipped,
-- `decisions` its decisions document. That step is retired: the writes admit it and drop it, and
-- every read leaves out a stored row of it (api/issue_design_gates.go). Dispatch's
-- `superseded_approval` write advice reads the table, so a design-gate clause is printed for a
-- document a gate on that issue really records and for no other.
--
-- The key is (issue, step): a step records one document of an issue, and the daemon publishes an
-- issue's whole set at once (PUT /api/v1/issues/{key}/design-gates, api/issue_design_gates.go).
-- The issue cascades, since the record has nothing to say once the issue it is about is gone.
-- The check holds step to the three steps Legion knew when this migration shipped, as
-- projects.gated_steps' own check does, so a misspelt step is refused where it is written rather
-- than read as a step nobody gates. It still admits the retired `decisions`;
-- model.GatedStepsKnown names the steps Legion knows now.
--
-- artifact_id carries no foreign key, because the row is no claim about this issue's own
-- documents: a hand-over records a root issue's document on a child, so the id need not be a
-- document of the issue that records it, and the table would have to hold a key that says
-- nothing about where the document belongs. No reader of the id needs one: every read of an
-- issue's gates takes it as it was published (issueDesignGatesStatement), and the advice reads
-- only the rows whose id is the document it is writing about (supersededApprovalGates), so it
-- prints the clause for that document alone.
--
-- The row is the daemon's own fact, not a person's: it is what that deployment's gate recorded,
-- republished whenever the daemon says so. Both writes of the set go through writeDesignGates:
-- PUT /api/v1/issues/{key}/design-gates and PATCH /api/v2/issues/{key} with design_gates. It
-- appends no issue event (api/issue_design_gates.go says why). Where a write changes the record,
-- it appends a design_gate_changes row (20261217165231_design_gate_changes) instead.
--
-- A new table no earlier release names: nothing existing is read or rewritten, and the release
-- before this one neither reads nor writes it, so it rolls
-- (`internal/dispatch/store/README.md`). The
-- foreign key holds issues in SHARE ROW EXCLUSIVE for the migration's short transaction, so an
-- issue write waits behind it while a read does not. The identifier is the UTC moment this was
-- written, as `migrationid` requires of every migration past the numbered series, which closed at
-- 0161 (`internal/dispatch/store/README.md`).
-- replaces: 20261110214252_issue_design_gates.up.sql sha256:a82a83d31476a605225d743456731ba9eb69785fc53b2af437814891006a4f5e
-- replaces: 20261110214252_issue_design_gates.up.sql sha256:9345eee78985395d3ae91d55510e0aa40b97548ba704ebd7b9dcd61542f45bef
create table design_gates (
  issue text not null references issues(key) on delete cascade,
  step text not null check (step in ('decisions', 'criteria', 'spec')),
  artifact_id text not null,
  primary key (issue, step)
);

-- The advice reads the table by document, not by issue: `superseded_approval` asks which issues'
-- gates record the document it is writing about (api/write_advice.go, supersededApprovalGates),
-- and the primary key answers nothing about artifact_id. That read runs inside the advice's
-- savepoint under a 500 ms statement_timeout, where a scan of every gate row would cost the whole
-- gate clause the advice exists to print, so the one column that reader filters by holds an index
-- of its own. The table is new and empty, so the index is built with it.
create index design_gates_artifact_id_idx on design_gates (artifact_id);
