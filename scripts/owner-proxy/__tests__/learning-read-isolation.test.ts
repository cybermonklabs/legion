import { expect, test } from "bun:test";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const command = new URL(
  "../../../skills/owner-proxy/scripts/lib/learning-command.ts",
  import.meta.url
).pathname;
const configModule = new URL("../../../skills/owner-proxy/scripts/lib/config.ts", import.meta.url)
  .pathname;
const ledgerModule = new URL("../../../skills/owner-proxy/scripts/lib/ledger.ts", import.meta.url)
  .pathname;

test("an unreadable lesson publication does not block an independent owner's deployment decision", async () => {
  const dir = await mkdtemp(join(tmpdir(), "owner-proxy-learning-isolation-"));
  try {
    const path = join(dir, "ledger.md");
    const config = join(dir, "config.yaml");
    const ledger = openLedger(path);
    const agent = { actor: "agent:fixture", session: "fixture" };
    const cutoff = new Date(Date.now() - 5000).toISOString();
    const decidedAt = new Date(Date.now() - 2000).toISOString();
    const line = await ledger.append(
      newEntry({
        ...agent,
        kind: "proxy",
        type: "principle_line",
        project: "OPXOFF",
        line: "Keep recovery open.",
        destination: "github",
        answer_kind: "deployments",
        answer_id: "lesson-source",
        answer_link: "dispatch://SMOKE-297",
      })
    );
    const prior = await ledger.append(
      newEntry({
        ...agent,
        kind: "proxy",
        type: "principle_update",
        project: "OPXOFF",
        principle_id: line.id,
        destination: "github",
        link: "https://github.com/sjawhar/legion-smoke/pull/7",
        receipt: {
          destination: { kind: "github", repo: "sjawhar/legion-smoke", path: "ARCHITECTURE.md" },
          number: 7,
          publishedLine: "- Keep recovery open.",
        },
      })
    );
    await ledger.append(
      newEntry({
        ...agent,
        type: "cover_cutoff",
        kind: "deployments",
        actor: "manual_cover",
        at: cutoff,
      })
    );
    const item = "https://github.com/sjawhar/legion-smoke/actions/runs/82#environment-2";
    const revision = { run_id: 82, run_attempt: 2, environment_id: 2 };
    const decision = {
      kind: "deployments",
      item,
      project: "SMOKE",
      revision,
      at: decidedAt,
      outcome: "approved",
      reviewer: "fixture-owner",
      receipt: item,
      audit_receipt: "fixture-audit-receipt",
    };
    const source = await ledger.append(
      newEntry({ ...agent, ...decision, type: "decision_observed", mode: "shadow", decision })
    );
    await writeFile(
      config,
      `owner:\n  email: owner@example.test\n  github: fixture-owner\nmodel: fixture\nledger: ${path}\nreport_to: SMOKE-297\nkinds:\n  approvals: off\n  questions: off\n  code_owner_reviews: off\n  deployments: shadow\n`
    );
    const probe = `
      import { pendingLearningWork } from ${JSON.stringify(command)};
      import { loadConfig } from ${JSON.stringify(configModule)};
      import { openLedger } from ${JSON.stringify(ledgerModule)};
      const spawn = Bun.spawn;
      Bun.spawn = function(options, ...args) {
        if (Array.isArray(options)) return spawn(options, ...args);
        const cmd = options.cmd;
        if (cmd[0] === 'gh') {
          if (!cmd.includes('repos/sjawhar/legion-smoke/pulls/7')) throw Error(cmd);
          return { stdout: new Response('HTTP/2.0 403 Forbidden\\r\\n\\r\\n{}').body, stderr: new Response('').body, exited: Promise.resolve(1) };
        }
        if (cmd[0] !== 'dispatch' && cmd[0] !== 'envoy') throw Error(cmd);
        return { stdout: new Response('{}').body, stderr: new Response('').body, exited: Promise.resolve(0) };
      };
      const config = loadConfig(${JSON.stringify(config)});
      const ledger = openLedger(config.ledger);
      const work = await pendingLearningWork(config, ledger, new Date()).catch((error) => ({ error: String(error) }));
      console.log(JSON.stringify({ work, rows: await ledger.readDays() }));
    `;
    const result = Bun.spawnSync([process.execPath, "-e", probe], {
      env: { ...process.env, OMP_SESSION_ID: "fixture", XDG_STATE_HOME: dir },
    });
    if (result.exitCode !== 0) throw new Error(result.stderr.toString());
    const { work, rows } = JSON.parse(result.stdout.toString());
    const key = `learning-read:${prior.id}`;
    expect(rows).toContainEqual(
      expect.objectContaining({ type: "report", failure_key: key, delivery_route: "local" })
    );
    const report = await readFile(join(dir, "legion", "owner-proxy", "reports.jsonl"), "utf8");
    expect(
      report
        .trim()
        .split("\n")
        .map((row) => JSON.parse(row))
    ).toContainEqual(
      expect.objectContaining({
        type: "report",
        failure: expect.objectContaining({ key, message: expect.stringContaining("403") }),
      })
    );
    expect(rows).not.toContainEqual(
      expect.objectContaining({ type: "principle_retired", principle_id: prior.principle_id })
    );
    expect(work).toMatchObject([{ kind: "deployments", project: "SMOKE", reason: "teach" }]);
    expect(rows).toContainEqual(
      expect.objectContaining({
        type: "owner_answer",
        source_entry: source.id,
        actor: "person:owner@example.test",
      })
    );
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}, 25_000);
