import { expect, test } from "bun:test";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { renderEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";

const skill = new URL("../../../skills/owner-proxy/scripts/", import.meta.url);
const session = "22b9f10c-ec88-4aa1-b4e7-d0311fbfb477";
const at = "2026-03-02T22:00:00.000Z";
const item = "dispatch://EXAMPLE-42/ask/f84dafab-9bbf-4085-92ee-dd7ad2897e49";
const id = "01ARZ3NDEKTSV4RRFFQ69G5FAV";

async function withLedger(run: (directory: string, ledger: string) => Promise<void>) {
  const directory = await mkdtemp(join(tmpdir(), "follow-direct-ledger-"));
  try {
    const ledger = join(directory, "ledger.md");
    const entry = renderEntry({
      type: "decision_observed",
      kind: "questions",
      id,
      at,
      session,
      actor: `agent:${session}`,
      item,
      project: "EXAMPLE",
      revision: null,
      mode: "shadow",
      decision: {
        kind: "questions",
        item,
        project: "EXAMPLE",
        revision: null,
        at,
        outcome: "answered",
        receipt: "/api/v2/events/42",
      },
    });
    const pending = renderEntry({
      type: "deployment_pending",
      kind: "deployments",
      id: "01ARZ3NDEKTSV4RRFFQ69G5FAW",
      at,
      session,
      actor: `agent:${session}`,
      mode: "shadow",
      project: "EXAMPLE",
      item: "https://github.com/example/service/actions/runs/23#environment-8",
      revision: { run_id: 23, run_attempt: 2, environment_id: 8 },
      pending: { at, receipt: "/runs/23/pending_deployments", reviews: [] },
    });
    await writeFile(
      ledger,
      `# ${at.slice(0, 10)}\n\n## questions\n${entry}\n\n## deployments\n${pending}\n`
    );
    await run(directory, ledger);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
}

async function invoke(args: string[], directory: string) {
  const child = Bun.spawn([process.execPath, ...args], {
    env: { ...process.env, XDG_STATE_HOME: directory, XDG_CONFIG_HOME: directory },
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { code, stdout, stderr };
}

test("a standalone ledger reader recognizes an observed decision without the proxy command table", async () => {
  await withLedger(async (directory, ledger) => {
    const source = new URL("lib/ledger.ts", skill).pathname;
    const result = await invoke(
      [
        "-e",
        `import { openLedger } from ${JSON.stringify(source)};
      console.log(JSON.stringify(await openLedger(${JSON.stringify(ledger)}).readDays()));`,
      ],
      directory
    );
    expect(result.code, result.stderr).toBe(0);
    expect(JSON.parse(result.stdout)).toMatchObject([
      { id, decision: { receipt: "/api/v2/events/42" } },
      { type: "deployment_pending", pending: { receipt: "/runs/23/pending_deployments" } },
    ]);
  });
});

test("a resumed judge reads a ledger with a follow-through decision before testing its own claim", async () => {
  await withLedger(async (directory, ledger) => {
    const job = join(directory, "legion", "owner-proxy", "judges", session);
    await mkdir(job, { recursive: true });
    const configPath = join(directory, "owner-proxy.yaml");
    await writeFile(
      configPath,
      JSON.stringify({
        owner: { email: "owner@example.org", github: "example-owner" },
        model: "fixture/model",
        ledger,
        kinds: {
          approvals: "off",
          questions: "shadow",
          code_owner_reviews: "off",
          deployments: "off",
        },
      })
    );
    await writeFile(
      join(job, "job.json"),
      JSON.stringify({
        session,
        configPath,
        ledger,
        started: at,
        work: {
          kind: "questions",
          item: item.replace("EXAMPLE-42", "EXAMPLE-43"),
          revision: null,
          project: "EXAMPLE",
          mode: "shadow",
          reason: "resume",
          entry_id: null,
          arrived: at,
          free_at: null,
        },
      })
    );
    const result = await invoke(
      [new URL("lib/judge-run.ts", skill).pathname, session, "resume"],
      directory
    );
    expect(result.code, result.stderr).toBe(0);
  });
});
