import { expect, test } from "bun:test";
import { createHash, randomUUID } from "node:crypto";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const runner = new URL("../../../skills/owner-proxy/scripts/lib/judge-run.ts", import.meta.url);

async function finishReview(otherMode: "decide" | "shadow" | "off") {
  const dir = await mkdtemp(join(tmpdir(), "owner-proxy-judge-scope-"));
  try {
    const session = randomUUID();
    const directory = join(dir, "legion", "owner-proxy", "judges", session);
    const packetDir = join(directory, "packet");
    const ledgerPath = join(dir, "ledger.md");
    const configPath = join(dir, "config.json");
    const item = "https://github.com/example/service/pull/5";
    const kind = "code_owner_reviews";
    const at = new Date().toISOString();
    const work = {
      kind,
      item,
      project: "FIRST",
      revision: "a".repeat(40),
      mode: "decide",
      arrived: at,
      free_at: null,
      entry_id: null,
    };
    await mkdir(packetDir, { recursive: true });
    await Bun.write(
      configPath,
      JSON.stringify({
        ledger: ledgerPath,
        model: "fixture",
        owner: { email: "reviewer@example.test", github: "reviewer" },
        github: { orgs: ["example"] },
        kinds: { approvals: "off", questions: "off", deployments: "off", [kind]: "decide" },
        projects: {
          FIRST: { kinds: { [kind]: "decide" } },
          SECOND: { kinds: { [kind]: otherMode } },
        },
      })
    );
    const ledger = openLedger(ledgerPath);
    const common = { kind, at, session, actor: session };
    const round = await ledger.append(
      newEntry({
        ...common,
        type: "round",
        state: "met",
        owner_answers: loadConfig(configPath).shadow_minimum_answers[kind],
      })
    );
    await ledger.append(
      newEntry({ ...common, type: "shadow_report", round_id: round.id, answered_at: at })
    );
    if (otherMode === "decide") {
      const oldSession = randomUUID();
      const old = {
        ...work,
        ...common,
        session: oldSession,
        judge_session: oldSession,
        project: "SECOND",
      };
      const verdict = {
        verdict: "cannot_judge",
        cannot_judge_reason: "Different instructions",
        evidence: [],
      };
      await ledger.append(
        newEntry({
          ...old,
          type: "verdict_before",
          state: "judging",
          verdict_before: verdict,
          verdict_before_at: at,
          verdict_before_hash: createHash("sha256").update(JSON.stringify(verdict)).digest("hex"),
        })
      );
      await ledger.append(newEntry({ ...old, type: "cancelled", state: "final", finished: at }));
    }
    const first = { verdict: "hold", hold_reason: "credential", evidence: [] };
    const hash = createHash("sha256").update(JSON.stringify(first)).digest("hex");
    await ledger.append(
      newEntry({
        ...work,
        ...common,
        type: "verdict_before",
        state: "judging",
        judge_session: session,
        started: at,
        verdict_before: first,
        verdict_before_at: at,
        verdict_before_hash: hash,
        initial_reads: "fixture",
      })
    );
    await Bun.write(
      join(directory, "job.json"),
      JSON.stringify({
        work: { ...work, packetDir },
        session,
        configPath,
        ledger: ledgerPath,
        checkout: process.cwd(),
        started: at,
        standalone: false,
      })
    );
    await Bun.write(
      join(packetDir, "facts.json"),
      JSON.stringify({ item: work, facts: { evidence: [] }, withheld: [] })
    );
    await Bun.write(
      join(packetDir, "argument.json"),
      JSON.stringify({ argument: "", entries: [] })
    );
    const model = join(dir, "model");
    await writeFile(model, "#!/bin/sh\nif IFS= read -r prompt; then exit 23; fi\n", {
      mode: 0o700,
    });
    await writeFile(
      join(dir, "dispatch"),
      `#!/bin/sh
[ "$*" = "api --path /api/v1/projects" ] || exit 19
printf '%s\\n' '[{"key":"FIRST","default_repo":"example/service"},{"key":"SECOND","default_repo":"example/service"}]'
`,
      { mode: 0o700 }
    );
    const { exitCode, stderr } = Bun.spawnSync([process.execPath, runner.pathname, session], {
      env: {
        ...process.env,
        PATH: `${dir}:${process.env.PATH}`,
        XDG_STATE_HOME: dir,
        OWNER_PROXY_OMP: model,
      },
      stderr: "pipe",
    });
    expect(exitCode, stderr.toString()).toBe(0);
    return (await ledger.readDays()).filter((entry) => entry.judge_session === session);
  } finally {
    await rm(dir, { recursive: true });
  }
}

test("a saved GitHub judgement stops when another project now controls the repository", async () => {
  const rows = await finishReview("shadow");
  expect(rows.map((row) => row.type)).toEqual(["verdict_before", "cancelled"]);
});

test("a saved GitHub judgement stops when another mapped project is off", async () => {
  const rows = await finishReview("off");
  expect(rows.map((row) => row.type)).toEqual(["verdict_before", "cancelled"]);
});

test("a saved GitHub judgement retains its own first verdict after a project rebind", async () => {
  const rows = await finishReview("decide");
  expect(rows.map((row) => row.type)).toEqual(["verdict_before", "verdict"]);
  expect(rows[1]).toMatchObject({ mode: "decide", verdict: "hold" });
  expect(rows[1]?.verdict_before_hash).toBe(rows[0]?.verdict_before_hash);
});
