import { expect, test } from "bun:test";
import { mkdir, mkdtemp, readdir, rm, writeFile } from "node:fs/promises";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { newEntry, type ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import {
  type JudgeJob,
  judgeFields,
  readWork,
} from "../../../skills/owner-proxy/scripts/lib/judge-work.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import {
  privateJudgeEnvironment,
  runInPrivateJudgeWorker,
} from "./fixtures/private-judge-environment.ts";

const cutoff = "2026-05-15T12:00:00.000Z";
const caseCutoff = "2026-05-15T11:15:00.000Z";
const approvedAt = "2026-05-14T12:00:00.000Z";
const serviceId = "11111111-1111-4111-8111-111111111111";
const loggingId = "22222222-2222-4222-8222-222222222222";
const service = "dispatch://SHARED/artifact/spec-service-md";
const logging = "dispatch://PILOT/artifact/spec-logging-md";
const approvedText = "## Deployments\n\nKeep the staged queue until the capacity review.";
const replayText = "## Deployments\n\nMove the staged queue after the capacity review.";
const principlesText = "Use the rollout configuration kept by the project.";
const owner = "owner@example.test";
const modules = new URL("../../../skills/owner-proxy/scripts/lib/", import.meta.url);

const cases: {
  name: string;
  approved: boolean;
  fail: boolean;
  noSpecs?: boolean;
  replay?: "verified" | "stale";
}[] = [
  { name: "uses only native owner-approved text in a mixed Spec set", approved: true, fail: false },
  {
    name: "uses configured principles when the document has no native approval",
    approved: false,
    fail: false,
  },
  {
    name: "records a project with no configured Specs",
    approved: false,
    fail: false,
    noSpecs: true,
  },
  { name: "retries when a configured Spec's approval history fails", approved: true, fail: true },
  {
    name: "reads the selected immutable version from a verified replay pin",
    approved: true,
    fail: false,
    replay: "verified",
  },
  {
    name: "refuses a replay pin with a different native baseline",
    approved: true,
    fail: false,
    replay: "stale",
  },
];

test.each(cases)("approved Spec guidance $name", async ({ approved, fail, noSpecs, replay }) => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-spec-guidance-"));
  try {
    const configPath = join(directory, "config.json");
    const refs = noSpecs ? [] : approved ? [service, logging] : [logging];
    const calls = join(directory, "reads");
    const artifact = (id: string, project: string, slug: string, name: string) => ({
      id,
      project,
      slug,
      name,
      issue_key: null,
      kind: "doc",
      session_id: null,
      created_at: "2026-05-10T12:00:00.000Z",
      versions: [
        { number: 1, created_at: "2026-05-11T12:00:00.000Z" },
        { number: 2, created_at: "2026-05-13T12:00:00.000Z" },
        { number: 3, created_at: "2026-05-15T10:00:00.000Z", summary: "Unapproved manual edit" },
      ],
    });
    const path = (route: string, at: string) =>
      `${route}${route.includes("?") ? "&" : "?"}as_of=${encodeURIComponent(at)}`;
    const quote = (text: string) => `'${text.replaceAll("'", "'\\''")}'`;
    const serviceEvents = `/api/v1/artifacts/${serviceId}/events?order=desc&limit=100`;
    const loggingEvents = `/api/v1/artifacts/${loggingId}/events?order=desc&limit=100`;
    const approvedVersion = `/api/v1/artifacts/${serviceId}/versions/2?blocks=true`;
    const specRoutes = [
      [
        "/api/v1/projects/SHARED/artifacts/spec-service-md",
        artifact(serviceId, "SHARED", "spec-service-md", "spec-service.md"),
      ],
      [
        "/api/v1/projects/PILOT/artifacts/spec-logging-md",
        artifact(loggingId, "PILOT", "spec-logging-md", "spec-logging.md"),
      ],
      [
        serviceEvents,
        [
          {
            seq: 5,
            type: "artifact.approved",
            created_at: "2026-05-15T11:05:00.000Z",
            payload: {
              artifact_id: serviceId,
              version: 3,
              actor: { kind: "user", id: owner, act: { token_id: "fixture-proxy" } },
              kind: "person",
              carries_version: null,
            },
          },
          {
            seq: 4,
            type: "artifact.approved",
            created_at: "2026-05-15T11:00:00.000Z",
            payload: {
              artifact_id: serviceId,
              version: 3,
              actor: { kind: "user", id: "someone-else@example.test" },
              kind: "person",
              carries_version: null,
            },
          },
          {
            seq: 3,
            type: "artifact.approved",
            created_at: approvedAt,
            payload: {
              artifact_id: serviceId,
              version: 2,
              actor: { kind: "user", id: owner },
              kind: "person",
              carries_version: null,
            },
          },
        ],
      ],
      [loggingEvents, []],
      [
        approvedVersion,
        { number: 2, created_at: "2026-05-13T12:00:00.000Z", markdown: approvedText, blocks: [] },
      ],
      [
        `/api/v1/artifacts/${serviceId}/versions/3?blocks=true`,
        { number: 3, created_at: "2026-05-15T10:00:00.000Z", markdown: replayText, blocks: [] },
      ],
    ] as const;
    const routes = specRoutes.map(([route, response]) => {
      const action =
        fail && route === serviceEvents
          ? "printf 'dispatch: status: 503\\n' >&2; exit 1"
          : `printf '%s\\n' ${quote(JSON.stringify(response))}`;
      return `${quote(path(route, cutoff))}|${quote(path(route, caseCutoff))}) ${action} ;;`;
    });
    await Promise.all([
      Bun.write(
        configPath,
        JSON.stringify({
          owner: { email: owner, github: "fixture-owner" },
          model: "fixture/model",
          ledger: "./ledger.md",
          report_to: "file:./notices.jsonl",
          kinds: {
            approvals: "off",
            questions: "shadow",
            code_owner_reviews: "off",
            deployments: "off",
          },
          instructions: "Quote the exact provision governing the outcome.",
          principles: { text: principlesText },
          specs: noSpecs ? {} : { PILOT: refs },
        })
      ),
      writeFile(
        join(directory, "dispatch"),
        `#!/bin/sh
printf '%s\\n' "$3" >> ${quote(calls)}
case "$3" in
${routes.join("\n")}
*) printf 'unexpected read: %s\\n' "$3" >&2; exit 2 ;;
esac
`,
        { mode: 0o700 }
      ),
    ]);
    const work = readWork({
      kind: "questions",
      project: "PILOT",
      revision: null,
      item: "dispatch://PILOT-1/ask/33333333-3333-4333-8333-333333333333",
      entry_id: null,
      free_at: null,
      mode: "shadow",
      arrived: "2026-05-15T10:00:00.000Z",
    });
    const replayGuidance = replay
      ? {
          guidanceAt: cutoff,
          replayPins: [
            {
              ref: service,
              artifact: serviceId,
              nativeVersion: replay === "verified" ? 2 : 1,
              version: 3,
              approvedAt: "2026-05-15T11:30:00.000Z",
            },
          ],
        }
      : undefined;
    const decision = runInPrivateJudgeWorker<{
      missing_approved_specs?: string[];
      no_configured_specs?: boolean;
      guidanceRevision: string;
      copiedRevision?: string;
    }>(
      `import { loadConfig } from ${JSON.stringify(new URL("config.ts", modules).href)};
import { readJudgeInstructions, writeJudgeInstructions } from ${JSON.stringify(new URL("judge-instructions.ts", modules).href)};
const { directory, configPath, work, at, replay, noSpecs } = workerData;
const config = loadConfig(configPath);
const receipt = await writeJudgeInstructions(directory, config, work.project, [], at, work, replay);
const copiedRevision = noSpecs
  ? (await readJudgeInstructions(
      { ...config, path: configPath + ".copy", changed_at: "2026-05-15T12:01:00.000Z" },
      work.project, [], at
    )).revision
  : undefined;
parentPort.postMessage({ ...receipt, copiedRevision });`,
      privateJudgeEnvironment(directory),
      {
        directory,
        configPath,
        work,
        at: replay ? caseCutoff : cutoff,
        replay: replayGuidance,
        noSpecs,
      }
    );
    const packet = Bun.file(join(directory, "instructions.json"));
    if (fail) {
      await expect(decision).rejects.toThrow("/events");
      expect(await packet.exists()).toBe(false);
      return;
    }
    if (replay === "stale") {
      await expect(decision).rejects.toThrow("native approval");
      expect(await packet.exists()).toBe(false);
      return;
    }
    const receipt = await decision;
    const decoded = await packet.json();
    if (noSpecs) expect(receipt.copiedRevision).toBe(receipt.guidanceRevision);
    expect(receipt.no_configured_specs).toBe(noSpecs ? true : undefined);
    expect(receipt.missing_approved_specs).toEqual(noSpecs ? undefined : [logging]);
    expect(Object.keys(decoded).indexOf("guidance")).toBeLessThan(
      Object.keys(decoded).indexOf("instructions")
    );
    expect(decoded.instructions).toBe("Quote the exact provision governing the outcome.");
    expect(decoded.missing_approved_specs).toEqual(noSpecs ? [] : [logging]);
    if (approved) {
      expect(decoded.guidance).toEqual([
        {
          artifact: serviceId,
          ref: service,
          version: replay ? 3 : 2,
          markdown: replay ? replayText : approvedText,
        },
      ]);
      expect(decoded.principles).toBeUndefined();
      const called = await Bun.file(calls).text();
      if (replay) {
        expect(called).toContain(`as_of=${encodeURIComponent(cutoff)}`);
        expect(called).not.toContain(`as_of=${encodeURIComponent(caseCutoff)}`);
        expect(called).toContain("/versions/3");
        expect(called).not.toContain("/versions/2");
      } else {
        expect(called).not.toContain("/versions/3");
      }
    } else {
      expect(decoded.guidance).toEqual([]);
      expect(decoded.principles?.text).toBe(principlesText);
      if (noSpecs) expect(await Bun.file(calls).exists()).toBe(false);
      else expect(await Bun.file(calls).text()).not.toContain("/versions/");
    }
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

const eventsPath = `/api/v1/artifacts/${serviceId}/events?order=desc&limit=100`;
const finalRead = `Final Spec guidance ${eventsPath}`;
const initialRead = `Spec guidance ${eventsPath}`;
const priorDecision = "dispatch://PILOT-2/ask/44444444-4444-4444-8444-444444444444";
const precedent = {
  link: "https://github.com/example/repo/blob/aaa/ARCHITECTURE.md#L19",
  quote: "Prefer the legacy queue during incidents.",
};
const decision = { link: priorDecision, quote: "Use the replacement queue for this rollout." };
const principlesId = "33333333-3333-4333-8333-333333333333";
const linkedAsk = "55555555-5555-4555-8555-555555555555";
const principlesRef = "dispatch://PILOT/artifact/owner-principles-md";
const principlesPage = `- [Deployments](${service})\n- [Logging](${logging})\n`;
const governingLine = "Rollouts with audited logging must keep the audit feed active.";
const governingSource = `dispatch://PILOT/artifact/${loggingId}@v2`;

type JudgeScenario =
  | "final failure"
  | "initial failure"
  | "new instructions"
  | "new decision"
  | "new Spec version"
  | "linked principles";

async function guidanceJudge(directory: string, scenario: JudgeScenario) {
  const linked = scenario === "linked principles";
  const configPath = join(directory, "config.json");
  const ledgerPath = join(directory, "ledger.md");
  const packetDir = join(directory, "packet");
  const preload = join(directory, "judge-transports.js");
  const model = join(directory, "fixture-model");
  const env = privateJudgeEnvironment(directory, {
    FIXTURE_DIRECTORY: directory,
    OWNER_PROXY_OMP: model,
    OWNER_PROXY_REPLAY_SOCKET: undefined,
  });
  const config = {
    owner: { email: owner, github: "fixture-owner" },
    model: "fixture/model",
    ledger: ledgerPath,
    report_to: "file:./notices.jsonl",
    kinds: {
      approvals: linked ? "decide" : "off",
      questions: "off",
      code_owner_reviews: "decide",
      deployments: "off",
    },
    instructions: "Apply the rollout exception.",
    specs: { PILOT: linked ? [] : [service] },
    ...(linked && { principles: { document: principlesRef } }),
  };
  const binding = {
    kind: linked ? ("approvals" as const) : ("code_owner_reviews" as const),
    item: linked
      ? `dispatch://PILOT-21/ask/${linkedAsk}`
      : "https://github.com/example/repo/pull/21",
    revision: linked ? null : "a".repeat(40),
    project: "PILOT",
    arrived: caseCutoff,
  };
  const round = newEntry({
    type: "round",
    kind: binding.kind,
    measurement: "shadow",
    state: "met",
    at: approvedAt,
    report: "fixture-round",
    owner_answers: 10_000,
    session: "fixture",
    actor: "fixture",
  });
  const ledger = openLedger(ledgerPath);
  await ledger.append(round);
  await ledger.append(
    newEntry({
      type: "shadow_report",
      kind: binding.kind,
      round_id: round.id,
      at: approvedAt,
      report: round.report,
      answered_at: approvedAt,
      session: "fixture",
      actor: "fixture",
    })
  );
  await mkdir(packetDir);
  await Promise.all([
    Bun.write(configPath, JSON.stringify(config)),
    Bun.write(
      join(packetDir, "facts.json"),
      JSON.stringify({
        item: {
          ...binding,
          ...(linked
            ? { id: linkedAsk, issue: "PILOT-21", documents: [] }
            : { repository: "example/repo" }),
          evidence_at: caseCutoff,
        },
        facts: { subject: "Rollout with audited logging", evidence: [] },
        withheld: [],
      })
    ),
    Bun.write(
      join(packetDir, "argument.json"),
      JSON.stringify({ binding, argument: "", entries: [] })
    ),
    Bun.write(
      preload,
      `import { appendFileSync, existsSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const root = process.env.FIXTURE_DIRECTORY;
const changed = join(root, "changed");
const encoder = new TextEncoder();
const dispatchResponse = (code, stdout = "", stderr = "") => ({
  exited: Promise.resolve(code),
  stdout: new Blob([stdout]).stream(),
  stderr: new Blob([stderr]).stream(),
});
const jsonResponse = (value) => dispatchResponse(0, JSON.stringify(value) + "\\n");

function dispatch(cmd) {
  if (cmd.length !== 4 || cmd[1] !== "api" || cmd[2] !== "--path")
    throw new Error("Unexpected Dispatch fixture command: " + cmd.join(" "));
  const path = cmd[3].replace(/[?&]as_of=[^&]+$/, "");
  const moved = existsSync(changed);
  const version = ${scenario === "new Spec version"} && moved ? 3 : 2;
  switch (path) {
    case "/api/v1/projects/SHARED/artifacts/spec-service-md":
      return jsonResponse({
        id: ${JSON.stringify(serviceId)}, project: "SHARED", slug: "spec-service-md",
        name: "spec-service.md", issue_key: null, kind: "doc",
      });
    case ${JSON.stringify(eventsPath)}:
      if (${scenario === "initial failure"} || (${scenario === "final failure"} && moved))
        return dispatchResponse(1, "", "dispatch: status: 503\\n");
      return jsonResponse([{
        seq: 1, type: "artifact.approved", created_at: ${JSON.stringify(approvedAt)},
        payload: { artifact_id: ${JSON.stringify(serviceId)}, version,
          actor: { kind: "user", id: ${JSON.stringify(owner)} }, kind: "person" },
      }]);
    case ${JSON.stringify(`/api/v1/artifacts/${serviceId}/versions/`)} + version + "?blocks=true":
      return jsonResponse({
        number: version, created_at: "2026-05-13T12:00:00.000Z",
        markdown: ${JSON.stringify(
          linked
            ? `${approvedText}\n\n[Nested reference](dispatch://PILOT/artifact/nested-md)`
            : approvedText
        )}, blocks: [],
      });
    case "/api/v1/projects/PILOT/artifacts/owner-principles-md":
      return jsonResponse({ id: ${JSON.stringify(principlesId)}, project: "PILOT",
        slug: "owner-principles-md", issue_key: null, kind: "doc" });
    case ${JSON.stringify(`/api/v1/artifacts/${principlesId}/text`)}:
      return jsonResponse({ version: 1, markdown: ${JSON.stringify(principlesPage)} });
    case "/api/v1/projects/PILOT/artifacts/spec-logging-md":
      return jsonResponse({ id: ${JSON.stringify(loggingId)}, project: "PILOT",
        slug: "spec-logging-md", issue_key: null, kind: "doc" });
    case ${JSON.stringify(`/api/v1/artifacts/${loggingId}/events?order=desc&limit=100`)}:
      return jsonResponse([{
        seq: 1, type: "artifact.approved", created_at: ${JSON.stringify(approvedAt)},
        payload: { artifact_id: ${JSON.stringify(loggingId)}, version: 2,
          actor: { kind: "user", id: ${JSON.stringify(owner)} }, kind: "person" },
      }]);
    case ${JSON.stringify(`/api/v1/artifacts/${loggingId}/versions/2?blocks=true`)}:
      return jsonResponse({
        number: 2, created_at: "2026-05-13T12:00:00.000Z",
        markdown: ${JSON.stringify(`# Logging\n\n${governingLine}`)}, blocks: [],
      });
    case ${JSON.stringify(`/api/v1/asks/${linkedAsk}`)}:
      return jsonResponse({ ask: { id: ${JSON.stringify(linkedAsk)}, issue_key: "PILOT-21",
        created_at: ${JSON.stringify(caseCutoff)} }, replies: [] });
    case "/api/v1/asks/44444444-4444-4444-8444-444444444444":
      return jsonResponse({ ask: {
        id: "44444444-4444-4444-8444-444444444444", issue_key: "PILOT-2", artifact_id: null,
        question: "Which queue applies?", options: [], state: "answered", asked_of: ${JSON.stringify(owner)},
        answer: { user: ${JSON.stringify(owner)}, at: ${JSON.stringify(approvedAt)}, selected: [], text:
          ${JSON.stringify(decision.quote)} + (${scenario === "new decision"} && moved ? " Keep this as a permanent exception." : "") },
      } });
    default:
      throw new Error("Unexpected Dispatch fixture read: " + path);
  }
}

function modelReply(directory, { id }) {
  const first = id === "judgement-1";
  const instructions = JSON.parse(readFileSync(join(directory, "instructions.json"), "utf8"));
  if (instructions.guidance[0]?.markdown !== ${JSON.stringify(approvedText)})
    throw new Error("The fixture model did not receive the approved Spec");
  const records = ${JSON.stringify([
    {
      ...decision,
      kind: "answer",
      context: "Rollout exception",
      date: approvedAt,
      same_question: true,
      quotes: [decision.quote],
    },
    {
      ...precedent,
      kind: "principle",
      context: "Earlier architecture",
      date: approvedAt,
      same_question: false,
      quotes: [precedent.quote],
    },
  ])};
  const read = {
    name: "dispatch_decision_support",
    value: { records, as_of: new Date().toISOString(), session: id },
  };
  const reads = first ? [
    { name: "owner_proxy_facts" }, { name: "owner_proxy_instructions" }, read,
    { name: "owner_proxy_thread" },
  ] : [read];
  appendFileSync(join(directory, "reads.jsonl"), reads.map((row) => JSON.stringify(row) + "\\n").join(""));
  if (!first && !existsSync(changed)) {
    writeFileSync(changed, "");
    if (${scenario === "new instructions"})
      writeFileSync(join(root, "config.json"), ${JSON.stringify(
        JSON.stringify({ ...config, instructions: "Require the rollback drill." })
      )});
  }
  const update = instructions.instructions === "Require the rollback drill.";
  const verdict = {
    verdict: "act", action: update ? "request_changes" : "approve",
    act_text: update ? "Run the rollback drill." : "Approve the rollout on the replacement queue.",
    evidence: ${JSON.stringify([decision, precedent])},
  };
  return [
    { type: "message_end", message: {
      role: "assistant", content: [{ type: "text", text: JSON.stringify(verdict) }],
    } },
    { type: "prompt_result", id, status: "completed" },
  ];
}

async function linkedModelReply(tools, { id, message }) {
  const read = async (name, input = {}) => {
    const result = await tools.get(name).execute("fixture", input);
    return result.details ?? JSON.parse(result.content[0].text);
  };
  let result;
  if (tools.has("decision_read_skill")) {
    for (const name of ["dispatch-decision-support", "using-dispatch"])
      await tools.get("decision_read_skill").execute("fixture", { uri: "skill://" + name });
    result = [];
    for (const { source } of JSON.parse(message).linked_principles ?? []) {
      const document = await read("decision_linked_principle", { source });
      const quote = document.markdown.split("\\n").find((line) => line.startsWith("Rollouts with audited logging"));
      if (quote) result.push({
        kind: "principle", link: document.source, date: document.approved_at,
        same_question: false, context: "Audited logging during a rollout.", quotes: [quote],
      });
    }
  } else {
    const first = id === "judgement-1";
    if (first) {
      await read("owner_proxy_facts");
      await read("owner_proxy_instructions");
    }
    const { records } = await read("dispatch_decision_support");
    if (first) await read("owner_proxy_thread");
    const governing = records.find(({ kind }) => kind === "principle");
    result = governing
      ? { verdict: "act", action: "approve", act_text: "Keep the audit feed active.",
          evidence: [{ link: governing.link, quote: governing.quotes[0] }] }
      : { verdict: "act", action: "request_changes", act_text: "Identify the applicable guidance.",
          evidence: [{ link: ${JSON.stringify(binding.item)}, quote: "Rollout with audited logging" }] };
  }
  return [
    { type: "message_end", message: {
      role: "assistant", content: [{ type: "text", text: JSON.stringify(result) }],
    } },
    { type: "prompt_result", id, status: "completed" },
  ];
}

async function fixtureTools(extension, env) {
  const { default: activate } = await import(extension);
  const previous = process.env;
  process.env = env;
  try {
    const tools = new Map();
    activate({ on() {}, registerTool(tool) { tools.set(tool.name, tool); } });
    return tools;
  } finally {
    process.env = previous;
  }
}

function modelProcess(options, extension) {
  const tools = ${linked} ? fixtureTools(extension, options.env) : undefined;
  const { promise: exited, resolve: finish } = Promise.withResolvers();
  let output;
  const stdout = new ReadableStream({ start(controller) { output = controller; } });
  const end = () => {
    output.close();
    finish(0);
  };
  return {
    pid: process.pid, exited, stdout, kill: end,
    stdin: {
      write(input) {
        const request = JSON.parse(input);
        const send = (frames) => {
          for (const frame of frames) output.enqueue(encoder.encode(JSON.stringify(frame) + "\\n"));
        };
        if (!tools) send(modelReply(options.cwd, request));
        else tools.then((value) => linkedModelReply(value, request)).then(send, (error) => send([
          { type: "response", id: request.id, success: false, error: error.message },
        ]));
      },
      flush() {},
      end,
    },
  };
}

const spawn = Bun.spawn.bind(Bun);
Bun.spawn = (input, options) => {
  const cmd = Array.isArray(input) ? input : input.cmd;
  if (cmd[0] === "dispatch") return dispatch(cmd);
  if (cmd[0] === "timeout" && cmd[3] === ${JSON.stringify(model)})
    return modelProcess(options, cmd.at(-1));
  return spawn(input, options);
};
`
    ),
  ]);

  const work = readWork({ ...binding, mode: "decide", entry_id: null, free_at: null, packetDir });
  async function judge() {
    const session = crypto.randomUUID();
    const job: JudgeJob = {
      work,
      session,
      configPath,
      ledger: ledgerPath,
      checkout: directory,
      started: new Date().toISOString(),
      standalone: true,
    };
    const jobDir = join(directory, "state", "legion", "owner-proxy", "judges", session);
    await mkdir(jobDir, { recursive: true });
    await Bun.write(join(jobDir, "job.json"), JSON.stringify(job));
    const latest = (await ledger.readDays()).findLast((row) => row.item === work.item);
    await ledger.append(newEntry({ ...judgeFields(job), type: "judging", state: "judging" }), {
      ifLatest: latest?.id ?? null,
    });
    const worker = fileURLToPath(new URL("judge-run.ts", modules));
    const child = Bun.spawn([process.execPath, "--preload", preload, worker, session], {
      env,
      stderr: "pipe",
    });
    const [status, stderr] = await Promise.all([child.exited, new Response(child.stderr).text()]);
    const rows = (await ledger.readDays()).filter((row) => row.judge_session === session);
    return { status, stderr, rows };
  }
  async function ageFailure(read: string, firstFailureAt: string) {
    const history = join(directory, "state", "legion", "owner-proxy", "judge-reads");
    for (const name of await readdir(history)) {
      if (!name.endsWith(".json")) continue;
      const path = join(history, name);
      const failure = await Bun.file(path).json();
      if (failure.read === read) {
        await Bun.write(path, JSON.stringify({ ...failure, first_failure_at: firstFailureAt }));
        return;
      }
    }
    throw new Error(`The first failure did not record ${read}`);
  }
  return { judge, ageFailure };
}

test("a links-only principles document lets the verdict cite its second Spec", async () => {
  const directory = await mkdtemp(join(tmpdir(), "guidance-linked-principles-"));
  try {
    const { judge } = await guidanceJudge(directory, "linked principles");
    const { status, stderr, rows } = await judge();
    expect(status, stderr).toBe(0);
    expect(rows.at(-1)).toMatchObject({
      type: "verdict",
      verdict: "act",
      action: "approve",
      no_configured_specs: true,
      evidence: [{ link: governingSource, quote: governingLine }],
    });
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test.each(["new instructions", "new decision", "new Spec version"] as const)(
  "a judge releases the first verdict and seals the next judgement after %s",
  async (scenario) => {
    const directory = await mkdtemp(join(tmpdir(), "guidance-rejudge-"));
    try {
      const { judge } = await guidanceJudge(directory, scenario);
      const first = await judge();
      expect(
        first.rows.map(({ type }) => type),
        first.stderr
      ).toEqual(["judging", "verdict_before", "retry"]);
      expect(first.rows.at(-1)?.verdict).toBeUndefined();
      const next = await judge();
      expect(next.status, next.stderr).toBe(0);
      const verdict = next.rows.at(-1);
      expect(verdict).toMatchObject({
        type: "verdict",
        mode: "decide",
        verdict: "act",
        action: scenario === "new instructions" ? "request_changes" : "approve",
        act_text:
          (scenario === "new instructions"
            ? "Run the rollback drill."
            : "Approve the rollout on the replacement queue.") +
          "\n\nWritten by the owner's proxy, an agent that acts for the owner.",
        evidence: [decision, precedent],
        cited_decisions: [
          { source: decision.link, revision: expect.stringMatching(/^[a-f0-9]{64}$/) },
        ],
      });
      expect(verdict?.instructions_revision).not.toEqual(first.rows[1]?.instructions_revision);
      expect(verdict?.judge_session).not.toEqual(first.rows[1]?.judge_session);
      expect(verdict?.guidance_revision === first.rows[1]?.guidance_revision).toBe(
        scenario === "new decision"
      );
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  }
);

test.each(["final failure", "initial failure"] as const)(
  "a Spec %s retries and becomes cannot_judge after thirty minutes",
  async (scenario) => {
    const directory = await mkdtemp(join(tmpdir(), "guidance-failure-"));
    try {
      const { judge, ageFailure } = await guidanceJudge(directory, scenario);
      const first = await judge();
      expect(first.status, first.stderr).toBe(1);
      expect(first.rows.at(-1)).toMatchObject({
        type: "retry",
        reason: expect.stringContaining("503"),
      });
      expect(first.rows.some((row) => row.type === "verdict")).toBe(false);
      await rm(join(directory, "changed"), { force: true });
      const read = scenario === "final failure" ? finalRead : initialRead;
      const firstFailureAt = new Date(Date.now() - 30 * 60_000).toISOString();
      await ageFailure(read, firstFailureAt);
      const second = await judge();
      expect(second.status, second.stderr).toBe(0);
      const final: ProxyEntry | undefined = second.rows.at(-1);
      expect(final).toMatchObject({ type: "verdict", verdict: "cannot_judge", evidence: [] });
      expect(final?.cannot_judge_reason).toMatch(
        `The required read ${read} has failed since ${firstFailureAt}, most recently at `
      );
      expect(final?.cannot_judge_reason).toMatch(/\. Dispatch answered 503\.$/);
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  }
);

test.each(["shadow", "decide", "different project"] as const)(
  "the standalone replay command binds its guidance for %s",
  async (scope) => {
    const directory = await mkdtemp(join(tmpdir(), "spec-replay-"));
    const socket = join(directory, "read.sock");
    const server = createServer();
    try {
      await new Promise<void>((resolve, reject) => {
        server.once("error", reject);
        server.listen(socket, resolve);
      });
      const config = join(directory, "config.json");
      const pinsFile = join(directory, "pins.json");
      const packetDir = join(directory, "packet");
      const binding = {
        kind: "code_owner_reviews",
        item: "https://github.com/example/repo/pull/21",
        revision: "a".repeat(40),
        project: "PILOT",
        arrived: "2026-05-15T11:30:00.000Z",
      };
      const work = {
        ...binding,
        mode: scope === "decide" ? "decide" : "shadow",
        entry_id: null,
        free_at: null,
        packetDir,
      };
      const documents = [
        { ref: service, artifact: serviceId, nativeVersion: 2, version: 2, approvedAt },
      ];
      await mkdir(packetDir);
      await Promise.all([
        Bun.write(
          config,
          JSON.stringify({
            owner: { email: owner, github: "fixture-owner" },
            model: "fixture/model",
            ledger: "./ledger.md",
            report_to: "file:./notices.jsonl",
            kinds: {
              approvals: "off",
              questions: "off",
              code_owner_reviews: "shadow",
              deployments: "off",
            },
          })
        ),
        writeFile(
          pinsFile,
          JSON.stringify({
            project: scope === "different project" ? "OTHER" : binding.project,
            at: cutoff,
            documents,
          }),
          { mode: 0o600 }
        ),
        Bun.write(
          join(packetDir, "facts.json"),
          JSON.stringify({
            item: { ...binding, repository: "example/repo", evidence_at: caseCutoff },
            facts: { subject: "Review", evidence: [], cannotRead: "No patch in fixture" },
            withheld: [],
          })
        ),
        Bun.write(
          join(packetDir, "argument.json"),
          JSON.stringify({ binding, argument: "", entries: [] })
        ),
      ]);
      const cli = fileURLToPath(new URL("../owner-proxy.ts", modules));
      const child = Bun.spawn(
        [process.execPath, cli, "judge", "--config", config, "--work-json", "-"],
        {
          env: privateJudgeEnvironment(directory, {
            OWNER_PROXY_REPLAY_SOCKET: socket,
            OWNER_PROXY_REPLAY_GUIDANCE_AT: cutoff,
            OWNER_PROXY_REPLAY_SPEC_PINS: pinsFile,
          }),
          stdin: new Blob([JSON.stringify(work)]),
          stdout: "pipe",
          stderr: "pipe",
        }
      );
      const [status, output, error] = await Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
      if (scope === "different project") {
        expect(status).not.toBe(0);
        expect(JSON.parse(output).error).toContain("replay pin project or cutoff");
        return;
      }
      if (status !== 0) throw new Error(`${output}\n${error}`);
      const { session } = JSON.parse(output);
      const job = await Bun.file(
        join(directory, "state", "legion", "owner-proxy", "judges", session, "job.json")
      ).json();
      expect(job.work.mode).toBe("shadow");
      expect(job.replayGuidance).toEqual(
        scope === "shadow" ? { guidanceAt: cutoff, replayPins: documents } : undefined
      );
    } finally {
      server.close();
      await rm(directory, { recursive: true, force: true });
    }
  }
);
