import assert from "node:assert/strict";
import { mkdir, mkdtemp, rm, symlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";

const [judgeSource, coverSource, actSource, switchReceipt] = Bun.argv.slice(2);
const judgeOnly = coverSource === "--judge-only";
const receiptPath = judgeOnly ? actSource : switchReceipt;
assert(
  judgeSource && (judgeOnly || (coverSource && actSource)),
  "Pass the judge skill directory with --judge-only, or pass the judge skill directory, cover.sh, and act skill directory"
);
const judgeSkill = resolve(judgeSource);
const routes = judgeOnly ? (["judge"] as const) : (["judge", "recovery", "cover"] as const);
const programs = ["flock", "sh", "cat"].map((name) => {
  const path = Bun.which(name);
  assert(path, `The cold-process fixture needs ${name}`);
  return { name, path };
});
const handwritten = await Bun.file(new URL("./cold-process-ledger.md", import.meta.url)).text();
assert.equal(handwritten.split("\n").filter((line) => line.startsWith("{")).length, 13);
let history = handwritten;
if (receiptPath) {
  const row = (await Bun.file(receiptPath).text()).trim();
  const entry = JSON.parse(row);
  assert.equal(entry.type, "ledger_switch");
  assert.equal(entry.kind, "proxy");
  history += `\n# ${entry.at.slice(0, 10)}\n\n## proxy\n\n**proxy** \`ledger_switch\` · ledger_switch\n\n\`\`\`json\n${row}\n\`\`\`\n`;
}
const originalRows = history.split("\n").filter((line) => line.startsWith("{"));
const judgeSession = "77792ab5-31e7-4756-b431-083bd4530020";
const judgeItem = "dispatch://EXAMPLE-3/ask/54e1acf7-2641-4276-9310-f04f2b0e59ca";
const actItem = "dispatch://EXAMPLE-2/ask/ba82cd11-cf8f-4ffb-a9d0-9221ae3694ed";
const actId = "01MB000000000000000000000A";

const faults = [
  [
    "unknown-type",
    '"type":"principle_update"',
    '"type":"unregistered_receipt"',
    "Unknown entry type: unregistered_receipt",
  ],
  [
    "bad-item",
    '"item":"dispatch://EXAMPLE-1/ask/54e1acf7-2641-4276-9310-f04f2b0e59ca","project"',
    '"item":"https://example.org/not-an-item","project"',
    "entry.item needs a Dispatch or GitHub reference",
  ],
  [
    "missing-mode",
    '"mode":"shadow","type":"decision_observed"',
    '"type":"decision_observed"',
    "Item entry.mode needs shadow or decide",
  ],
  [
    "bad-first-verdict-hash",
    '"verdict_before_hash":"9086386492096f96592c75f797d328147bf6b5eed523897db3584ca51a2eaa16"',
    `"verdict_before_hash":"${"0".repeat(64)}"`,
    "entry.verdict_before_hash must match the first verdict",
  ],
] as const;

function readRows(markdown: string) {
  return markdown
    .split("\n")
    .filter((line) => line.startsWith("{"))
    .map((line) => JSON.parse(line));
}

async function checkColdProcesses(run: string): Promise<void> {
  const cases = [...faults, ["valid", "", "", ""] as const];
  for (const route of routes) {
    const check = async ([name, before, after, error]: (typeof cases)[number]) => {
      if (error) assert(history.includes(before), name);
      const input = error ? history.replace(before, after) : history;
      const dir = join(run, route, name);
      const bin = join(dir, "bin");
      const ledger = join(dir, "ledger.md");
      const config = join(dir, "config.yaml");
      const reportLog = join(dir, "report.log");
      const state = join(dir, "state");
      await mkdir(bin, { recursive: true });
      await symlink(process.execPath, join(bin, "bun"));
      await Promise.all(programs.map(({ name, path }) => symlink(path, join(bin, name))));
      await writeFile(
        join(bin, "dispatch"),
        `#!/bin/sh\n[ "$1" = comment ] && [ "$3" = dispatch://EXAMPLE-2 ] || exit 77\nprintf '%s\\n' "$@" >> "$RECOVERY_REPORT_LOG"\n`,
        { mode: 0o700 }
      );
      await writeFile(ledger, input);
      await writeFile(
        config,
        `owner: {email: owner@example.org, github: fixture-owner}\nmodel: fixture/model\nledger: ${ledger}\nreport_to: dispatch://EXAMPLE-2\nkinds: {approvals: shadow, questions: shadow, code_owner_reviews: shadow, deployments: shadow}\n`
      );
      const env = {
        PATH: bin,
        XDG_STATE_HOME: state,
        OMP_SESSION_ID: "fixture-recovery",
        OWNER_PROXY_CONFIG: config,
        OWNER_PROXY_SKILL_DIR: judgeSkill,
        OWNER_COVER_SESSION: "fixture-cover",
        OWNER_COVER_LOCK: join(dir, "cover.lock"),
        RECOVERY_REPORT_LOG: reportLog,
      };
      let command: string[];
      if (route === "judge") {
        const job = join(state, "legion", "owner-proxy", "judges", judgeSession);
        await mkdir(job, { recursive: true });
        await writeFile(
          join(job, "job.json"),
          JSON.stringify({
            configPath: config,
            ledger,
            session: judgeSession,
            started: new Date().toISOString(),
            work: {
              kind: "questions",
              item: judgeItem,
              entry_id: null,
              project: "EXAMPLE",
              revision: null,
              mode: "shadow",
              arrived: "2026-06-01T01:06:45Z",
              free_at: null,
            },
          })
        );
        command = [process.execPath, join(judgeSkill, "scripts/lib/judge-run.ts"), judgeSession];
      } else if (route === "cover") {
        const bash = Bun.which("bash");
        const dirname = Bun.which("dirname");
        assert(coverSource && bash && dirname);
        await symlink(dirname, join(bin, "dirname"));
        command = [bash, resolve(coverSource), "wake", "EXAMPLE"];
      } else {
        assert(actSource);
        command = [
          process.execPath,
          join(resolve(actSource), "scripts/owner-proxy.ts"),
          "act",
          "--config",
          config,
          "--entry",
          actId,
          "--recover",
        ];
      }
      const child = Bun.spawn(command, {
        env,
        stdout: "pipe",
        stderr: "pipe",
        timeout: 20_000,
      });
      const [exitCode, stdout, stderr] = await Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
      const diagnostics = `${route}/${name} exited ${exitCode}\n${stdout}\n${stderr}`;
      const saved = await Bun.file(ledger).text();
      if (error) {
        assert.equal(exitCode, route === "cover" ? 2 : 1, diagnostics);
        assert(
          (route === "recovery" ? JSON.parse(stdout).error : stderr).includes(error),
          diagnostics
        );
        assert.equal(saved, input, diagnostics);
        assert.equal(await Bun.file(reportLog).exists(), false);
      } else {
        assert.equal(exitCode, 0, diagnostics);
        for (const row of originalRows) assert(saved.includes(row), row);
        if (route === "cover") {
          const result = JSON.parse(stdout);
          assert.deepEqual(
            result.cutoffs.map((row: { kind: string }) => row.kind),
            ["code_owner_reviews"]
          );
          assert.deepEqual(result.available, ["approvals", "questions", "deployments"]);
          assert.equal(saved, history);
        } else if (route === "judge") {
          const claims = readRows(saved).filter((row) => row.item === judgeItem);
          assert.deepEqual(
            claims.map((row) => row.type),
            ["verdict_before", "cancelled"]
          );
          assert.equal(claims[1].judge_session, judgeSession);
        } else {
          const result = JSON.parse(stdout);
          const rows = readRows(saved);
          const acts = rows.filter((row) => row.item === actItem);
          assert.deepEqual(
            acts.map((row) => row.type),
            ["sending", "unknown"]
          );
          assert.equal(acts[1].id, result.entry);
          assert.equal(result.status, "unknown");
          assert.equal(acts[1].judge_session, acts[0].judge_session);
          assert.notEqual(acts[1].session, acts[0].session);
          assert.equal(acts[1].reason, "No sending attribution was recorded");
          assert.equal(
            rows.filter((row) => row.type === "report" && row.failure_type === "unknown_write")
              .length,
            1
          );
          assert.equal(
            (await Bun.file(reportLog).text()).split("\n").filter((line) => line === "comment")
              .length,
            1
          );
        }
      }
      return { route, name, exit: exitCode, error: error || undefined };
    };
    for (const result of await Promise.allSettled(cases.map(check))) {
      if (result.status === "rejected") throw result.reason;
      console.log(JSON.stringify(result.value));
    }
  }
}

const run = await mkdtemp(join(tmpdir(), "owner-proxy-cold-processes-"));
try {
  await checkColdProcesses(run);
  console.log("Cold-process verification completed");
} finally {
  await rm(run, { recursive: true, force: true });
}
