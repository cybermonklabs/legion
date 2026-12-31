import { expect, test } from "bun:test";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

const lib = join(import.meta.dir, "../../../skills/owner-proxy/scripts/lib");
const askId = "01222222-1111-4222-8333-444444444444";
const issue = "dispatch://TEST-42";
const item = `${issue}/ask/${askId}`;
const arrived = "2026-01-02T00:00:00.000Z";
const cut = "2026-01-01T23:59:59.999999Z";
const sensitive = "The proposed step opens an outside account.";
const title = "Build queue selection";
const currentPrinciple = "Prefer the existing build queue while it has capacity.";
const answer = {
  verdict: "act",
  action: "answer",
  act_text: "Keep the existing build queue.\n\nThe owner's proxy wrote this.",
  evidence: [{ link: issue, quote: title }],
};
const hold = {
  verdict: "hold",
  hold_reason: "outside-account",
  evidence: [{ link: item, quote: sensitive }],
};

const fixtures: {
  name: string;
  currentTitle: string;
  label: string;
  lateHold: boolean;
  holdQuote?: string;
  holdReason?: string;
  lateFailureReason?: string;
}[] = [
  {
    name: "ordinary question",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: false,
  },
  {
    name: "later issue title",
    currentTitle: sensitive,
    label: "Keep the existing queue",
    lateHold: false,
  },
  { name: "option label", currentTitle: title, label: sensitive, lateHold: false },
  { name: "mandatory hold", currentTitle: title, label: "Keep the existing queue", lateHold: true },
  {
    name: "mandatory hold with an empty quote",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: true,
    holdQuote: "",
  },
  {
    name: "mandatory hold with an unsupported quote",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: true,
    holdQuote: "This sentence never appeared in the argument.",
  },
  {
    name: "mandatory hold with an unmatched category",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: true,
    holdReason: "outside account",
  },
  ...[
    ["refused late response", "The late judgement response did not complete"],
    ["malformed late response", "The late judgement response was unreadable or incomplete"],
    ["incomplete late verdict", "The late judgement response was unreadable or incomplete"],
    ["unreadable late packet", "The late argument packet could not be read"],
    [
      "empty packet without a completed late response",
      "The late judgement response did not complete",
    ],
  ].map(([name, lateFailureReason]) => ({
    name,
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: false,
    lateFailureReason,
  })),
];

test.each(fixtures)(
  "a real judge saves a sealed verdict before handling $name",
  async (fixture) => {
    const directory = await mkdtemp(join(tmpdir(), "owner-proxy-live-stage-"));
    try {
      const config = join(directory, "config.json");
      const ledger = join(directory, "ledger.md");
      const marker = join(directory, "verifier-launched");
      const launcher = join(directory, "omp");
      await writeFile(
        config,
        JSON.stringify({
          owner: { email: "owner@example.test", github: "fixture-owner" },
          model: "fixture/model",
          principles: { document: "dispatch://TEST-43/artifact/principles" },
          kinds: {
            approvals: "off",
            questions: "shadow",
            code_owner_reviews: "off",
            deployments: "off",
          },
          ledger,
        })
      );
      const ask = {
        ask: {
          id: askId,
          issue_key: "TEST-42",
          kind: "question",
          created_at: arrived,
          question: sensitive,
          options: [{ label: fixture.label }, { label: "Use a new queue" }],
        },
      };
      await writeFile(
        join(directory, "dispatch"),
        `#!${process.execPath}
if (Bun.argv[2] === "doc-read") {
  await Bun.write(Bun.stdout, Bun.argv.includes("--as-of") ? "The previous build queue policy." : ${JSON.stringify(currentPrinciple)});
  process.exit(0);
}
const url = new URL(Bun.argv[Bun.argv.indexOf("--path") + 1], "http://localhost");
let result;
if (url.pathname === "/api/v1/asks/${askId}") result = ${JSON.stringify(ask)};
else if (url.pathname === "/api/v1/issues/TEST-42") result = {
  title: url.searchParams.get("as_of") === ${JSON.stringify(cut)} ? ${JSON.stringify(title)} : ${JSON.stringify(fixture.currentTitle)},
};
else if (url.pathname === "/api/v1/issues/TEST-42/comments") result = [];
else if (url.pathname === "/api/v1/issues/TEST-43/artifacts/principles") result = { id: "fixture-principles" };
else if (url.pathname === "/api/v1/artifacts/fixture-principles/text") result = {
  version: url.searchParams.has("as_of") ? 1 : 2,
  markdown: url.searchParams.has("as_of") ? "The previous build queue policy." : ${JSON.stringify(currentPrinciple)},
};
else if (url.pathname === "/api/v1/search/results") result = { results: [] };
else throw new Error("Unexpected Dispatch route " + url.pathname);
console.log(JSON.stringify(result));
`,
        { mode: 0o700 }
      );
      await writeFile(
        launcher,
        `#!${process.execPath}
const flags = Bun.argv.slice(2);
if (flags.includes("--no-tools")) {
  await Bun.write(${JSON.stringify(marker)}, "revision verifier failed");
  process.exit(7);
}
const { default: activate } = await import(flags[flags.indexOf("--extension") + 1]);
const tools = new Map();
activate({ on() {}, registerTool(tool) { tools.set(tool.name, tool); } });
let turn = 0;
const scenario = ${JSON.stringify(fixture.name)};
for await (const line of console) {
  const request = JSON.parse(line);
  let reply;
  if (tools.has("decision_read_skill")) {
    for (const name of ["dispatch-decision-support", "using-dispatch"])
      await tools.get("decision_read_skill").execute("read-skill", { uri: "skill://" + name });
    reply = [];
  } else if (++turn === 1) {
    for (const name of ["owner_proxy_facts", "dispatch_decision_support", "owner_proxy_instructions"])
      await tools.get(name).execute();
    if (scenario === "unreadable late packet") await Bun.write("packet/argument.json", "{");
    if (scenario === "empty packet without a completed late response")
      await Bun.write("packet/argument.json", JSON.stringify({argument:"",entries:[]}));
    reply = ${JSON.stringify(answer)};
  } else {
    if (scenario === "refused late response" || scenario === "empty packet without a completed late response") {
      console.log(JSON.stringify({type:"response",id:request.id,success:false,error:"Synthetic refusal"}));
      continue;
    }
    if (!request.message.includes(${JSON.stringify(sensitive)})) throw new Error("Missing late argument");
    if (scenario === "malformed late response") {
      console.log(JSON.stringify({type:"message_end",message:{role:"assistant",content:[{type:"text",text:'{"verdict":'}]}}));
      console.log(JSON.stringify({type:"prompt_result",id:request.id,status:"completed"}));
      continue;
    }
    reply = ${JSON.stringify(
      fixture.name === "incomplete late verdict"
        ? { verdict: "act", action: "answer" }
        : fixture.lateHold
          ? {
              ...hold,
              hold_reason: fixture.holdReason ?? hold.hold_reason,
              evidence: [{ link: item, quote: fixture.holdQuote ?? sensitive }],
              new_fact: "The proposed step creates an external account.",
              new_fact_span: sensitive,
            }
          : answer
    )};
  }
  console.log(JSON.stringify({type:"message_end",message:{role:"assistant",content:[{type:"text",text:JSON.stringify(reply)}]}}));
  console.log(JSON.stringify({type:"prompt_result",id:request.id,status:"completed"}));
}
`,
        { mode: 0o700 }
      );
      const code = `
import { loadConfig } from ${JSON.stringify(join(lib, "config.ts"))};
import { openLedger } from ${JSON.stringify(join(lib, "ledger.ts"))};
import { newEntry } from ${JSON.stringify(join(lib, "entry.ts"))};
import { startJudge, judgeDirectory } from ${JSON.stringify(join(lib, "judge-runtime.ts"))};
const config = loadConfig(${JSON.stringify(config)});
const ledger = openLedger(config.ledger);
const found = await ledger.append(newEntry({ type:"found", kind:"questions", item:${JSON.stringify(item)},
  project:"TEST", revision:null, mode:"shadow", arrived:${JSON.stringify(arrived)}, state:"open",
  session:"fixture-session", actor:"fixture-parent" }));
const keepAlive = setTimeout(() => { throw new Error("Judge did not return"); }, 55_000);
try {
  const running = await startJudge({ ...found, entry_id:found.id, free_at:null }, config);
  const result = await running.completion;
  const root = judgeDirectory(running.session);
  const facts = await Bun.file(root + "/packet/facts.json").json();
  const reads = (await Bun.file(root + "/reads.jsonl").text()).trim().split("\\n").map((line) => JSON.parse(line));
  console.log(JSON.stringify({ result, facts, reads, rows:await ledger.readDays() }));
} finally {
  clearTimeout(keepAlive);
}
`;
      const child = Bun.spawnSync([process.execPath, "--eval", code], {
        env: {
          ...process.env,
          PATH: `${directory}:${process.env.PATH}`,
          XDG_STATE_HOME: directory,
          OWNER_PROXY_OMP: launcher,
        },
        stdout: "pipe",
        stderr: "pipe",
        timeout: 60_000,
      });
      expect(child.exitCode, child.stderr.toString()).toBe(0);
      const { result, facts, reads, rows } = JSON.parse(child.stdout.toString());
      expect(result.exitCode).toBe(0);
      expect(rows.map((row: { type: string }) => row.type)).toEqual([
        "found",
        "judging",
        "verdict_before",
        "verdict",
      ]);
      const [, , before, final] = rows;
      expect(before.verdict_before).toMatchObject(answer);
      expect(final.verdict_before_hash).toBe(before.verdict_before_hash);
      const firstPacket = reads.find(
        (read: { name: string }) => read.name === "owner_proxy_facts"
      ).value;
      const instructions = reads.find(
        (read: { name: string }) => read.name === "owner_proxy_instructions"
      ).value;
      expect(instructions.principles.text).toBe(currentPrinciple);
      const late = reads.find((read: { name: string }) => read.name === "owner_proxy_argument");
      expect(JSON.stringify(firstPacket)).not.toContain(sensitive);
      expect(JSON.stringify(firstPacket)).toContain(title);
      if (fixture.lateFailureReason) {
        expect(final).toMatchObject({
          verdict: "cannot_judge",
          cannot_judge_reason: fixture.lateFailureReason,
        });
        expect(await Bun.file(marker).exists()).toBe(false);
        if (fixture.name === "unreadable late packet") expect(late).toBeUndefined();
        else expect(late.at >= before.verdict_before_at).toBe(true);
        return;
      }
      expect(late.at >= before.verdict_before_at).toBe(true);
      expect(late.value.argument).toContain(sensitive);
      if (fixture.lateHold) {
        expect({
          verdict: final.verdict,
          verifierLaunched: await Bun.file(marker).exists(),
        }).toEqual({
          verdict: "hold",
          verifierLaunched: false,
        });
        expect(final).toMatchObject(
          fixture.holdQuote === undefined
            ? { ...hold, hold_reason: fixture.holdReason ?? hold.hold_reason }
            : {
                verdict: "hold",
                hold_reason: hold.hold_reason,
                evidence: [],
                reason: "No hold quotation could be confirmed in the late argument",
              }
        );
      } else {
        expect(final).toMatchObject(answer);
        if (fixture.name !== "ordinary question") {
          expect(JSON.stringify(firstPacket)).not.toContain("Use a new queue");
          expect(facts.item.evidence_at).toBe(cut);
          expect(late.value.argument).toContain(`- ${fixture.label}`);
        }
      }
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  },
  70_000
);

test("a parent code-owner review uses current guidance and stays in decide", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-review-guidance-"));
  try {
    const configPath = join(directory, "config.json");
    const ledger = join(directory, "ledger.md");
    const packetDir = join(directory, "packet");
    await mkdir(packetDir);
    await writeFile(
      configPath,
      JSON.stringify({
        owner: { email: "owner@example.test", github: "fixture-owner" },
        ledger,
        model: "fixture/model",
        principles: { document: "dispatch://TEST-43/artifact/principles" },
        kinds: {
          approvals: "off",
          questions: "off",
          code_owner_reviews: "decide",
          deployments: "off",
        },
      })
    );
    const document = "01222222-1111-4222-8333-000000000003";
    const query = `?as_of=${encodeURIComponent(cut)}`;
    await writeFile(
      join(directory, "dispatch"),
      `#!/bin/sh
case "$*" in
  'api --path /api/v1/issues/TEST-43/artifacts/principles'|'api --path /api/v1/issues/TEST-43/artifacts/principles${query}')
    printf '%s\\n' '{"id":"${document}","slug":"principles","issue_key":"TEST-43"}' ;;
  'api --path /api/v1/artifacts/${document}/text')
    printf '%s\\n' '{"version":2,"markdown":"${currentPrinciple}"}' ;;
  'api --path /api/v1/artifacts/${document}/text${query}')
    printf '%s\\n' '{"version":1,"markdown":"The previous build queue policy."}' ;;
  *) exit 2 ;;
esac
`,
      { mode: 0o700 }
    );
    const work = {
      kind: "code_owner_reviews",
      item: "https://github.com/example/service/pull/44",
      project: "TEST",
      revision: "0123456789abcdef0123456789abcdef01234567",
      arrived,
      entry_id: "queued-review",
      free_at: arrived,
      mode: "decide",
      packetDir,
    };
    await writeFile(
      join(packetDir, "facts.json"),
      JSON.stringify({
        item: { ...work, issue, evidence_at: cut },
        facts: { subject: "Review the pull request.", evidence: [] },
        withheld: [],
      })
    );
    const code = `
import { loadConfig } from ${JSON.stringify(join(lib, "config.ts"))};
import { newEntry } from ${JSON.stringify(join(lib, "entry.ts"))};
import { prepareJudgeInputs } from ${JSON.stringify(join(lib, "judge-files.ts"))};
import { finalJudgeMode } from ${JSON.stringify(join(lib, "judge-instructions.ts"))};
const config = loadConfig(${JSON.stringify(configPath)});
config.changed_at = "2026-01-02T00:01:00Z";
const work = ${JSON.stringify(work)};
const job = { work, session: "fixture", configPath: config.path, ledger: config.ledger,
  checkout: ${JSON.stringify(directory)}, standalone: false, started: work.arrived };
const fields = { kind: work.kind, actor: "fixture", session: "fixture", at: work.arrived,
  report: "dispatch://TEST-44" };
const round = newEntry({ ...fields, type: "round", state: "met", measurement: "shadow", owner_answers: 40 });
const rows = [round, newEntry({ ...fields, type: "shadow_report", round_id: round.id, answered_at: work.arrived })];
const { instructionsRevision } = await prepareJudgeInputs(job.checkout, job, config, rows);
const mode = await finalJudgeMode(config, work, rows, ${JSON.stringify(cut)}, instructionsRevision, instructionsRevision);
const instructions = await Bun.file(job.checkout + "/instructions.json").json();
const facts = await Bun.file(job.checkout + "/facts.json").json();
console.log(JSON.stringify({ mode, guidance: instructions.principles.text, cut: facts.as_of }));
`;
    const child = Bun.spawn([process.execPath, "--eval", code], {
      env: { ...process.env, PATH: `${directory}:${process.env.PATH}`, XDG_STATE_HOME: directory },
      stdout: "pipe",
      stderr: "pipe",
    });
    const [status, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    expect(status, stderr).toBe(0);
    expect(JSON.parse(stdout)).toEqual({ mode: "decide", guidance: currentPrinciple, cut });
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});
