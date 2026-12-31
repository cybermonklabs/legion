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
const missingSpec = "dispatch://TEST/artifact/spec-queue-md";
const missingSpecId = "01222222-1111-4222-8333-555555555555";
const answer = {
  verdict: "act",
  action: "answer",
  act_text: "Keep the existing build queue.\n\nWritten by the owner's proxy, an agent that acts for the owner.",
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
  holdEvidence?: "missing" | "object" | "malformed entry" | "empty";
  holdReason?: string;
  rejectHold?: "first" | "late";
  alwaysAsk?: string[];
  lateFailureReason?: string;
  retryReason?: string;
  wording?: "omitted" | "blank";
  standalone?: boolean;
  changeDuringFacts?: "edit" | "hand-back";
  approvalScenario?: "intact" | "hand-back-after-verdict";
  measurePreparation?: boolean;
  // The slow cases use these to stay well within their limits. A shell script answers the
  // decision reader with no Bun process. The queued parent reads the packet in memory, with no
  // `dispatch` or `flock` launch for each read.
  emptyDecisionReader?: boolean;
  inMemoryPacketReads?: boolean;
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
  ...(["intact", "hand-back-after-verdict"] as const).map((approvalScenario) => ({
    name: `an approval with ${approvalScenario}`,
    currentTitle: title,
    createdAt: "2026-01-01T23:00:00.000Z",
    label: "Keep the existing queue",
    lateHold: false,
    approvalScenario,
  })),
  ...(["omitted", "blank"] as const).flatMap((wording) => [
    {
      name: `an approval with ${wording} dated wording`,
      currentTitle: title,
      createdAt: "2026-01-01T23:00:00.000Z",
      label: "Keep the existing queue",
      lateHold: false,
      approvalScenario: "intact" as const,
      wording,
    },
    {
      name: `a queued question with ${wording} dated wording`,
      currentTitle: title,
      label: "Keep the existing queue",
      lateHold: false,
      wording,
    },
  ]),
  {
    name: "packet preparation in the deadline",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: false,
    measurePreparation: true,
  },
  { name: "option label", currentTitle: title, label: sensitive, lateHold: false },
  { name: "mandatory hold", currentTitle: title, label: "Keep the existing queue", lateHold: true },
  ...(["missing", "object", "malformed entry"] as const).map((holdEvidence) => ({
    name: `a late hold with ${holdEvidence} evidence`,
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: true,
    holdEvidence,
    retryReason: "The late judgement response was unreadable or incomplete",
  })),
  {
    name: "a mandatory hold with an empty evidence list",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: true,
    holdEvidence: "empty",
  },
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
    rejectHold: "late",
    emptyDecisionReader: true,
    inMemoryPacketReads: true,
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
    rejectHold: "late",
    emptyDecisionReader: true,
    inMemoryPacketReads: true,
  },
  {
    name: "a blank late hold reason",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: true,
    holdReason: " ",
    rejectHold: "late",
    emptyDecisionReader: true,
    inMemoryPacketReads: true,
  },
  {
    name: "an unrecognized first hold reason",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: false,
    holdReason: "unfamiliar technology",
    rejectHold: "first",
    emptyDecisionReader: true,
    inMemoryPacketReads: true,
  },
  {
    name: "an unrecognized hold on a standalone judgement",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: true,
    holdReason: "unfamiliar technology",
    rejectHold: "late",
    standalone: true,
    emptyDecisionReader: true,
  },
  {
    name: "refused late response",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: false,
    retryReason: "The late judgement response did not complete",
    emptyDecisionReader: true,
    inMemoryPacketReads: true,
  },
  ...[
    ["malformed late response", "The late judgement response was unreadable or incomplete"],
    ["incomplete late verdict", "The late judgement response was unreadable or incomplete"],
    [
      "empty packet without a completed late response",
      "The late judgement response did not complete",
    ],
  ].map(([name, retryReason]) => ({
    name,
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: false,
    retryReason,
  })),
  {
    name: "unreadable late packet",
    currentTitle: title,
    label: "Keep the existing queue",
    lateHold: false,
    lateFailureReason: "The late argument packet could not be read",
  },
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
      const modelLauncher = fixture.emptyDecisionReader
        ? join(directory, "judge-model.ts")
        : launcher;
      const change = fixture.changeDuringFacts;
      const transition = join(directory, "dispatch-updated");
      const approvalScenario = fixture.approvalScenario;
      const approval = change === "hand-back" || approvalScenario !== undefined;
      const preparing = join(directory, "prepare-start");
      const retried = join(directory, "retry-started");
      const modelStarted = join(directory, "model-started");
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
          report_to: "file:./notices.jsonl",
          ...(fixture.name === "ordinary question" ? { specs: { TEST: [missingSpec] } } : {}),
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
      const queuedRetry =
        !fixture.standalone &&
        (fixture.rejectHold !== undefined || fixture.name === "refused late response");
      const dispatchDetails = join(directory, "dispatch-details");
      const shellText = (text: string) => `'${text.replaceAll("'", "'\\''")}'`;
      const shellJson = (value: unknown) => `printf '%s\\n' ${shellText(JSON.stringify(value))}`;
      const details = `exec ${shellText(dispatchDetails)} "$@"`;
      const events = [
        { seq: 2, type: "ask.edited", created_at: ask.edited_at, payload: ask },
        { seq: 1, type: "ask.opened", created_at: ask.created_at, payload: ask },
      ];
      const movedEvents = [
        { seq: 3, type: "ask.handed_back", created_at: movedAt, payload: ask },
        ...events,
      ];
      const eventPage = (items: typeof events) => ({
        items,
        total: items.length,
        limit: 200,
        offset: 0,
      });
      // Serve fixed responses directly. Route the time-sensitive cases through the full fixture.
      await writeFile(
        join(directory, "dispatch"),
        `#!/bin/sh
case "$1:$2:$3" in
  doc-read:--ref:*)
    if [ "$4" = --as-of ]; then
      printf '%s' 'The previous build queue policy.'
    else
      printf '%s' ${shellText(currentPrinciple)}
    fi
    ;;
  'api:--path:/api/v1/projects/TEST/artifacts/spec-queue-md?'*)
    ${shellJson({
      id: missingSpecId, project: "TEST", issue_key: null,
      kind: "doc", slug: "spec-queue-md", name: "spec-queue.md",
    })}
    ;;
  'api:--path:/api/v1/artifacts/${missingSpecId}/events?'*)
    ${shellJson([])}
    ;;
  'api:--path:/api/v1/asks/${askId}'|'api:--path:/api/v1/asks/${askId}?'*)
    ${change === "edit" || fixture.wording ? details : shellJson({ ask })}
    ;;
  'api:--path:/api/v1/issues/TEST-42'|'api:--path:/api/v1/issues/TEST-42?'*)
    ${fixture.currentTitle === title ? shellJson({ title }) : details}
    ;;
  'api:--path:/api/v1/issues/TEST-42/comments'|'api:--path:/api/v1/issues/TEST-42/comments?'*)
    if ${!!fixture.measurePreparation}; then
      date +%s%3N > ${shellText(preparing)} || exit 1
    fi
    ${change ? details : shellJson([])}
    ;;
  'api:--path:/api/v2/issues/TEST-42/events'|'api:--path:/api/v2/issues/TEST-42/events?'*)
    if ${approval && (change !== undefined || approvalScenario === "hand-back-after-verdict")} && [ -f ${shellText(transition)} ]; then
      ${shellJson(eventPage(movedEvents))}
    elif ${approval}; then
      ${shellJson(eventPage(events))}
    else
      ${details}
    fi
    ;;
  'api:--path:/api/v1/artifacts/${approvalDocument.artifact_id}/versions/2'|'api:--path:/api/v1/artifacts/${approvalDocument.artifact_id}/versions/2?'*)
    ${approval ? shellJson({ number: 2, markdown: "The build queue policy." }) : details}
    ;;
  'api:--path:/api/v1/search?'*)
    ${fixture.name === "later issue title" ? details : shellJson({ results: [] })}
    ;;
  *)
    ${details}
    ;;
esac
`,
        { mode: 0o700 }
      );
      await writeFile(
        dispatchDetails,
        `#!${process.execPath}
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
  const wording = ${JSON.stringify(fixture.wording)};
  if (asOf !== null && wording === "omitted") delete ask.question;
  if (asOf !== null && wording === "blank") ask.question = "  ";
  const atChangedRequest = asOf === null || Date.parse(asOf) >= Date.parse(${JSON.stringify(movedAt)});
  result = { ask: moved && change === "edit" && atChangedRequest
    ? { ...ask, edited_at: ${JSON.stringify(movedAt)}, question: ${JSON.stringify(revisedQuestion)} }
    : ask };
}
else if (url.pathname === "/api/v1/issues/TEST-42") result = {
  title: beforeOpening ? ${JSON.stringify(title)} : ${JSON.stringify(fixture.currentTitle)},
};
else if (url.pathname === "/api/v1/issues/TEST-42/asks") result = [
  ask,
  { id: "01222222-1111-4222-8333-555555555555", question: "Which prior build queue worked?" }
];
else if (url.pathname === "/api/v1/issues/TEST-42/comments") {
  const comment = ${JSON.stringify(newEvidence)};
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
        modelLauncher,
        `#!${process.execPath}
const flags = Bun.argv.slice(2);
await Bun.write(${JSON.stringify(modelStarted)}, "started");
const retry = await Bun.file(${JSON.stringify(retried)}).exists();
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
    reply = !retry && ${fixture.rejectHold === "first"}
      ? ${JSON.stringify({ ...hold, hold_reason: fixture.holdReason })}
      : ${JSON.stringify(modelAnswer)};
  } else {
    if (scenario === "refused late response" || scenario === "empty packet without a completed late response") {
      console.log(JSON.stringify({type:"response",id:request.id,success:false,error:"Synthetic refusal"}));
      continue;
    }
    if (!request.message.includes(${JSON.stringify(lateQuestion)}))
      throw new Error("Missing late argument");
    if (scenario === "malformed late response") {
      console.log(JSON.stringify({type:"message_end",message:{role:"assistant",content:[{type:"text",text:'{"verdict":'}]}}));
      console.log(JSON.stringify({type:"prompt_result",id:request.id,status:"completed"}));
      continue;
    }
    reply = retry ? ${JSON.stringify(hold)} : ${JSON.stringify(
      fixture.name === "incomplete late verdict"
        ? { verdict: "act", action: "answer" }
        : fixture.lateHold
          ? {
              ...hold,
              hold_reason: fixture.holdReason ?? hold.hold_reason,
              evidence:
                fixture.holdEvidence === undefined
                  ? [{ link: item, quote: fixture.holdQuote ?? sensitive }]
                  : {
                      missing: undefined,
                      object: { link: item, quote: sensitive },
                      "malformed entry": [{ link: item, quote: 7 }],
                      empty: [],
                    }[fixture.holdEvidence],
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
      if (fixture.emptyDecisionReader) {
        await writeFile(
          launcher,
          `#!/bin/sh
for flag in "$@"; do
  if [ "$flag" = --skills=dispatch-decision-support,using-dispatch ]; then
    IFS= read -r prompt || exit 1
    printf '%s\\n' '{"skill":"dispatch-decision-support","path":"SKILL.md"}' \\
      '{"skill":"using-dispatch","path":"SKILL.md"}' > skills.jsonl || exit 1
    printf '%s\\n' '{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"[]"}]}}' \\
      '{"type":"prompt_result","id":"judgement-1","status":"completed"}'
    exit
  fi
done
exec ${shellText(process.execPath)} ${shellText(modelLauncher)} "$@"
`,
          { mode: 0o700 }
        );
      }
      const code = `
import { mkdtemp } from "node:fs/promises";
import { join } from "node:path";
import { loadConfig } from ${JSON.stringify(join(lib, "config.ts"))};
import { openLedger } from ${JSON.stringify(join(lib, "ledger.ts"))};
import { newEntry } from ${JSON.stringify(join(lib, "entry.ts"))};
import { prepareJudgePacket } from ${JSON.stringify(join(lib, "judge-files.ts"))};
import { startJudge, judgeDirectory } from ${JSON.stringify(join(lib, "judge-runtime.ts"))};
import { readWork } from ${JSON.stringify(join(lib, "judge-work.ts"))};
const config = loadConfig(${JSON.stringify(config)});
const ledger = openLedger(config.ledger);
const found = await ledger.append(newEntry({ type:"found", kind:"questions", item:${JSON.stringify(item)},
  project:"TEST", revision:${JSON.stringify(fixture.createdAt ? arrived : null)}, mode:"shadow",
  arrived:${JSON.stringify(arrived)}, state:"open",
  session:"fixture-session", actor:"fixture-parent" }));
const preparePacket = ${
        fixture.inMemoryPacketReads
          ? `async (work) => {
  const packetRoot = await mkdtemp(${JSON.stringify(join(directory, "queued-packet-"))});
  const askPath = "/api/v1/asks/${askId}";
  const issuePath = "/api/v1/issues/TEST-42";
  const ask = ${JSON.stringify({ ask })};
  const arrival = ${JSON.stringify(arrived)};
  const cutoff = ${JSON.stringify(cut)};
  const reads = [
    ["facts", askPath, undefined, ask],
    ["facts", askPath, arrival, ask],
    ["facts", issuePath, cutoff, ${JSON.stringify({ title })}],
    ["facts", issuePath + "/comments", cutoff, []],
    ["argument", askPath, arrival, ask],
    ["closing", askPath, undefined, ask],
  ];
  const read = (phase) => async (path, asOf) => {
    const [expectedPhase, expectedPath, expectedCutoff, response] = reads.shift() ?? [];
    if (phase !== expectedPhase || path !== expectedPath || asOf !== expectedCutoff) {
      throw new Error(
        "Unexpected packet read (" + [phase, path, asOf].join(", ") +
        "), expected (" + [expectedPhase, expectedPath, expectedCutoff].join(", ") + ")"
      );
    }
    return response;
  };
  await prepareJudgePacket({
    work: readWork(work),
    session: crypto.randomUUID(),
    configPath: config.path,
    checkout: process.cwd(),
    ledger: config.ledger,
    started: new Date().toISOString(),
    standalone: false,
  }, config.owner.email, packetRoot, {
    readFacts: read("facts"),
    readArgument: read("argument"),
    readClosing: read("closing"),
  });
  if (reads.length) throw new Error("Missing expected packet reads: " + JSON.stringify(reads));
  return join(packetRoot, "packet");
}`
          : "undefined"
      };
const startClaim = (entryId) => {
  const work = { ...found, entry_id:entryId, free_at:null };
  return startJudge(work, config, preparePacket && (() => preparePacket(work)));
};
const keepAlive = setTimeout(() => { throw new Error("Judge did not return"); }, 20_000);
try {
  const running = await startClaim(found.id);
  const result = await running.completion;
  const rows = await ledger.readDays();
  if (${fixture.wording !== undefined}) {
    console.log(JSON.stringify({ result, rows }));
  } else if (${fixture.rejectHold !== undefined || fixture.retryReason !== undefined}) {
    const released = rows.at(-1);
    let second;
    if (released?.type === "retry" && ${queuedRetry}) {
      if (${fixture.rejectHold !== undefined}) await Bun.write(${JSON.stringify(retried)}, "starting again");
      const next = await startClaim(released.id);
      second = await next.completion;
    }
    console.log(JSON.stringify({ result, second, rows:await ledger.readDays() }));
  } else {
    const root = judgeDirectory(running.session);
    const facts = await Bun.file(root + "/packet/facts.json").json();
    const reads = (await Bun.file(root + "/reads.jsonl").text()).trim().split("\\n").map((line) => JSON.parse(line));
    console.log(JSON.stringify({ result, facts, reads, rows }));
  }
} finally {
  clearTimeout(keepAlive);
}
`;
      const command =
        change || approvalScenario || fixture.standalone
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
          timeout: 24_000,
        });
      }
      const child = invoke();
      if (fixture.wording) {
        expect(child.exitCode, `${child.stdout.toString()}\n${child.stderr.toString()}`).toBe(0);
        const rows = await openLedger(ledger).readDays();
        const kind = approval ? "approval" : "question";
        const final = rows.at(-1);
        expect(final).toMatchObject({
          item,
          kind: `${kind}s`,
          type: "verdict",
          state: "final",
          verdict: "cannot_judge",
          cannot_judge_reason: `The dated Dispatch ${kind} has no readable wording`,
          ...(approval ? { request_seq: 2 } : {}),
        });
        if (!approval) expect(JSON.parse(child.stdout.toString()).result.exitCode).toBe(0);
        expect(await Bun.file(modelStarted).exists()).toBe(false);
        const saved = join(
          directory,
          "legion",
          "owner-proxy",
          "judges",
          String(final?.judge_session)
        );
        expect(await Bun.file(join(saved, "packet", "argument.json")).json()).toMatchObject({
          argument: "",
          option_labels: [],
          allowedActions: expect.any(Array),
        });
        return;
      }
      if (fixture.standalone) {
        expect(child.exitCode).toBe(1);
        const rows = await openLedger(ledger).readDays();
        expect(rows.map((row) => row.type)).toEqual(["judging", "verdict_before", "retry"]);
        expect(rows[2]).toMatchObject({
          rejected_hold_reason: fixture.holdReason,
          verdict_before_hash: rows[1].verdict_before_hash,
        });
        await Bun.write(retried, "starting again");
        const next = invoke();
        expect(next.exitCode, `${next.stdout.toString()}\n${next.stderr.toString()}`).toBe(0);
        const { entry } = JSON.parse(next.stdout.toString());
        expect(entry).toMatchObject({ verdict: "hold", hold_reason: hold.hold_reason });
        expect(entry.judge_session).not.toBe(rows[2].judge_session);
        return;
      }
      expect(child.exitCode, `${child.stdout.toString()}\n${child.stderr.toString()}`).toBe(0);
      if (fixture.retryReason) {
        const { result, second, rows } = JSON.parse(child.stdout.toString());
        const repeated = fixture.name === "refused late response";
        expect(rows.map((row: { type: string }) => row.type)).toEqual([
          "found",
          "judging",
          "verdict_before",
          "retry",
          ...(repeated ? ["judging", "verdict_before", "retry"] : []),
        ]);
        const [, , before, retry] = rows;
        expect(retry).toMatchObject({
          state: "retry",
          reason: fixture.retryReason,
          verdict_before: before.verdict_before,
          verdict_before_hash: before.verdict_before_hash,
        });
        expect(retry.verdict).toBeUndefined();
        expect(result.exitCode).toBe(1);
        if (repeated) {
          const [, , , , claim, secondBefore, secondRetry] = rows;
          expect(secondRetry).toMatchObject({
            state: "retry",
            attempts: 2,
            judge_session: claim.judge_session,
            verdict_before_hash: secondBefore.verdict_before_hash,
          });
          expect(secondRetry.judge_session).not.toBe(retry.judge_session);
          expect(second.exitCode).toBe(1);
        }
        return;
      }
      if (fixture.rejectHold) {
        const { rows, second } = JSON.parse(child.stdout.toString());
        expect(rows.map((row: { type: string }) => row.type)).toEqual([
          "found",
          "judging",
          ...(fixture.rejectHold === "late" ? ["verdict_before"] : []),
          "retry",
          "judging",
          "verdict_before",
          "verdict",
        ]);
        const first = rows[1];
        const [rejected, claimedAgain, sealedAgain, final] = rows.slice(-4);
        expect(rejected).toMatchObject({
          state: "retry",
          judge_session: first.judge_session,
          rejected_hold_reason: fixture.holdReason,
        });
        if (fixture.rejectHold === "late") {
          expect(rejected.verdict_before).toMatchObject(answer);
          expect(rejected.verdict_before_hash).toBe(rows[2].verdict_before_hash);
        }
        expect(sealedAgain.judge_session).toBe(claimedAgain.judge_session);
        expect(final.verdict_before_hash).toBe(sealedAgain.verdict_before_hash);
        expect(rejected.verdict).toBeUndefined();
        expect(final).toMatchObject({
          judge_session: claimedAgain.judge_session,
          verdict: "hold",
          hold_reason: hold.hold_reason,
        });
        expect(final.judge_session).not.toBe(first.judge_session);
        expect(second.exitCode).toBe(0);
        return;
      }
      if (approvalScenario) {
        const first = JSON.parse(child.stdout.toString()).entry;
        expect(first).toMatchObject({ type: "verdict", verdict: "act", request_seq: 2 });
        const saved = join(directory, "legion", "owner-proxy", "judges", first.judge_session);
        expect(await Bun.file(join(saved, "packet", "argument.json")).json()).toMatchObject({
          option_labels: [],
          allowedActions: expect.any(Array),
        });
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
      if (fixture.name === "ordinary question") {
        expect(instructions.missing_approved_specs).toEqual([missingSpec]);
        expect(before.missing_approved_specs).toEqual([missingSpec]);
        expect(final.missing_approved_specs).toEqual([missingSpec]);
      }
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
      if (fixture.name === "option label") {
        expect(late.value).toMatchObject({
          option_labels: [sensitive, "Use a new queue"],
          allowedActions: expect.any(Array),
        });
      }
      if (fixture.lateHold) {
        expect({
          verdict: final.verdict,
          verifierLaunched: await Bun.file(marker).exists(),
        }).toEqual({
          verdict: "hold",
          verifierLaunched: false,
        });
        expect(final).toMatchObject(
          fixture.holdQuote === undefined && fixture.holdEvidence !== "empty"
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
  30_000
);
