import { appendFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import type {
  SourceResult,
  WorkItem,
} from "../../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { effectiveMode, loadConfig } from "../../../../skills/owner-proxy/scripts/lib/config.ts";
import { writeDispatchPackets } from "../../../../skills/owner-proxy/scripts/lib/dispatch-packets.ts";
import {
  entrySection,
  newEntry,
  type ProxyEntry,
  renderEntry,
} from "../../../../skills/owner-proxy/scripts/lib/entry.ts";
import { insertInDay } from "../../../../skills/owner-proxy/scripts/lib/entry-format.ts";
import { readJudgeInstructions } from "../../../../skills/owner-proxy/scripts/lib/judge-instructions.ts";
import {
  DISPATCH_QUESTION_SUBJECT,
  type DispatchItem,
  decisionEvidenceCut,
} from "../../../../skills/owner-proxy/scripts/lib/judge-packet.ts";
import {
  judgeDirectory,
  startJudge,
} from "../../../../skills/owner-proxy/scripts/lib/judge-runtime.ts";
import judgeTools from "../../../../skills/owner-proxy/scripts/lib/judge-tools.ts";
import { openLedger } from "../../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { runWake } from "../../../../skills/owner-proxy/scripts/lib/wake-engine.ts";
import { appendDecideMeasurements } from "./decide-measurements.ts";
import { attestDispatchFixture } from "./dispatch-attestation.ts";

const askId = "d45d5c9a-3e67-4708-961a-004ab45a7528";
const project = "DEMO";
const issue = "DEMO-1";
const item = `dispatch://${issue}/ask/${askId}`;
const askPath = `/api/v1/asks/${askId}`;
const owner = "owner@example.test";
const bearer = "replacement-fixture-bearer";
const tokenId = "replacement-fixture-token";
const kind = "questions";
const oldPrinciple = "Approve the synthetic fixture change.";
const newPrinciple = "Hold the synthetic fixture change for the owner.";
const question = "Proceed with the synthetic change?";

function stream(text: Promise<string>) {
  let cancelled = false;
  return new ReadableStream<Uint8Array>({
    async pull(controller) {
      const bytes = await text;
      if (cancelled) return;
      if (bytes) controller.enqueue(Buffer.from(bytes));
      controller.close();
    },
    cancel() {
      cancelled = true;
    },
  });
}

function dispatchRead(args: string[]) {
  if (args[0] === "--expect-owner" && args[1] === owner) args.splice(0, 2);
  const abort = new AbortController();
  const reply = (async () => {
    const origin = new URL(process.env.DISPATCH_URL ?? "");
    const target = new URL(args[1], origin);
    if (
      origin.hostname !== "127.0.0.1" ||
      target.origin !== origin.origin ||
      args[0] !== "--path" ||
      args.length !== 2
    ) {
      throw new Error("Unexpected Dispatch fixture read");
    }
    const response = await fetch(target, {
      headers: { Authorization: `Bearer ${bearer}` },
      signal: abort.signal,
      redirect: "error",
    });
    if (!response.ok) throw new Error(`Dispatch fixture returned HTTP ${response.status}`);
    return { code: 0, stdout: await response.text(), stderr: "" };
  })().catch((error: unknown) => ({ code: 1, stdout: "", stderr: String(error) }));
  return {
    exited: reply.then(({ code }) => code),
    stdout: stream(reply.then(({ stdout }) => stdout)),
    stderr: stream(reply.then(({ stderr }) => stderr)),
    kill: () => abort.abort(),
  };
}

export function installReplacementTransports() {
  const spawn = Bun.spawn;
  Bun.spawn = ((input: string[] | { cmd: string[] }, options?: { cwd?: string }) => {
    const argv = Array.isArray(input) ? input : input.cmd;
    if (argv[0] === "timeout" && argv[3] === process.env.OWNER_PROXY_OMP) {
      if (!options?.cwd) throw new Error("The fixture model needs a judge directory");
      return modelProcess(argv, options.cwd);
    }
    const separator =
      argv[0] === "agent-secrets" && argv[1] === "FIXTURE_READ=DISPATCH_TOKEN"
        ? argv.indexOf("--")
        : -1;
    const [executable, action, ...args] = argv.slice(separator + 1);
    if (executable === "dispatch" && action === "api") return dispatchRead(args);
    return Reflect.apply(spawn, Bun, [input, options]);
  }) as typeof Bun.spawn;
}

interface ModelRead {
  session: string;
  principle: string;
}

interface JudgeObservation {
  session: string;
  first?: ProxyEntry;
  verdict?: ProxyEntry;
  types: string[];
  model?: ModelRead;
}

export interface ReplacementObservation {
  original: JudgeObservation;
  replacement?: JudgeObservation;
  work: WorkItem[];
  cancelled?: ProxyEntry;
  oldRevision: string;
  newRevision: string;
  editedDuringSend: boolean;
  posts: { path: string; session: string | null }[];
}

function judgeReplies(directory: string, session: string) {
  const tools = new Map<string, () => Promise<{ content: { text: string }[] }>>();
  const previous = process.env.OWNER_PROXY_JUDGE_DIRECTORY;
  process.env.OWNER_PROXY_JUDGE_DIRECTORY = directory;
  try {
    judgeTools({
      on() {},
      registerTool({ name, execute }) {
        tools.set(name, execute);
      },
    });
  } finally {
    if (previous === undefined) delete process.env.OWNER_PROXY_JUDGE_DIRECTORY;
    else process.env.OWNER_PROXY_JUDGE_DIRECTORY = previous;
  }
  let principle = "";
  return async (id: string) => {
    const first = id === "judgement-1";
    const reads = first
      ? [
          "owner_proxy_facts",
          "owner_proxy_instructions",
          "dispatch_decision_support",
          "owner_proxy_thread",
        ]
      : ["dispatch_decision_support"];
    for (const name of reads) {
      const execute = tools.get(name);
      if (!execute) throw new Error(`No registered tool ${name}`);
      const result = await execute();
      if (name === "owner_proxy_instructions") {
        principle = JSON.parse(result.content[0].text).principles.text;
      }
    }
    if (first) {
      await Bun.write(
        join(directory, "fixture-model.json"),
        JSON.stringify({ session, principle })
      );
    }
    return principle === newPrinciple
      ? { verdict: "hold", hold_reason: "owner-only-setting", evidence: [] }
      : {
          verdict: "act",
          action: "answer",
          ...(!first && { selected: ["Proceed"] }),
          act_text: "Proceed with the fixture change.",
          evidence: [{ link: item, quote: "The synthetic change is ready for a decision." }],
        };
  };
}

function modelProcess(argv: string[], directory: string) {
  const session = argv[argv.indexOf("--session-id") + 1];
  const reader = argv.includes("--skills=dispatch-decision-support,using-dispatch");
  const reply = reader
    ? async () => {
        const skills = ["dispatch-decision-support", "using-dispatch"].map((skill) =>
          JSON.stringify({ skill, path: "SKILL.md" })
        );
        await Bun.write(join(directory, "skills.jsonl"), `${skills.join("\n")}\n`);
        return [];
      }
    : judgeReplies(directory, session);
  const { promise: exited, resolve: finish } = Promise.withResolvers<number>();
  let output: ReadableStreamDefaultController<Uint8Array>;
  const stdout = new ReadableStream<Uint8Array>({
    start(controller) {
      output = controller;
    },
  });
  let closed = false;
  function close(code = 0) {
    if (closed) return;
    closed = true;
    output.close();
    finish(code);
  }
  function send(frame: unknown) {
    if (!closed) output.enqueue(Buffer.from(`${JSON.stringify(frame)}\n`));
  }
  return {
    pid: process.pid,
    exited,
    stdout,
    kill: () => close(1),
    stdin: {
      write(line: string) {
        const { id } = JSON.parse(line) as { id: string };
        void reply(id)
          .then((value) => {
            send({
              type: "message_end",
              message: {
                role: "assistant",
                content: [{ type: "text", text: JSON.stringify(value) }],
              },
            });
            send({ type: "prompt_result", id, status: "completed" });
          })
          .catch(async (error: unknown) => {
            await appendFile(join(directory, "omp.stderr"), `${String(error)}\n`);
            close(1);
          });
      },
      flush() {},
      end: () => close(),
    },
  };
}

export async function runReplacement(dir: string): Promise<ReplacementObservation> {
  const configPath = join(dir, "proxy.json");
  const principlesPath = join(dir, "principles.md");
  const ledgerPath = join(dir, "ledger.md");
  const ledger = openLedger(ledgerPath);
  const parent = crypto.randomUUID();
  const row = (fields: Record<string, unknown>) =>
    newEntry({ session: parent, actor: parent, kind: "proxy", ...fields });
  const arrived = new Date(Date.now() - 5000).toISOString();
  const sourceItem = { item, project, revision: null, arrived };
  const posts: ReplacementObservation["posts"] = [];
  let answer:
    | { user: string; at: string; text: string; act: { session: string; token_id: string } }
    | undefined;
  let editedDuringSend = false;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const { pathname: path } = new URL(request.url);
      const session = request.headers.get("x-owner-proxy-judge-session");
      if (request.method === "POST") posts.push({ path, session });
      if (request.headers.get("authorization") !== `Bearer ${bearer}`)
        return new Response(null, { status: 401 });
      if (path === "/auth/whoami") return Response.json({ login: owner, token_id: tokenId });
      if (path === `/api/v1/issues/${issue}`)
        return Response.json({ key: issue, title: "Synthetic change for the fixture" });
      if (path === "/api/v1") {
        return Response.json({
          routes: [
            { method: "GET", path: "/api/v1/asks/{id}" },
            { method: "GET", path: "/api/v1/events/log" },
            { method: "POST", path: "/api/v1/asks/{id}/answer" },
          ],
        });
      }
      if (path === "/api/v2") {
        return Response.json({
          items: [{ method: "GET", path: "/api/v2/events/{id}" }],
          offset: 0,
          total: 1,
          limit: 1,
        });
      }
      if (path === `${askPath}/answer` && request.method === "POST" && session) {
        const body = (await request.json()) as { text: string };
        answer = {
          user: owner,
          at: new Date().toISOString(),
          text: body.text,
          act: { session, token_id: tokenId },
        };
        return Response.json({ id: askId, answer, write_recipients: { event_ids: [911] } });
      }
      if (path === "/api/v2/events/911" && answer) {
        return Response.json({
          id: 911,
          type: "ask.answered",
          project,
          actor: { kind: "user", id: owner, act: answer.act },
          payload: { id: askId, answer },
        });
      }
      if (path === askPath && request.method === "GET") {
        if (session && !editedDuringSend) {
          await Bun.write(principlesPath, newPrinciple);
          editedDuringSend = true;
        }
        return Response.json({
          ask: {
            id: askId,
            issue_key: issue,
            kind: "question",
            question,
            created_at: arrived,
            edited_at: null,
            state: answer ? "answered" : "open",
            waiting_on_person: owner,
            options: [{ label: "Proceed" }],
            answer: answer ?? null,
          },
          replies: [],
        });
      }
      return new Response(null, { status: 404 });
    },
  });
  const omp = join(dir, "omp");
  const readFixture = join(dir, "dispatch-read.mjs");
  const env = {
    BUN_OPTIONS: `--preload=${readFixture}`,
    ...attestDispatchFixture(dir, server.url.origin),
    OWNER_PROXY_OMP: omp,
    PATH: `${dir}:/usr/bin:/bin`,
    HOME: dir,
    TMPDIR: dir,
    XDG_STATE_HOME: dir,
  };
  const previous = Object.keys(env).map((key) => [key, process.env[key]] as const);
  try {
    Object.assign(process.env, env);
    await Promise.all([
      Bun.write(
        readFixture,
        `import { installReplacementTransports } from ${JSON.stringify(import.meta.path)};
installReplacementTransports();
`
      ),
      writeFile(
        join(dir, "agent-secrets"),
        `#!/bin/sh
[ "$1" = --grant ] && [ "$2" = fixture-grant ] && [ "$3" = FIXTURE_WRITE=OWNER_PROXY_ACT_CREDENTIAL ] || exit 4
shift 3
[ "$1" = --reason ] && [ "$3" = -- ] || exit 6
shift 3
export OWNER_PROXY_ACT_CREDENTIAL=${bearer}
exec "$@"
`,
        { mode: 0o700 }
      ),
      writeFile(
        join(dir, "dispatch"),
        `#!/bin/sh
if [ "$1" = comment ] && [ "$2" = --ref ] && [ "$3" = dispatch://${issue} ]; then exec cat >/dev/null; fi
exit 4
`,
        { mode: 0o700 }
      ),
      writeFile(join(dir, "envoy"), '#!/bin/sh\n[ "$1" = send ] || exit 4\nexec cat >/dev/null\n', {
        mode: 0o700,
      }),
      Bun.write(principlesPath, oldPrinciple),
      Bun.write(
        configPath,
        JSON.stringify({
          owner: { email: owner, github: "owner" },
          ledger: ledgerPath,
          report_to: `file:${join(dir, "reports.jsonl")}`,
          model: "fixture",
          kinds: {
            approvals: "off",
            questions: "decide",
            code_owner_reviews: "off",
            deployments: "off",
          },
          credentials: { dispatch: { read: "FIXTURE_READ", write: "FIXTURE_WRITE" } },
          principles: { path: principlesPath },
          sample: 0,
        })
      ),
    ]);
    const config = loadConfig(configPath);
    let markdown = "";
    const seed = {
      ...ledger,
      async append(entry: ProxyEntry) {
        markdown = insertInDay(
          markdown,
          entry.at.slice(0, 10),
          entrySection(entry),
          renderEntry(entry)
        );
        return entry;
      },
    };
    await appendDecideMeasurements(seed, config, kind, parent);
    const start = await seed.append(
      row({
        type: "start",
        state: "active",
        at: new Date(Date.parse(config.changed_at) - 100).toISOString(),
      })
    );
    await seed.append(
      row({
        type: "grant_status",
        start_id: start.id,
        config_at: config.changed_at,
        write_grants: { FIXTURE_WRITE: "fixture-grant" },
        write_grant_expiries: { FIXTURE_WRITE: null },
      })
    );
    await seed.append(
      row({
        type: "sample_draw",
        kind,
        item,
        project,
        revision: sourceItem.revision,
        mode: "decide",
        rate: 0,
        sampled: false,
      })
    );
    await Bun.write(ledgerPath, markdown);
    const packetItem: DispatchItem = { ...sourceItem, kind, issue, id: askId, documents: [] };
    const packetDir = await writeDispatchPackets(
      dir,
      { ...packetItem, evidence_at: decisionEvidenceCut(packetItem) },
      {
        subject: DISPATCH_QUESTION_SUBJECT,
        evidence: [{ link: item, text: "The synthetic change is ready for a decision." }],
      },
      { question, options: [{ label: "Proceed" }] },
      []
    );
    const readInventory = async (): Promise<SourceResult> => ({
      ok: true,
      count: answer ? 0 : 1,
      items: answer ? [] : [sourceItem],
      emptyConfirmed: true,
    });
    async function wake() {
      const records = await ledger.readDays();
      return runWake({
        now: new Date(),
        records,
        session: parent,
        sources: [
          {
            kind,
            mode: (scope) => effectiveMode(config, records, kind, scope),
            waiting: readInventory,
            full: readInventory,
          },
        ],
        append(fields) {
          const persisted = JSON.parse(JSON.stringify(fields));
          return ledger.append(row(persisted));
        },
        alwaysAsk: [],
        report: async () => ({ ownerDelivered: true, pending: [], errors: [] }),
      });
    }
    async function observeJudge(work: WorkItem): Promise<JudgeObservation> {
      const { session, completion } = await startJudge({ ...work, packetDir }, config);
      const { exitCode } = await completion;
      const directory = judgeDirectory(session);
      if (exitCode !== 0) {
        const stderr = Bun.file(join(directory, "omp.stderr"));
        throw new Error(
          `Judge ${session} exited ${exitCode}${(await stderr.exists()) ? `: ${await stderr.text()}` : ""}`
        );
      }
      const rows = (await ledger.readDays()).filter(
        (entry) => entry.judge_session === session && entry.item === item
      );
      const model = Bun.file(join(directory, "fixture-model.json"));
      return {
        session,
        first: rows.find(({ type }) => type === "verdict_before"),
        verdict: rows.find(({ type }) => type === "verdict"),
        types: rows.map(({ type }) => type),
        model: (await model.exists()) ? await model.json() : undefined,
      };
    }
    const old = await readJudgeInstructions(config, project, await ledger.readDays());
    const initial = await wake();
    if (initial.work.length !== 1)
      throw new Error(`Expected one initial item: ${JSON.stringify(initial.work)}`);
    const original = await observeJudge(initial.work[0]);
    const records = await ledger.readDays();
    const cancelled = records.findLast(
      ({ type, judge_session }) => type === "cancelled" && judge_session === original.session
    );
    const newRevision = (await readJudgeInstructions(config, project, records)).revision;
    const { work } = await wake();
    const replacement = work[0] ? await observeJudge(work[0]) : undefined;
    return {
      original,
      replacement,
      work,
      cancelled,
      oldRevision: old.revision,
      newRevision,
      editedDuringSend,
      posts,
    };
  } finally {
    server.stop(true);
    for (const [key, value] of previous) {
      if (value === undefined) delete process.env[key];
      else process.env[key] = value;
    }
  }
}

if (import.meta.main) {
  const dir = Bun.argv[2];
  if (!dir) throw new Error("The replacement fixture needs its scratch directory");
  console.log(JSON.stringify(await runReplacement(dir)));
}
