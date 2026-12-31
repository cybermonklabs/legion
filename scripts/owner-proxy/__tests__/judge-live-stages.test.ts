import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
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
  createdAt?: string;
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
    createdAt: "2026-01-01T23:00:00.000Z",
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
      const modelAnswer =
        fixture.name === "ordinary question"
          ? { ...answer, act_text: "Keep the existing build queue. The owner's proxy wrote this." }
          : answer;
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
          created_at: fixture.createdAt ?? arrived,
          edited_at: fixture.createdAt ? arrived : null,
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
  resolved_repo: null,
};
else if (url.pathname === "/api/v1/issues/TEST-42/asks") result = [
  ${JSON.stringify(ask.ask)},
  { id: "01222222-1111-4222-8333-555555555555", question: "Which prior build queue worked?" }
];
else if (url.pathname === "/api/v1/issues/TEST-42/comments") result = [];
else if (url.pathname === "/api/v1/issues/TEST-43/artifacts/principles") result = { id: "fixture-principles" };
else if (url.pathname === "/api/v1/artifacts/fixture-principles/text") result = {
  version: url.searchParams.has("as_of") ? 1 : 2,
  markdown: url.searchParams.has("as_of") ? "The previous build queue policy." : ${JSON.stringify(currentPrinciple)},
};
else if (url.pathname === "/api/v1/search" && url.searchParams.get("q") === "prior build queue") result = {
  results: [
    { kind: "comment", id: "01222222-1111-4222-8333-666666666666", snippet: ${JSON.stringify(sensitive)} },
    { kind: "comment", id: "01222222-1111-4222-8333-777777777777", snippet: "Independent precedent" },
    { kind: "document", id: "01222222-1111-4222-8333-888888888888", snippet: "Use a new queue" },
  ], total: 3, offset: 0, limit: 20,
};
else if (url.pathname === "/api/v1/comments/01222222-1111-4222-8333-666666666666" &&
  url.searchParams.get("as_of") === ${JSON.stringify(cut)}) result = {
  comment: { id: "01222222-1111-4222-8333-666666666666", ask_id: ${JSON.stringify(askId)} }
};
else if (url.pathname === "/api/v1/comments/01222222-1111-4222-8333-777777777777" &&
  url.searchParams.get("as_of") === ${JSON.stringify(cut)}) result = {
  comment: { id: "01222222-1111-4222-8333-777777777777", ask_id: null }
};
else if (url.pathname === "/api/v1/search") result = { results: [] };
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
    if (scenario === "later issue title") {
      const { content } = await tools.get("decision_dispatch_read").execute("earlier-asks", {
        path: "/api/v1/issues/TEST-42/asks"
      });
      const asks = JSON.parse(content[0].text);
      if (!asks.some(row => row.question === "Which prior build queue worked?"))
        throw new Error("Earlier sibling decision did not reach the reader");
      if (JSON.stringify(asks).includes(${JSON.stringify(sensitive)}) || JSON.stringify(asks).includes("Use a new queue"))
        throw new Error("The current ask reached Decision Support before the first verdict");
      const search = await tools.get("decision_dispatch_read").execute("search", {
        path: "/api/v1/search?q=prior+build+queue"
      });
      const page = JSON.parse(search.content[0].text);
      if (page.results.length !== 3 || !page.results.some(row => row.snippet === "Independent precedent"))
        throw new Error("Unrelated search evidence or search pagination was lost");
      if (JSON.stringify(page).includes(${JSON.stringify(sensitive)}) || JSON.stringify(page).includes("Use a new queue"))
        throw new Error("The current ask reached Decision Support in a historical search snippet");
    }
    reply = [];
  } else if (++turn === 1) {
    for (const name of ["owner_proxy_facts", "dispatch_decision_support", "owner_proxy_instructions"])
      await tools.get(name).execute();
    if (scenario === "unreadable late packet") await Bun.write("packet/argument.json", "{");
    if (scenario === "empty packet without a completed late response")
      await Bun.write("packet/argument.json", JSON.stringify({argument:"",entries:[]}));
    reply = ${JSON.stringify(modelAnswer)};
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
          : modelAnswer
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
  project:"TEST", revision:${JSON.stringify(fixture.createdAt ? arrived : null)}, mode:"shadow",
  arrived:${JSON.stringify(fixture.createdAt ?? arrived)}, state:"open",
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
      expect(result.exitCode, child.stderr.toString()).toBe(0);
      expect(rows.map((row: { type: string }) => row.type)).toEqual([
        "found",
        "judging",
        "verdict_before",
        "verdict",
      ]);
      const [, , before, final] = rows;
      expect(before.verdict_before).toMatchObject(answer);
      expect(final.verdict_before_hash).toBe(before.verdict_before_hash);
      expect(final.arrived).toBe(arrived);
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
