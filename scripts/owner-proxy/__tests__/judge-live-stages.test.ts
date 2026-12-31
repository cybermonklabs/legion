import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const lib = join(import.meta.dir, "../../../skills/owner-proxy/scripts/lib");
const cli = join(lib, "../owner-proxy.ts");
const askId = "01222222-1111-4222-8333-444444444444";
const issue = "dispatch://TEST-42";
const item = `${issue}/ask/${askId}`;
const arrived = "2026-01-02T00:00:00.000Z";
const cut = "2026-01-01T23:59:59.999999Z";
const movedAt = "2026-01-02T01:00:00.000Z";
const movedCut = "2026-01-02T00:59:59.999999Z";
const newEvidenceAt = "2026-01-02T00:30:00.000Z";
const newEvidence = {
  id: "01222222-1111-4222-8333-999999999999",
  author: { id: "owner@example.test" },
  body: "The queue has capacity after the review.",
  created_at: newEvidenceAt,
};
const approvalDocument = {
  artifact_id: "01222222-1111-4222-8333-aaaaaaaaaaaa",
  name: "queue.md",
  version: 2,
  requested_version: 2,
};
const revisedQuestion = "Can we keep the existing queue after the capacity review?";
const sensitive = "The proposed step opens an outside account.";
const title = "Build queue selection";
const currentPrinciple = "Prefer the existing build queue while it has capacity.";
const alwaysAsk = "approve a purchase over the configured limit";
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
  alwaysAsk?: string[];
  lateFailureReason?: string;
  changeDuringFacts?: "edit" | "hand-back";
  approvalScenario?: "intact" | "omitted" | "blank" | "hand-back-after-verdict";
  measurePreparation?: boolean;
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
  {
    name: "an edit during packet assembly",
    currentTitle: title,
    createdAt: "2026-01-01T23:00:00.000Z",
    label: "Keep the existing queue",
    lateHold: false,
    changeDuringFacts: "edit",
  },
  {
    name: "an approval hand-back during packet assembly",
    currentTitle: title,
    createdAt: "2026-01-01T23:00:00.000Z",
    label: "Keep the existing queue",
    lateHold: false,
    changeDuringFacts: "hand-back",
  },
  ...(["intact", "omitted", "blank", "hand-back-after-verdict"] as const).map(
    (approvalScenario) => ({
      name: `an approval with ${approvalScenario}`,
      currentTitle: title,
      createdAt: "2026-01-01T23:00:00.000Z",
      label: "Keep the existing queue",
      lateHold: false,
      approvalScenario,
    })
  ),
  {
    name: "packet preparation in the deadline",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: false,
    measurePreparation: true,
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
    name: "mandatory hold with a category written with spaces",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: true,
    holdReason: "outside account",
  },
  {
    name: "arbitrary hold reason with a real argument quote",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: true,
    holdReason: "unfamiliar technology",
    lateFailureReason: "The late judgement response was unreadable or incomplete",
  },
  {
    name: "the exact configured hold reason with a real argument quote",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: true,
    alwaysAsk: [alwaysAsk],
    holdReason: alwaysAsk,
  },
  {
    name: "a prefix of the configured hold reason with a real argument quote",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: true,
    alwaysAsk: [alwaysAsk],
    holdReason: "approve a purchase",
    lateFailureReason: "The late judgement response was unreadable or incomplete",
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
      const change = fixture.changeDuringFacts;
      const transition = join(directory, "dispatch-updated");
      const approvalScenario = fixture.approvalScenario;
      const approval = change === "hand-back" || approvalScenario !== undefined;
      const preparing = join(directory, "prepare-start");
      const lateQuestion = change === "edit" ? revisedQuestion : sensitive;
      const modelAnswer = approval
        ? { ...answer, action: "approve" }
        : fixture.name === "ordinary question"
          ? { ...answer, act_text: "Keep the existing build queue. The owner's proxy wrote this." }
          : answer;
      await writeFile(
        config,
        JSON.stringify({
          owner: { email: "owner@example.test", github: "fixture-owner" },
          model: "fixture/model",
          principles: { document: "dispatch://TEST-43/artifact/principles" },
          kinds: {
            approvals: approval ? "shadow" : "off",
            questions: "shadow",
            code_owner_reviews: "off",
            deployments: "off",
          },
          ledger,
          always_ask: fixture.alwaysAsk,
        })
      );
      const ask = {
        id: askId,
        issue_key: "TEST-42",
        kind: approval ? "approval" : "question",
        state: "open",
        created_at: fixture.createdAt ?? arrived,
        edited_at: fixture.createdAt ? arrived : null,
        question: sensitive,
        ...(approval
          ? { approval: { ...approvalDocument, documents: [approvalDocument] } }
          : { options: [{ label: fixture.label }, { label: "Use a new queue" }] }),
      };
      await writeFile(
        join(directory, "dispatch"),
        `#!${process.execPath}
if (Bun.argv[2] === "doc-read") {
  await Bun.write(Bun.stdout, Bun.argv.includes("--as-of") ? "The previous build queue policy." : ${JSON.stringify(currentPrinciple)});
  process.exit(0);
}
const url = new URL(Bun.argv[Bun.argv.indexOf("--path") + 1], "http://localhost");
const asOf = url.searchParams.get("as_of");
const beforeOpening = asOf !== null && Date.parse(asOf) < Date.parse(${JSON.stringify(arrived)});
const change = ${JSON.stringify(change)};
const approvalScenario = ${JSON.stringify(approvalScenario)};
const transition = Bun.file(${JSON.stringify(transition)});
const moved = (change !== undefined || approvalScenario === "hand-back-after-verdict") && await transition.exists();
const ask = ${JSON.stringify(ask)};
let result;
if (url.pathname === "/api/v1/asks/${askId}") {
  if (asOf !== null && approvalScenario === "omitted") delete ask.question;
  if (asOf !== null && approvalScenario === "blank") ask.question = "  ";
  const atChangedRequest = asOf === null || Date.parse(asOf) >= Date.parse(${JSON.stringify(movedAt)});
  result = { ask: moved && change === "edit" && atChangedRequest
    ? { ...ask, edited_at: ${JSON.stringify(movedAt)}, question: ${JSON.stringify(revisedQuestion)} }
    : ask };
}
else if (url.pathname === "/api/v2/issues/TEST-42/events" && ask.kind === "approval") {
  const items = [
    { seq: 2, type: "ask.edited", created_at: ask.edited_at, payload: ask },
    { seq: 1, type: "ask.opened", created_at: ask.created_at, payload: ask },
  ];
  if (moved)
    items.unshift({ seq: 3, type: "ask.handed_back", created_at: ${JSON.stringify(movedAt)}, payload: ask });
  result = { items, total: items.length, limit: 200, offset: 0 };
}
else if (url.pathname === "/api/v1/artifacts/${approvalDocument.artifact_id}/versions/2" &&
  ask.kind === "approval") result = { number: 2, markdown: "The build queue policy." };
else if (url.pathname === "/api/v1/issues/TEST-42") result = {
  title: beforeOpening ? ${JSON.stringify(title)} : ${JSON.stringify(fixture.currentTitle)},
};
else if (url.pathname === "/api/v1/issues/TEST-42/asks") result = [
  ask,
  { id: "01222222-1111-4222-8333-555555555555", question: "Which prior build queue worked?" }
];
else if (url.pathname === "/api/v1/issues/TEST-42/comments") {
  const comment = ${JSON.stringify(newEvidence)};
  if (${!!fixture.measurePreparation}) {
    await Bun.write(${JSON.stringify(preparing)}, String(Date.now()));
  }
  result = change && (asOf === null || Date.parse(asOf) >= Date.parse(comment.created_at))
    ? [comment] : [];
  if (change && !moved) await Bun.write(transition, "updated");
}
else if (url.pathname === "/api/v1/search" && url.searchParams.get("q") === "prior build queue") result = {
  results: [
    { kind: "comment", id: "01222222-1111-4222-8333-666666666666", snippet: ${JSON.stringify(sensitive)} },
    { kind: "comment", id: "01222222-1111-4222-8333-777777777777", snippet: "Independent precedent" },
    { kind: "document", id: "01222222-1111-4222-8333-888888888888", snippet: "Use a new queue" },
  ], total: 3, offset: 0, limit: 20,
};
else if (url.pathname === "/api/v1/comments/01222222-1111-4222-8333-666666666666" &&
  beforeOpening) result = {
  comment: { id: "01222222-1111-4222-8333-666666666666", ask_id: ${JSON.stringify(askId)} }
};
else if (url.pathname === "/api/v1/comments/01222222-1111-4222-8333-777777777777" &&
  beforeOpening) result = {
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
    if (scenario === "empty packet without a completed late response") {
      const { binding } = await Bun.file("packet/argument.json").json();
      await Bun.write("packet/argument.json", JSON.stringify({binding,argument:"",entries:[]}));
    }
    reply = ${JSON.stringify(modelAnswer)};
  } else {
    if (scenario === "refused late response" || scenario === "empty packet without a completed late response") {
      console.log(JSON.stringify({type:"response",id:request.id,success:false,error:"Synthetic refusal"}));
      continue;
    }
    if (!["an approval with omitted", "an approval with blank"].includes(scenario) && !request.message.includes(${JSON.stringify(lateQuestion)}))
      throw new Error("Missing late argument");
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
  arrived:${JSON.stringify(arrived)}, state:"open",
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
      const command =
        change || approvalScenario
          ? [process.execPath, cli, "judge", "--config", config, "--item", item, "--ledger", ledger]
          : [process.execPath, "--eval", code];
      function invoke() {
        return Bun.spawnSync(command, {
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
      }
      const child = invoke();
      if (approvalScenario === "omitted" || approvalScenario === "blank") {
        expect(child.exitCode, child.stdout.toString()).toBe(1);
        expect(JSON.parse(child.stdout.toString()).error).toContain("has no readable wording");
        expect(await openLedger(ledger).readDays()).toEqual([]);
        return;
      }
      expect(child.exitCode, `${child.stdout.toString()}\n${child.stderr.toString()}`).toBe(0);
      if (approvalScenario) {
        const first = JSON.parse(child.stdout.toString()).entry;
        expect(first).toMatchObject({ type: "verdict", verdict: "act", request_seq: 2 });
        if (approvalScenario === "hand-back-after-verdict") {
          await Bun.write(transition, "handed back after first verdict");
          const next = invoke();
          expect(next.exitCode, `${next.stdout.toString()}\n${next.stderr.toString()}`).toBe(0);
          const second = JSON.parse(next.stdout.toString()).entry;
          expect(second).toMatchObject({
            type: "verdict",
            verdict: "act",
            request_seq: 3,
            arrived: movedAt,
            revision: first.revision,
          });
          expect(second.judge_session).not.toBe(first.judge_session);
          const rows = (await openLedger(ledger).readDays()).filter(
            (row) => row.type === "verdict"
          );
          expect(rows.map((row) => [row.id, row.request_seq])).toEqual([
            [first.id, 2],
            [second.id, 3],
          ]);
        }
        return;
      }
      if (change) {
        const { entry } = JSON.parse(child.stdout.toString());
        const root = join(directory, "legion", "owner-proxy", "judges", entry.judge_session);
        const { item: packet, facts } = await Bun.file(join(root, "packet", "facts.json")).json();
        const argument = await Bun.file(join(root, "packet", "argument.json")).json();
        const revision = approval
          ? { documents: [{ artifact_id: approvalDocument.artifact_id, version: 2 }] }
          : movedAt;
        expect({
          item: packet,
          ledger: entry,
          evidence: facts.evidence.map(({ link }: { link: string }) => link),
          argument: argument.argument,
        }).toMatchObject({
          item: { revision, arrived: movedAt, evidence_at: approval ? movedAt : movedCut },
          ledger: { revision, arrived: movedAt },
          evidence: expect.arrayContaining([`${issue}/comment/${newEvidence.id}`]),
          argument: expect.stringContaining(lateQuestion),
        });
        const rows = await openLedger(ledger).readDays();
        expect(rows.map((row) => row.type)).toEqual(["judging", "verdict_before", "verdict"]);
        const [, before, final] = rows;
        expect(before).toMatchObject({ revision, arrived: movedAt, verdict_before: modelAnswer });
        expect(final.verdict_before_hash).toBe(before.verdict_before_hash);
        expect(before.initial_reads).toContain(newEvidence.body);
        expect(before.initial_reads).not.toContain(lateQuestion);
        expect(before.initial_reads).not.toContain(sensitive);
        const reads = (await Bun.file(join(root, "reads.jsonl")).text())
          .trim()
          .split("\n")
          .map((line) => JSON.parse(line));
        const late = reads.find((read) => read.name === "owner_proxy_argument");
        expect(late?.value.argument).toBe(argument.argument);
        expect(late?.at >= String(before.verdict_before_at)).toBe(true);
        return;
      }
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
      expect(final.arrived).toBe(arrived);
      if (fixture.measurePreparation) {
        const prepareStart = Number(await Bun.file(preparing).text());
        const root = join(directory, "legion", "owner-proxy", "judges", final.judge_session);
        const { deadline } = await Bun.file(join(root, "decision-request.json")).json();
        expect(prepareStart).toBeGreaterThan(0);
        expect(deadline - prepareStart).toBeLessThan(20 * 60_000);
      }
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
            ? { ...hold, hold_reason: fixture.alwaysAsk?.[0] ?? hold.hold_reason }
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
  125_000
);
