import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { WorkItem } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { item as deployment } from "./github-deployment-packet-fixture.ts";

const review = {
  ...deployment,
  kind: "code_owner_reviews",
  item: "https://github.com/example/service/pull/23",
  revision: "a".repeat(40),
  arrived: "2026-12-01T00:19:00.123456Z",
} satisfies WorkItem;
const waitingDeployment = {
  ...deployment,
  arrived: null,
  observed_at: "2026-12-01T00:20:00.123456Z",
  observation_source: "/repos/example/service/actions/runs/40/pending_deployments",
} satisfies WorkItem;

test.each([review, waitingDeployment])("a $kind packet seals the claimed request", async (item) => {
  const directory = await mkdtemp(join(tmpdir(), "github-judge-claim-"));
  const configPath = join(directory, "config.json");
  try {
    await writeFile(
      configPath,
      JSON.stringify({
        ledger: join(directory, "ledger.md"),
        owner: { github: "owner", email: "owner@example.com" },
        model: "fixture",
        kinds: {
          approvals: "off",
          questions: "off",
          code_owner_reviews: "shadow",
          deployments: "shadow",
        },
        github: { orgs: ["example"], deploy_repositories: [{ repository: "example/service" }] },
        report_to: "dispatch://EXAMPLE-1",
      })
    );
    // Keep the real claim and packet checks while ending the worker before it asks a model.
    const flock = Bun.which("flock");
    if (!flock) throw new Error("flock is required for the judge claim test");
    await writeFile(
      join(directory, "flock"),
      '#!/usr/bin/env bash\ncase "$3" in */process.lock) exit 0;; esac\nexec "$CLAIM_FIXTURE_FLOCK" "$@"\n',
      { mode: 0o700 }
    );
    const child = Bun.spawn(
      [
        process.execPath,
        join(import.meta.dir, "fixtures/github-judge-claim.ts"),
        configPath,
        JSON.stringify(item),
      ],
      {
        env: {
          ...process.env,
          XDG_STATE_HOME: directory,
          PATH: `${directory}:${process.env.PATH}`,
          CLAIM_FIXTURE_FLOCK: flock,
        },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    const [status, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    expect(status, stderr).toBe(0);
    const { exitCode, claims, session, facts, argument } = JSON.parse(stdout);
    expect(exitCode).toBe(0);
    const identity = {
      kind: item.kind,
      item: item.item,
      project: item.project,
      revision: item.revision,
      arrived: item.arrived,
    };
    expect(claims).toHaveLength(1);
    expect(claims[0]).toMatchObject({ ...identity, judge_session: session });
    expect(facts.item).toMatchObject(identity);
    expect(argument.binding).toEqual(identity);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});
