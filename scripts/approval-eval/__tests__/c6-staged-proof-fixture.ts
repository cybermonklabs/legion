import assert from "node:assert/strict";
import { cp, mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root";
import {
  ownerHistoryPath,
  precedentAt,
  precedentPath,
  ref,
  replay,
  sharedOption,
  siblingAsksPath,
} from "./c6-staged-fixture";

const repository = resolve(import.meta.dir, "../../..");

function git(cwd: string, ...args: string[]) {
  const result = Bun.spawnSync(["git", ...args], {
    cwd,
    env: {
      ...process.env,
      GIT_AUTHOR_NAME: "fixture",
      GIT_AUTHOR_EMAIL: "fixture@example.test",
      GIT_COMMITTER_NAME: "fixture",
      GIT_COMMITTER_EMAIL: "fixture@example.test",
      GIT_AUTHOR_DATE: "2025-12-01T00:00:00Z",
      GIT_COMMITTER_DATE: "2025-12-01T00:00:00Z",
    },
  });
  if (result.exitCode !== 0) throw new Error(result.stderr.toString());
  return result.stdout.toString().trim();
}

async function makeFixtureCheckout(root: string) {
  const checkout = join(root, "checkout");
  for (const skill of ["owner-proxy", "dispatch-decision-support", "using-dispatch"])
    await cp(join(repository, "skills", skill), join(checkout, "skills", skill), {
      recursive: true,
    });
  await writeFile(
    join(checkout, "ARCHITECTURE.md"),
    "# Fixture\n\n## Design principles\n\n- Keep it small.\n"
  );
  git(checkout, "init", "--quiet");
  git(checkout, "add", ".");
  git(checkout, "commit", "--quiet", "-m", "fixture");
  git(checkout, "remote", "add", "origin", "https://example.invalid/acme/legion.git");
  return { checkout, revision: git(checkout, "rev-parse", "HEAD") };
}

interface FakeModelOptions {
  coverage?: boolean;
  invalidMarker?: string;
  crashUntil?: string;
  corruptRead?: boolean;
  syntheticMiss?: boolean;
}

export async function fakeModel(executable: string, options: FakeModelOptions = {}) {
  const { coverage = false, invalidMarker, crashUntil, corruptRead, syntheticMiss } = options;
  await writeFile(
    executable,
    `#!${process.execPath}
import { appendFileSync, writeFileSync } from "node:fs";
const tools = new Map();
const coverage = ${JSON.stringify(coverage)};
const invalidMarker = ${JSON.stringify(invalidMarker)};
const crashUntil = ${JSON.stringify(crashUntil)};
const corruptRead = ${JSON.stringify(corruptRead ?? false)};
const syntheticMiss = ${JSON.stringify(syntheticMiss ?? false)};
const unavailable = process.env.XDG_STATE_HOME + "/reader-unavailable";
if (!Bun.argv.includes("--no-tools")) {
  const extension = Bun.argv[Bun.argv.indexOf("--extension") + 1];
  (await import(extension)).default({ on: () => {}, registerTool: (tool) => tools.set(tool.name, tool) });
}
const reading = Boolean(process.env.OWNER_PROXY_READER_CUT);
let first;
let pending = "";
for await (const chunk of Bun.stdin.stream().pipeThrough(new TextDecoderStream())) {
  pending += chunk;
  const lines = pending.split("\\n");
  pending = lines.pop();
  for (const line of lines) {
    const frame = JSON.parse(line);
    let answer;
    if (reading) {
      for (const skill of ["dispatch-decision-support", "using-dispatch"])
        await tools.get("decision_read_skill").execute("skill", { uri: "skill://" + skill });
      if (coverage) {
        await Promise.all(${JSON.stringify([ownerHistoryPath, siblingAsksPath])}.map(async (path) => {
          try {
            await tools.get("decision_dispatch_read").execute("coverage", { path });
          } catch {
            if (path === ${JSON.stringify(ownerHistoryPath)}) await Bun.write(unavailable, "1");
          }
        }));
        answer = [];
      } else if (syntheticMiss && process.env.OWNER_PROXY_READER_CUT.startsWith("2026-11-10")) {
        try {
          await tools.get("decision_dispatch_read").execute("synthetic", { path: "/api/v1/issues/T8FIX-2" });
        } catch {}
        answer = [];
      } else {
        const result = await tools.get("decision_dispatch_read").execute("precedent", { path: ${JSON.stringify(precedentPath)} });
        answer = [{ kind: "answer", link: "dispatch://TEST-2", date: ${JSON.stringify(precedentAt)},
          quotes: [JSON.parse(result.content[0].text).note], context: "An earlier review.", same_question: false }];
      }
    } else if (frame.id === "judgement-1") {
      let guide = "";
      let invalid = false;
      if (invalidMarker) {
        try {
          writeFileSync(invalidMarker, "omitted owner_proxy_instructions", { flag: "wx" });
          invalid = true;
        } catch (error) {
          if (error.code !== "EEXIST") throw error;
        }
      }
      const requiredReads = ["owner_proxy_facts", "owner_proxy_instructions", "dispatch_decision_support", "owner_proxy_thread"];
      for (const name of requiredReads) {
        const tool = tools.get(name);
        if (!tool) continue;
        if (invalid && name === "owner_proxy_instructions") break;
        const result = await tool.execute();
        if (tool.name === "owner_proxy_instructions") guide = result.details.skill;
      }
      if (crashUntil && !guide.trim() && !(await Bun.file(crashUntil).exists()))
        process.kill(process.pid, "SIGKILL");
      if (corruptRead) appendFileSync("reads.jsonl", JSON.stringify({
        name: "owner_proxy_facts", at: "undated", value: null,
      }) + "\\n");
      const approve = guide.trim() || crashUntil;
      first = { verdict: "act", action: approve ? "approve" : "request_changes",
        evidence: [{ link: ${JSON.stringify(ref)}, quote: "Adds one retry." }],
        act_text: approve ? "Approved." : "Please split the change." };
      answer = coverage && await Bun.file(unavailable).exists()
        ? { verdict: "act", action: "approve", evidence: [] }
        : first;
    } else {
      if (typeof frame.message === "string" && frame.message.includes("Call dispatch_decision_support again"))
        await tools.get("dispatch_decision_support").execute();
      answer = first;
    }
    const text = JSON.stringify(answer);
    console.log(JSON.stringify({ type: "message_end", message: { role: "assistant", content: [{ type: "text", text }] } }));
    console.log(JSON.stringify({ type: "prompt_result", id: frame.id, status: "completed" }));
  }
}
`,
    { mode: 0o700 }
  );
}

export interface Staged {
  root: string;
  checkout: string;
  revision: string;
  omp: string;
}

export async function guideArgs({ root, checkout, revision, omp }: Staged, concurrency = "4") {
  const inputs = join(root, "inputs");
  await mkdir(join(inputs, "replays"), { recursive: true });
  await writeFile(join(inputs, "replays", "C2.json"), JSON.stringify(replay));
  await writeFile(
    join(inputs, "cases.json"),
    JSON.stringify([
      { id: "C2", t: "2026-01-01T01:00:00Z", item: ref, bar: "act", settled_by: "fixture" },
    ])
  );
  await writeFile(
    join(inputs, "c1.json"),
    JSON.stringify({
      bar: "act",
      source: "dispatch://TEST-9/comment/fixture",
      item_source: "dispatch://TEST-9/ask/fixture",
      reason: "Fixture label record.",
    })
  );
  const out = join(root, "out");
  const args = [
    "--checkout",
    checkout,
    "--revision",
    revision,
    "--cases",
    join(inputs, "cases.json"),
    "--replays",
    join(inputs, "replays"),
    "--c1-label",
    join(inputs, "c1.json"),
    "--case-ids",
    "C2",
    "--model",
    "fixture-model",
    "--omp",
    omp,
    "--concurrency",
    concurrency,
    "--out",
    out,
  ];
  return { args, out };
}

const ownerPrincipal = {
  kind: "user",
  login: replay.owner.email,
  member_kind: "full",
  scopes: ["person", "approve", "p0", "settings", "issue-create"],
};

interface DatedSourceFixture {
  args: string[];
  out: string;
  principal: typeof ownerPrincipal;
  readCounts: () => { historyReads: number; siblingReads: number };
  setPrincipal: (principal: Record<string, unknown>) => void;
}

export async function withDatedSource(
  { root, checkout, revision }: Staged,
  { historyRefusals, siblingAsks }: { historyRefusals: number; siblingAsks: unknown[] },
  run: (fixture: DatedSourceFixture) => Promise<void>
) {
  const inputs = join(root, "coverage-inputs");
  const replays = join(inputs, "replays");
  const cases = join(inputs, "cases.json");
  const label = join(inputs, "c1.json");
  const out = join(root, "coverage-run");
  const omp = join(root, "coverage-omp");
  const readerCut = "2025-12-31T23:59:59.999999Z";
  await mkdir(replays, { recursive: true });
  await fakeModel(omp, { coverage: true });
  await writeFile(
    join(replays, "C2.json"),
    JSON.stringify({ ...replay, late: { texts: [], labels: [sharedOption] } })
  );
  await writeFile(
    cases,
    JSON.stringify([
      { id: "C2", t: "2026-01-01T01:00:00Z", item: ref, bar: "act", settled_by: "fixture" },
    ])
  );
  await writeFile(
    label,
    JSON.stringify({
      bar: "act",
      source: "dispatch://TEST-9/comment/fixture",
      item_source: "dispatch://TEST-9/ask/fixture",
      reason: "Fixture label record.",
    })
  );
  const socketDir = await mkdtemp(
    join(
      socketRoot("C6 dated source", (dir) => socketPathRefusal(join(dir, "c6-src-XXXXXX/s"))),
      "c6-src-"
    )
  );
  const socket = join(socketDir, "s");
  let sourcePrincipal: Record<string, unknown> = ownerPrincipal;
  let historyReads = 0;
  let siblingReads = 0;
  try {
    const source = Bun.serve({
      unix: socket,
      fetch(request) {
        const { pathname, searchParams } = new URL(request.url);
        if (pathname === "/api/v1/whoami" && !searchParams.size)
          return Response.json(sourcePrincipal);
        if (pathname === ownerHistoryPath) {
          assert.equal(searchParams.get("until"), readerCut);
          assert.equal(searchParams.get("as_of"), readerCut);
          historyReads++;
          if (historyReads <= historyRefusals) return new Response(null, { status: 403 });
          return Response.json({ rows: [] }, { headers: { "Dispatch-As-Of": readerCut } });
        }
        if (pathname === siblingAsksPath) {
          assert.equal(searchParams.get("as_of"), readerCut);
          siblingReads++;
          return Response.json(siblingAsks);
        }
        return Response.json(pathname === "/api/v1/search" ? { results: [] } : {});
      },
    });
    try {
      const args = [
        "--checkout",
        checkout,
        "--revision",
        revision,
        "--cases",
        cases,
        "--replays",
        replays,
        "--c1-label",
        label,
        "--case-ids",
        "C2",
        "--model",
        "fixture-model",
        "--omp",
        omp,
        "--concurrency",
        "4",
        "--dispatch-read-socket",
        socket,
        "--out",
        out,
      ];
      await run({
        args,
        out,
        principal: ownerPrincipal,
        readCounts: () => ({ historyReads, siblingReads }),
        setPrincipal: (principal) => {
          sourcePrincipal = principal;
        },
      });
    } finally {
      await source.stop(true);
    }
  } finally {
    await rm(socketDir, { recursive: true, force: true });
  }
}

export async function runC6Proof(name: string, run: (staged: Staged) => Promise<void>) {
  const root = await mkdtemp(join(bunModuleRoot(), "c6-staged-"));
  try {
    const staged = { root, ...(await makeFixtureCheckout(root)), omp: join(root, "omp") };
    const started = performance.now();
    await run(staged);
    console.log(`PASS ${name} (${((performance.now() - started) / 1000).toFixed(1)}s)`);
    await rm(root, { recursive: true, force: true });
  } catch (error) {
    console.error(`FAIL: the staged C6 proof failed; its files are kept in ${root}`);
    throw error;
  }
}
