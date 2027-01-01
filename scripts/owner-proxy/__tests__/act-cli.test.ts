import { expect, test } from "bun:test";
import { chmod, mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { actForEntry } from "../../../skills/owner-proxy/scripts/lib/act.ts";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import {
  entrySection,
  newEntry,
  type ProxyEntry,
  renderEntry,
} from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { insertInDay } from "../../../skills/owner-proxy/scripts/lib/entry-format.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { appendDecideMeasurements } from "./fixtures/decide-measurements.ts";

const command = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url)
  .pathname;

function insertFixtureRow(markdown: string, entry: ProxyEntry): string {
  return insertInDay(
    markdown,
    (entry.arrived ?? entry.at).slice(0, 10),
    entrySection(entry),
    renderEntry(entry)
  );
}

test("an act sampled for the owner leaves only its private verdict", async () => {
  const dir = await mkdtemp(join(tmpdir(), "proxy-act-cli-"));
  try {
    const config = join(dir, "proxy.yaml");
    const ledgerPath = join(dir, "ledger.md");
    await Bun.write(
      config,
      `owner:\n  email: owner@example.com\n  github: owner\nledger: ${ledgerPath}\nreport_to: file:${join(dir, "reports.jsonl")}\nmodel: example\nkinds:\n  approvals: shadow\n  questions: shadow\n  code_owner_reviews: off\n  deployments: off\ncredentials:\n  dispatch: FIXTURE_DISPATCH\nsample: 1\n`
    );
    const ledger = openLedger(ledgerPath);
    const verdict = newEntry({
      type: "verdict",
      kind: "questions",
      project: "SMOKE",
      item: "dispatch://SMOKE-1/ask/26dd68f5-87af-434b-8b2c-c5bec5d76c61",
      revision: null,
      state: "final",
      mode: "decide",
      session: "judge-sample",
      actor: "judge-sample",
      judge_session: "judge-sample",
      sample: true,
      verdict: "act",
      action: "answer",
      act_text: "Proceed.",
      evidence: [],
    });
    await Bun.write(ledgerPath, insertFixtureRow("", verdict));
    expect(await actForEntry(verdict.id, config, "judge-sample")).toEqual({
      status: "pending",
      entry: verdict.id,
    });
    const draw = await ledger.append(
      newEntry({
        type: "sample_draw",
        kind: verdict.kind,
        item: verdict.item,
        project: verdict.project,
        revision: verdict.revision,
        mode: verdict.mode,
        session: verdict.session,
        actor: verdict.actor,
        rate: 1,
        sampled: true,
      })
    );
    const result = Bun.spawnSync(
      [process.execPath, command, "act", "--config", config, "--entry", verdict.id],
      {
        env: { ...process.env, OMP_SESSION_ID: "judge-sample", DISPATCH_URL: "http://127.0.0.1:1" },
      }
    );
    expect(JSON.parse(result.stdout.toString())).toEqual({ status: "sampled", entry: verdict.id });
    expect(result.exitCode).toBe(0);
    expect((await ledger.readDays()).map(({ id }) => id)).toEqual([verdict.id, draw.id]);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test("a queued review needs both its resolved project and its organization in scope", async () => {
  const dir = await mkdtemp(join(tmpdir(), "proxy-act-scope-"));
  const session = "judge-scope";
  const trace = join(dir, "broker.log");
  const env = {
    PATH: `${dir}:${process.env.PATH}`,
    OMP_SESSION_ID: session,
    ACT_SCOPE_TRACE: trace,
  };
  const previous = Object.keys(env).map((key) => [key, process.env[key]] as const);
  try {
    const configPath = join(dir, "proxy.yaml");
    const ledgerPath = join(dir, "ledger.md");
    Object.assign(process.env, env);
    const repository = "example/service";
    const kind = "code_owner_reviews";
    for (const [name, script] of [
      [
        "dispatch",
        `#!/bin/sh\n[ "$*" = 'api --path /api/v1/projects' ] || exit 1\nprintf '%s\\n' '${JSON.stringify(
          [
            { key: "DEMO", default_repo: repository },
            { key: "OPS", default_repo: repository },
          ]
        )}'\n`,
      ],
      ["agent-secrets", '#!/bin/sh\nprintf "%s\\n" grant-release >> "$ACT_SCOPE_TRACE"\nexit 78\n'],
    ] as const) {
      const executable = join(dir, name);
      await Bun.write(executable, script);
      await chmod(executable, 0o700);
    }
    const ledger = openLedger(ledgerPath);
    const row = (fields: Record<string, unknown>) =>
      newEntry({ session, actor: session, ...fields });
    const item = `https://github.com/${repository}/pull/23`;
    const revision = "a".repeat(40);
    const draw = row({
      type: "sample_draw",
      kind,
      item,
      project: "DEMO",
      revision,
      mode: "decide",
      rate: 0,
      sampled: false,
    });
    const start = row({
      type: "start",
      kind: "proxy",
      state: "active",
      at: new Date(Date.now() - 100).toISOString(),
    });
    await Bun.write(ledgerPath, insertFixtureRow(insertFixtureRow("", start), draw));
    const run = async (alias: "off" | "decide", orgs = ["example", "other"]) => {
      await Bun.write(
        configPath,
        JSON.stringify({
          owner: { email: "owner@example.com", github: "owner" },
          ledger: ledgerPath,
          report_to: `file:${join(dir, "reports.jsonl")}`,
          model: "fixture",
          kinds: { approvals: "off", questions: "off", [kind]: "decide", deployments: "off" },
          github: { orgs },
          credentials: { github: "WRITER" },
          projects: { OPS: { kinds: { [kind]: alias } } },
          sample: 0,
        })
      );
      const config = loadConfig(configPath);
      let markdown = await Bun.file(ledgerPath).text();
      const seed = {
        ...ledger,
        async append(entry: ProxyEntry) {
          markdown = insertFixtureRow(markdown, entry);
          return entry;
        },
      };
      await appendDecideMeasurements(seed, config, kind, session, [undefined, "OPS"]);
      await seed.append(
        row({
          type: "grant_status",
          kind: "proxy",
          start_id: start.id,
          config_at: config.changed_at,
          write_holds: {},
          read_grants: { WRITER: "fixture-read-grant" },
          read_grant_expiries: { WRITER: null },
          write_grants: { WRITER: "fixture-grant" },
          write_grant_expiries: { WRITER: null },
        })
      );
      const verdict = await seed.append(
        row({
          type: "verdict",
          kind,
          project: "DEMO",
          item,
          revision,
          mode: "decide",
          judge_session: session,
          sample: false,
          verdict: "act",
          action: "approve",
          act_text: "Proceed.",
        })
      );
      await Bun.write(ledgerPath, markdown);
      return (await actForEntry(verdict.id, configPath, session)).status;
    };
    expect(await run("decide")).toBe("cancelled");
    expect(await Bun.file(trace).text()).toBe("grant-release\n");
    expect(await run("off")).toBe("held");
    expect(await Bun.file(trace).text()).toBe("grant-release\n");
    expect(await run("decide", ["other"])).toBe("held");
    expect(await Bun.file(trace).text()).toBe("grant-release\n");
  } finally {
    for (const [key, value] of previous) {
      if (value === undefined) delete process.env[key];
      else process.env[key] = value;
    }
    await rm(dir, { recursive: true, force: true });
  }
});
