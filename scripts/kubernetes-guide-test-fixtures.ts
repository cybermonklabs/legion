import { spawnSync } from "node:child_process";

/** A guide with procedures, a later-way-back ledger and an inline migration list. */
export const OLD = `# Legion on Kubernetes

### Idle release

An issue pod that no role is using is released.

#### Rolling back idle release

Re-pin the earlier image, then see [Idle release](#idle-release).
The next release's own steps are in [Rolling back the release that records each step](#rolling-back-the-release-that-records-each-step).

#### Rolling back the release that records each step

Run this, as [the e2e README](../scripts/e2e/README.md) says:

\`\`\`sql
-- [not a link](#idle-release)
delete from outbox where kind = 'step_record';
\`\`\`

### Pinning a release that drops what a running pod still uses

The test runs no way back but the two blocks.
A rollback of a store that #4903's release migrated runs the way back in the header of \`20990101000002_second.up.sql\` first.
\`20990101000001_first.up.sql\`, of #5278's release, carries no way back.

To roll a release at contract 94 back to contract 87, stop the daemon.
The migrations recorded above this one are these.
20990101000001_first adds a column and touches none of the six, so the block holds over it.
20990101000002_second adds a table and touches none of the six.
So the block holds over it, and a rollback past it takes the steps of [its section](#rolling-back-the-release-that-records-each-step).
The \`20261111225552\` is the identifier of \`20261111225552_phase_entry.up.sql\`.
`;

export const STUBS = new Set([
  "Rolling back idle release",
  "Rolling back the release that records each step",
]);

/** The deadline of a test that runs Git and the command several times. */
export const GIT_DEADLINE = 60_000;

/** Git, in `cwd`, returning its text output for assertions. */
export function git(cwd: string, ...args: string[]) {
  const result = spawnSync(
    "git",
    ["-c", "user.name=t", "-c", "user.email=t@example.com", ...args],
    {
      cwd,
      encoding: "utf8",
    }
  );
  return { exitCode: result.status ?? -1, stdout: result.stdout, stderr: result.stderr };
}
