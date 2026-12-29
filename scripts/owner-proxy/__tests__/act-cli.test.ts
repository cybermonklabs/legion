import { expect, test } from "bun:test";
import { chmod, mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const command = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url)
  .pathname;

test("an act sampled for the owner leaves only its private verdict", async () => {
  const dir = await mkdtemp(join(tmpdir(), "proxy-act-cli-"));
  try {
    const config = join(dir, "proxy.yaml");
    const ledgerPath = join(dir, "ledger.md");
    await Bun.write(
      config,
      `owner:\n  email: owner@example.com\n  github: owner\nledger: ${ledgerPath}\nreport_project: SMOKE\nmodel: example\nkinds:\n  approvals: shadow\n  questions: shadow\n  code_owner_reviews: off\n  deployments: off\ncredentials:\n  dispatch: FIXTURE_DISPATCH\nsample: 1\n`
    );
    const ledger = openLedger(ledgerPath);
    const verdict = await ledger.append(
      newEntry({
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
        sample_draw: 0.25,
        verdict: "act",
        action: "answer",
        act_text: "Proceed.",
        evidence: [],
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
    expect((await ledger.readDays()).map(({ id }) => id)).toEqual([verdict.id]);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test("a queued review needs both its resolved project and its organization in scope", async () => {
  const dir = await mkdtemp(join(tmpdir(), "proxy-act-scope-"));
  try {
    const configPath = join(dir, "proxy.yaml");
    const ledgerPath = join(dir, "ledger.md");
    const trace = join(dir, "broker.log");
    const repository = "example/service";
    const kind = "code_owner_reviews";
    const session = "judge-scope";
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
    const round = await ledger.append(
      row({ type: "round", kind, state: "met", owner_answers: 20 })
    );
    await ledger.append(
      row({ type: "shadow_report", kind, answered_at: round.at, round_id: round.id })
    );
    const start = await ledger.append(row({ type: "start", kind: "proxy", state: "active" }));
    const run = async (alias: "off" | "decide", orgs = ["example", "other"]) => {
      await Bun.write(
        configPath,
        JSON.stringify({
          owner: { email: "owner@example.com", github: "owner" },
          ledger: ledgerPath,
          model: "fixture",
          kinds: { approvals: "off", questions: "off", [kind]: "decide", deployments: "off" },
          github: { orgs },
          credentials: { github: "WRITER" },
          projects: { OPS: { kinds: { [kind]: alias } } },
          sample: 0,
        })
      );
      await ledger.append(
        row({
          type: "grant_status",
          kind: "proxy",
          start_id: start.id,
          config_at: loadConfig(configPath).changed_at,
          write_holds: {},
          write_grants: { WRITER: "fixture-grant" },
          write_grant_expiries: { WRITER: null },
        })
      );
      const verdict = await ledger.append(
        row({
          type: "verdict",
          kind,
          project: "DEMO",
          item: `https://github.com/${repository}/pull/23`,
          revision: "a".repeat(40),
          mode: "decide",
          judge_session: session,
          sample: false,
          verdict: "act",
          action: "approve",
          act_text: "Proceed.",
        })
      );
      const child = Bun.spawn(
        [process.execPath, command, "act", "--config", configPath, "--entry", verdict.id],
        {
          env: {
            ...process.env,
            PATH: `${dir}:${process.env.PATH}`,
            OMP_SESSION_ID: session,
            ACT_SCOPE_TRACE: trace,
          },
          stdout: "pipe",
        }
      );
      const [exit, result] = await Promise.all([child.exited, new Response(child.stdout).json()]);
      expect(exit).toBe(0);
      return result.status;
    };
    expect(await run("decide")).toBe("cancelled");
    expect(await Bun.file(trace).text()).toBe("grant-release\n");
    expect(await run("off")).toBe("held");
    expect(await Bun.file(trace).text()).toBe("grant-release\n");
    expect(await run("decide", ["other"])).toBe("held");
    expect(await Bun.file(trace).text()).toBe("grant-release\n");
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}, 45_000);
