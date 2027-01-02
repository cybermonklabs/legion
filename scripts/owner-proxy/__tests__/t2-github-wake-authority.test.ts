import { expect, test } from "bun:test";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const scripts = new URL("../../../skills/owner-proxy/scripts/", import.meta.url);
const cli = new URL("owner-proxy.ts", scripts).pathname;
const session = "00000000-0000-0000-0000-000000000001";
const kind = "code_owner_reviews";
const repository = "example/service";
const item = `https://github.com/${repository}/pull/7`;
const independent = `https://github.com/${repository}/pull/8`;
const other = "https://github.com/other/service/pull/8";
const project = `github:${repository}`;

const registration = `
import { registerSource } from ${JSON.stringify(new URL("kinds/registry.ts", scripts).pathname)};
import { registerWakeHooks } from ${JSON.stringify(new URL("lib/wake-hooks.ts", scripts).pathname)};
const kind = ${JSON.stringify(kind)};
const repo = ${JSON.stringify(repository)};
const held = ${JSON.stringify(item)};
registerSource({
  kind,
  async readWaiting() { throw new Error("A GitHub delivery must not poll."); },
  async readFull() { throw new Error("A GitHub delivery must not reconcile."); },
  namedRead(delivery) {
    return {
      item: held,
      async read() {
        if (delivery.repository !== repo || delivery.number !== 7 || delivery.action !== "review_requested") {
          throw new Error("Unexpected GitHub delivery: " + JSON.stringify(delivery));
        }
        return { item: { item: held, project: process.env.FIXTURE_PROJECT, arrived: delivery.at, revision: "head-7" } };
      },
    };
  },
});
if (process.env.FIXTURE_OWNER_HOLD === "yes") {
  registerWakeHooks({
    async beforeWork(_input, state) {
      const found = state.records.find((entry) => entry.type === "found" && entry.item === held);
      if (!found) throw new Error("The owner hold ran before discovery.");
      state.ownerHolds.push((kindName, ref) => kindName === kind && ref === found.item);
    },
  });
}
`;

const broker = `#!/bin/sh
case "$1 $2" in
  'self --json') printf '%s\\n' "$FIXTURE_GRANTS" ;;
  '--grant read-grant'|'--grant write-grant'|'--grant other-grant') exit 0 ;;
  'request WRITER')
    printf '%s\\n' '{"state":"pending","request_id":"renewal"}'
    exit 75 ;;
  *) exit 92 ;;
esac
`;

test.each([
  [
    "live grants",
    [
      [item, "decide"],
      [independent, "decide"],
    ],
  ],
  [
    "a read-only receipt for the write credential",
    [
      [item, "shadow"],
      [independent, "shadow"],
    ],
  ],
  [
    "an expired write grant",
    [
      [item, "shadow"],
      [independent, "shadow"],
    ],
  ],
  ["an exact owner hold", [[independent, "decide"]]],
  [
    "a write grant for a different organization",
    [
      [item, "shadow"],
      [other, "decide"],
    ],
  ],
] as const)("GitHub delivery wake applies %s to the public work queue", async (scenario, work) => {
  const dir = mkdtempSync(join(memoryRoot(), "owner-proxy-github-wake-"));
  try {
    const config = join(dir, "config.yaml");
    const path = join(dir, "ledger.md");
    const preload = join(dir, "register.ts");
    const differentOrg = scenario === "a write grant for a different organization";
    const mappedProject = differentOrg ? "LOCAL" : project;
    const now = Date.now();
    const at = (offset: number) => new Date(now + offset).toISOString();
    writeFileSync(
      config,
      JSON.stringify({
        owner: { email: "owner@example.org", github: "example-owner" },
        ledger: path,
        report_to: `file:${join(dir, "failures.jsonl")}`,
        model: "fixture/model",
        kinds: {
          approvals: "off",
          questions: "off",
          code_owner_reviews: "decide",
          deployments: "off",
        },
        github: { orgs: differentOrg ? ["example", "other"] : ["example"] },
        credentials: {
          github: {
            example: { read: "READER", write: "WRITER" },
            ...(differentOrg && { other: "OTHER" }),
          },
        },
      })
    );
    writeFileSync(preload, registration);
    writeFileSync(join(dir, "agent-secrets"), broker, { mode: 0o700 });
    if (differentOrg) {
      const items = [
        { key: "LOCAL", default_repository: "example/service" },
        { key: "REMOTE", default_repository: "other/service" },
      ].map((item) => ({
        ...item,
        name: item.key,
        open_asks: 0,
        gated_steps: [],
        proven_sessions: false,
        created_at: at(-4000),
      }));
      writeFileSync(
        join(dir, "dispatch"),
        `#!/bin/sh
if [ "$*" != 'api --path /api/v2/projects?limit=200' ]; then exit 92; fi
printf '%s\\n' '${JSON.stringify({ items, total: 2, next: null })}'
`,
        { mode: 0o700 }
      );
    }
    const ledger = openLedger(path);
    const identity = { actor: session, session };
    const report = "dispatch://EXAMPLE/artifact/shadow-round-md";
    const round = await ledger.append(
      newEntry({
        ...identity,
        kind,
        type: "round",
        measurement: "shadow",
        at: at(-4000),
        state: "met",
        owner_answers: 10,
        report,
      })
    );
    await ledger.append(
      newEntry({
        ...identity,
        kind,
        type: "shadow_report",
        at: at(-3000),
        answered_at: at(-3000),
        round_id: round.id,
        report,
      })
    );
    await ledger.append(
      newEntry({
        ...identity,
        kind: "proxy",
        type: "start",
        at: at(-2000),
        grants: [
          { secret: "READER", permission: "read", request_id: "read-request" },
          {
            secret: "WRITER",
            permission:
              scenario === "a read-only receipt for the write credential" ? "read" : "write",
            request_id: "write-request",
          },
          ...(differentOrg
            ? [
                { secret: "OTHER", permission: "read", request_id: "other-request" },
                { secret: "OTHER", permission: "write", request_id: "other-request" },
              ]
            : []),
        ],
      })
    );
    await ledger.append(
      newEntry({
        ...identity,
        kind,
        type: "found",
        at: at(-1000),
        item: differentOrg ? other : independent,
        project: differentOrg ? "REMOTE" : project,
        arrived: at(-500),
        revision: "head-8",
        free_at: at(-1000),
        mode: "shadow",
      })
    );
    const child = Bun.spawn(
      [
        process.execPath,
        "--preload",
        preload,
        cli,
        "wake",
        "--config",
        config,
        "--github-event-json",
        "-",
      ],
      {
        env: {
          ...process.env,
          PATH: `${dir}:${process.env.PATH}`,
          XDG_STATE_HOME: join(dir, "state"),
          OMP_SESSION_ID: session,
          FIXTURE_PROJECT: mappedProject,
          FIXTURE_OWNER_HOLD: scenario === "an exact owner hold" ? "yes" : "no",
          FIXTURE_GRANTS: JSON.stringify({
            grants: [
              {
                grant_id: "read-grant",
                request_id: "read-request",
                expires_at: null,
                session_id: session,
              },
              ...(differentOrg
                ? [
                    {
                      grant_id: "other-grant",
                      request_id: "other-request",
                      expires_at: null,
                      session_id: session,
                    },
                  ]
                : [
                    {
                      grant_id: "write-grant",
                      request_id: "write-request",
                      session_id: session,
                      expires_at: scenario === "an expired write grant" ? at(-1) : null,
                    },
                  ]),
            ],
          }),
        },
        stdin: new Blob([
          JSON.stringify({ repository, number: 7, at: at(-750), action: "review_requested" }),
        ]),
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    const [code, out, err] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    if (code !== 0) throw new Error(`${out}\n${err}`);
    const result = JSON.parse(out);
    expect(typeof result.wake).toBe("string");
    expect(result).toMatchObject({ sources: {}, cursor: null });
    expect(
      result.work.map(({ item, mode }: { item: string; mode: string }) => [item, mode]).sort()
    ).toEqual(work);
    const records = await ledger.readDays();
    expect(records.filter((entry) => entry.type === "found" && entry.item === item)).toMatchObject([
      { kind, item, project: mappedProject, found_by: "event", revision: "head-7" },
    ]);
    expect(records.find(({ id }) => id === result.wake)?.work).toEqual(result.work);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});
