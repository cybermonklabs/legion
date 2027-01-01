import { expect, test } from "bun:test";
import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import type { ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { nextSpecRoundWork } from "../../../skills/owner-proxy/scripts/lib/spec-round-work.ts";

const previous = { DEMO: ["dispatch://DEMO/artifact/spec-guidance-md@v3"] };
const current = { DEMO: ["dispatch://DEMO/artifact/spec-guidance-md@v4"] };
const before = "2026-01-01T03:00:00.000Z";
const approvedAt = "2026-01-02T02:00:00.000Z";
const scheduledAt = "2026-01-02T03:00:00.000Z";
const config = { review_at: "03:00Z" } as ProxyConfig;
const temporary = temporaryDirectories("spec-round-wake");

test("the launcher schedules an approved Spec edit at the next review wake", async () => {
  const directory = temporary();
  const artifact = "0c87d32a-4adb-4ec5-ae9c-9de6295de170";
  const owner = "owner@example.test";
  const actor = { kind: "user", id: owner };
  const slug = "spec-guidance-md";
  const ref = `dispatch://DEMO/artifact/${slug}`;
  const approvals = [
    { version: 4, at: approvedAt },
    { version: 3, at: before },
  ].map(({ version, at }) => ({
    seq: version,
    type: "artifact.approved",
    created_at: at,
    payload: { artifact_id: artifact, version, actor, kind: "person" },
  }));
  const quoted = (value: string) => `'${value.replaceAll("'", "'\\''")}'`;
  const routes = [
    [
      `/api/v1/projects/DEMO/artifacts/${slug}`,
      { id: artifact, project: "DEMO", issue_key: null, slug, kind: "doc" },
      [before, scheduledAt],
    ],
    [`/api/v1/artifacts/${artifact}/events?order=desc&limit=100`, approvals.slice(1), [before]],
    [`/api/v1/artifacts/${artifact}/events?order=desc&limit=100`, approvals, [scheduledAt]],
    ...approvals.map(
      ({ seq, created_at }) =>
        [
          `/api/v1/artifacts/${artifact}/versions/${seq}?blocks=true`,
          { number: seq, created_at, markdown: "Approved guidance" },
          [seq === 3 ? before : scheduledAt],
        ] as const
    ),
  ] as const;
  const cases = routes.flatMap(([path, body, times]) =>
    times.map((at) => {
      const query = path.includes("?") ? "&" : "?";
      return `${quoted(`${path}${query}as_of=${encodeURIComponent(at)}`)}) printf '%s\\n' ${quoted(JSON.stringify(body))} ;;`;
    })
  );
  await writeFile(
    join(directory, "dispatch"),
    `#!/bin/sh\ncase "$3" in\n${cases.join("\n")}\n*) exit 2 ;;\nesac\n`,
    { mode: 0o700 }
  );
  const launcher = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url);
  const hooks = new URL("../../../skills/owner-proxy/scripts/lib/wake-hooks.ts", import.meta.url);
  const program = `
    await import(${JSON.stringify(launcher.href)});
    process.exitCode = 0;
    const { wakeHooks } = await import(${JSON.stringify(hooks.href)});
    const config = ${JSON.stringify({ ...config, owner: { email: owner }, specs: { DEMO: [ref] } })};
    const records = ${JSON.stringify(receipts(previous, before))};
    const ledger = { readDays: async () => records };
    async function schedule(at) {
      const now = new Date(at);
      for (const hook of wakeHooks) {
        await hook.onPeriodicWake?.({ config, ledger, now, session: "fixture" });
      }
      return wakeHooks.flatMap(hook => hook.scheduledWork?.({ config, records, now }) ?? []);
    }
    console.log(JSON.stringify([
      await schedule("2026-01-02T02:59:59Z"),
      await schedule(${JSON.stringify(scheduledAt)}),
    ]));
  `;
  const child = Bun.spawn([process.execPath, "-e", program], {
    env: { ...process.env, PATH: `${directory}:${process.env.PATH}` },
    stdout: "pipe",
    stderr: "pipe",
  });
  const [status, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  expect(status, stderr).toBe(0);
  expect(JSON.parse(stdout.trimEnd().split("\n").at(-1) ?? ""), stderr).toMatchObject([
    [],
    [{ kind: "spec_round", free_at: scheduledAt, revision: { previous, current, scheduledAt } }],
  ]);
});

function receipts(versions: typeof previous, at: string): ProxyEntry[] {
  return ["approvals", "questions"].map((kind) => ({
    type: "round",
    kind,
    id: kind,
    actor: "fixture",
    session: "fixture",
    at,
    measurement: "historical",
    measured_at: at,
    spec_guidance_at: at,
    spec_versions: { current: versions },
  }));
}

async function read(
  _config: ProxyConfig,
  _project: string,
  { guidanceAt }: { guidanceAt: string }
) {
  const changed = Date.parse(guidanceAt) >= Date.parse(approvedAt);
  return {
    documents: [
      {
        version: changed ? 4 : 3,
        approvedAt: changed ? approvedAt : before,
        artifact: "fixture-artifact",
        ref: "dispatch://DEMO/artifact/spec-guidance-md",
      },
    ],
  };
}

test("the existing wake receives the paired Spec round at the first review after approval", async () => {
  const old = receipts(previous, before);
  expect(
    await nextSpecRoundWork(config, old, new Date("2026-01-02T02:59:59Z"), ["DEMO"], read)
  ).toBeUndefined();
  expect(await nextSpecRoundWork(config, old, new Date(scheduledAt), ["DEMO"], read)).toMatchObject(
    {
      kind: "spec_round",
      reason: "review",
      free_at: scheduledAt,
      revision: { previous, current, editedAt: approvedAt, scheduledAt },
    }
  );
  const recorded = [...old, ...receipts(current, scheduledAt)];
  expect(
    await nextSpecRoundWork(config, recorded, new Date("2026-01-03T04:00:00Z"), ["DEMO"], read)
  ).toBeUndefined();
});

test("a late wake scores the version that was approved at its due review slot", async () => {
  const laterEdit = "2026-01-02T04:00:00Z";
  const readAfterAnotherEdit: typeof read = async (config, project, input) => {
    const selection = await read(config, project, input);
    if (Date.parse(input.guidanceAt) >= Date.parse(laterEdit)) {
      selection.documents[0].approvedAt = laterEdit;
      selection.documents[0].version = 5;
    }
    return selection;
  };
  expect(
    await nextSpecRoundWork(
      config,
      receipts(previous, before),
      new Date("2026-01-02T04:15:00Z"),
      ["DEMO"],
      readAfterAnotherEdit
    )
  ).toMatchObject({ free_at: scheduledAt, revision: { current, editedAt: approvedAt } });
});

test("a receipt without fixed version pins does not establish a measured baseline", async () => {
  const rows = receipts(previous, before).map(({ spec_versions, spec_guidance_at, ...row }) => row);
  expect(
    await nextSpecRoundWork(config, rows, new Date(scheduledAt), ["DEMO"], read)
  ).toBeUndefined();
});

test("an approval one microsecond after the previous cutoff queues a round", async () => {
  const changed = "2026-01-01T03:00:00.000001Z";
  const readMicrosecondEdit: typeof read = async (config, project, input) => {
    if (input.guidanceAt === before) return read(config, project, input);
    const result = await read(config, project, { guidanceAt: scheduledAt });
    result.documents[0].approvedAt = changed;
    return result;
  };
  expect(
    await nextSpecRoundWork(
      config,
      receipts(previous, before),
      new Date(scheduledAt),
      ["DEMO"],
      readMicrosecondEdit
    )
  ).toMatchObject({ free_at: scheduledAt, revision: { previous, current, editedAt: changed } });
});

test("delayed adoption of an older receipt cannot repeat a completed slot", async () => {
  const delayedAt = "2026-01-03T04:00:00Z";
  const delayed = receipts(previous, before).map((row) => ({ ...row, at: delayedAt }));
  const rows = [...receipts(current, scheduledAt), ...delayed];
  expect(
    await nextSpecRoundWork(config, rows, new Date(delayedAt), ["DEMO"], read)
  ).toBeUndefined();
});

test("a later measurement of an older Spec cutoff cannot reopen a completed slot", async () => {
  const measuredAt = "2026-01-03T04:00:00Z";
  const retrospective = receipts(previous, before).map((row) => ({
    ...row,
    at: measuredAt,
    measured_at: measuredAt,
  }));
  const [approval, question] = receipts(current, scheduledAt);
  const now = new Date(measuredAt);
  expect(
    await nextSpecRoundWork(config, [...retrospective, approval], now, ["DEMO"], read)
  ).toMatchObject({ free_at: scheduledAt, revision: { previous, current } });
  expect(
    await nextSpecRoundWork(config, [approval, question, ...retrospective], now, ["DEMO"], read)
  ).toBeUndefined();
});
