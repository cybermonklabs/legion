import { beforeAll, expect, onTestFinished, test } from "bun:test";
import { chmod, mkdtemp, rm } from "node:fs/promises";
import { join } from "node:path";
import { Worker } from "node:worker_threads";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import type { ActResult } from "../../../skills/owner-proxy/scripts/lib/act-state.ts";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import {
  entrySection,
  newEntry,
  type ProxyEntry,
  renderEntry,
} from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { insertInDay } from "../../../skills/owner-proxy/scripts/lib/entry-format.ts";
import { readJudgeInstructions } from "../../../skills/owner-proxy/scripts/lib/judge-instructions.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import {
  readLedgerLocation,
  writeLedgerLocation,
} from "../../../skills/owner-proxy/scripts/lib/lifecycle-location.ts";
import { actsProgram, bundleActsPrograms } from "./fixtures/acts-programs.ts";
import { appendDecideMeasurements } from "./fixtures/decide-measurements.ts";

type CommandReply = [number, Partial<ActResult> & { error?: string }];

const root = memoryRoot();
const programs = temporaryDirectory("owner-proxy-act-cli-programs", { root });
const bundledCliWorker = join(programs, "fixture-act-cli.ts");
const cliWorker = `import { parentPort } from "node:worker_threads";
import { registerActCommand } from ${JSON.stringify(actsProgram("act.ts"))};
import { registerCommand, runCommand } from ${JSON.stringify(actsProgram("cli.ts"))};
import { switchLedgerCommand } from ${JSON.stringify(actsProgram("ledger-switch.ts"))};

const spawn = Bun.spawn;
Bun.spawn = (command, options) => {
  if (Array.isArray(command))
    return spawn(command, { ...options, env: options?.env ?? process.env });
  return spawn({ ...command, env: command.env ?? process.env });
};
registerActCommand();
registerCommand("switch-ledger", switchLedgerCommand);
parentPort.on("message", async ({ argv, session }) => {
  process.env.OMP_SESSION_ID = session;
  process.exitCode = 0;
  const output = [];
  const log = console.log;
  console.log = (value) => output.push(String(value));
  try {
    await runCommand(argv);
    parentPort.postMessage([process.exitCode, JSON.parse(output.join("\\n"))]);
  } finally {
    console.log = log;
    process.exitCode = 0;
  }
});
`;

beforeAll(async () => {
  const source = join(programs, "source", "fixture-act-cli.ts");
  await Bun.write(source, cliWorker);
  await bundleActsPrograms(programs, [source, actsProgram("act.ts"), actsProgram("act-send.ts")]);
});

const judge = "e2a53422-7c11-4437-944a-b2d79a711172";
const recoveryJudge = "c3feffcf-b520-464e-930e-3ccd5dd4ae77";
const ask = "806174c9-c818-4daf-a574-f833d3b7499d";
const askPath = `/api/v1/asks/${ask}`;
const at = "2026-11-26T01:00:00.500039Z";
const owner = "owner@example.com";
const bearer = "test-only-owner-bearer";
const token = "native-token-id-from-source";
const documents = [
  { artifact_id: "11111111-1111-4111-8111-111111111111", version: 5 },
  { artifact_id: "22222222-2222-4222-8222-222222222222", version: 2 },
];
const deploymentLink = "https://github.com/example/service/actions/runs/841#environment-12";

for (const scenario of [
  "accepted",
  "accepted-project",
  "identity-omitted",
  "source-token-omitted",
  "identity-token-mismatch",
  "event-token-mismatch",
  "committed-matching",
  "committed-unattributed",
  "committed-read-back-recovers",
  "committed-read-back-expires",
  "in-flight",
  "guarded-approval-in-flight",
  "guarded-approval-committed",
  "staged-ledger",
  "moved",
  "handoff",
  "deployment-link",
  "pre-send",
  "missing-route",
  "retired-instructions",
  "lost",
] as const) {
  const runScenario = async () => {
    const staged = scenario === "staged-ledger";
    const noIdentityToken = scenario === "identity-omitted";
    const approval = scenario.startsWith("guarded-approval-");
    const kind = approval ? "approvals" : "questions";
    const writePath = approval
      ? `/api/v2/artifacts/${documents[0]?.artifact_id}/approval-request-reviews`
      : `${askPath}/answer`;
    const expiredReadBack = scenario === "committed-read-back-expires";
    const committedReadFault = expiredReadBack || scenario === "committed-read-back-recovers";
    const committed =
      ["committed-matching", "committed-unattributed", "guarded-approval-committed"].includes(
        scenario
      ) || committedReadFault;
    const committedUnattributed = scenario === "committed-unattributed";
    const inFlight = scenario === "in-flight" || scenario === "guarded-approval-in-flight";
    const accepted =
      ["accepted", "accepted-project", "committed-matching", "guarded-approval-committed"].includes(
        scenario
      ) || staged;
    const unknown = [
      "source-token-omitted",
      "identity-token-mismatch",
      "event-token-mismatch",
    ].includes(scenario);
    const linked = scenario === "deployment-link";
    const missingRoute = scenario === "missing-route";
    const refusal =
      scenario === "moved"
        ? "ASK_EDITED"
        : scenario === "handoff"
          ? "ASK_WAITING_PERSON_CHANGED"
          : undefined;
    const dir = await mkdtemp(join(root, "owner-proxy-test-secrets-"));
    const calls: string[] = [];
    let completed = false;
    onTestFinished(async () => {
      if (completed) return;
      const ledger = await openLedger(join(dir, "ledger.md"))
        .readDays()
        .catch(() => []);
      const broker = await Bun.file(join(dir, "child-inheritance"))
        .text()
        .catch(() => "");
      console.error(
        JSON.stringify({ scenario, calls, broker, phases: ledger.map(({ type }) => type) })
      );
    });
    let worker: Worker | undefined;
    let closing = false;
    const keyedRequests: { key: string; body: string }[] = [];
    let answer: Record<string, unknown> | null = null;
    let readBackUnavailable = committedReadFault;
    let retireBeforeSending: (() => Promise<unknown>) | undefined;
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        const url = new URL(request.url);
        const path = url.pathname;
        if (request.headers.get("authorization") !== `Bearer ${bearer}`)
          return new Response("", { status: 401 });
        calls.push(`${request.method} ${path}`);
        if (path === "/auth/whoami") {
          if (scenario === "pre-send")
            return new Response("Fixture upstream unavailable", { status: 503 });
          return Response.json({
            login: owner,
            ...(noIdentityToken ? {} : { token_id: token }),
            ...(committed && { event_head: "909" }),
          });
        }
        if (path === "/api/v1") {
          return Response.json({
            routes: [
              { method: "GET", path: "/api/v1/asks/{id}" },
              { method: "GET", path: "/api/v1/events/log" },
              { method: "POST", path: "/api/v1/asks/{id}/answer" },
              { method: "GET", path: "/api/v1/artifacts/{id}" },
              { method: "GET", path: "/api/v1/artifacts/{id}/reviews" },
            ],
          });
        }
        if (missingRoute && path === "/api/v1/events/log") {
          return Response.json([
            { id: 910, project: "DEMO", kind: "question", type: "ask.opened" },
          ]);
        }
        if (committed && path === "/api/v1/events/log") {
          return Response.json([
            { id: 910, project: "DEMO", kind: "question", type: "ask.opened" },
            {
              id: 911,
              project: "DEMO",
              kind: approval ? "approval" : "question",
              type: "ask.answered",
            },
          ]);
        }
        if (path === "/api/v2") {
          const items = [{ method: "GET", path: "/api/v2" }];
          if (!missingRoute) items.push({ method: "GET", path: "/api/v2/events/{id}" });
          if (approval)
            items.push({ method: "POST", path: "/api/v2/artifacts/{id}/approval-request-reviews" });
          return Response.json({ items, limit: items.length, offset: 0, total: items.length });
        }
        if (path === writePath && request.method === "POST") {
          const sender = linked ? request.headers.get("x-owner-proxy-judge-session") : judge;
          const raw = await request.text();
          const body = JSON.parse(raw) as Record<string, unknown>;
          const key = request.headers.get("idempotency-key") ?? "";
          keyedRequests.push({ key, body: raw });
          const headers = { "Idempotency-Key": key };
          if (
            !sender ||
            request.headers.get("x-owner-proxy-judge-session") !== sender ||
            JSON.stringify(body.actor) !== JSON.stringify({ kind: "session", id: sender }) ||
            (approval
              ? body.ask_id !== ask ||
                body.state !== "approved" ||
                body.expected_waiting_on_person !== owner ||
                JSON.stringify(body.documents) !== JSON.stringify(documents)
              : body.expected_edited_at !== null)
          )
            return new Response("", { status: 400 });
          if (
            scenario === "moved" ||
            (scenario === "handoff" && body.expected_waiting_on_person === owner)
          )
            return Response.json(
              { code: refusal, error: "the ask moved" },
              { status: 409, headers }
            );
          if (inFlight && keyedRequests.length === 1) {
            return Response.json(
              { code: "KEY_IN_FLIGHT", error: "the key is still in flight" },
              { status: 409, headers }
            );
          }
          answer = {
            user: owner,
            at,
            selected: approval ? ["Approve"] : body.selected,
            text: approval ? body.reason : body.text,
            act: {
              session: sender,
              ...(scenario === "source-token-omitted"
                ? {}
                : {
                    token_id:
                      scenario === "identity-token-mismatch" || committedUnattributed
                        ? "other-native-token"
                        : token,
                  }),
            },
          };
          if (committed) {
            return Response.json(
              { code: "KEY_COMMITTED", error: "the write under the key committed" },
              { status: 409, headers }
            );
          }
          return Response.json(
            {
              ...(approval
                ? { ask_id: ask, artifact_id: documents[0]?.artifact_id, state: "approved" }
                : { id: ask, answer }),
              write_recipients: { event_ids: [910, 911] },
            },
            { headers, status: approval ? 201 : 200 }
          );
        }
        if (path === "/api/v2/events/910" || path === "/api/v2/events/911") {
          if (missingRoute) return Response.json({ code: "NO_ROUTE" }, { status: 404 });
          if (
            url.searchParams.get("assignee") !== "me" ||
            url.searchParams.get("kind") !== (approval ? "approval" : "ask") ||
            url.searchParams.get("project") !== "DEMO"
          )
            return new Response("", { status: 400 });
          const eventId = Number(path.split("/").at(-1));
          const written = answer?.act as { session: string; token_id: string } | undefined;
          const act = {
            session: eventId === 911 ? written?.session : "competing-judge",
            token_id:
              scenario === "event-token-mismatch" ? "other-native-token" : written?.token_id,
          };
          return Response.json({
            id: eventId,
            type: "ask.answered",
            project: "DEMO",
            actor: { kind: "user", id: owner, act },
            payload: { id: ask, answer: { ...answer, act } },
          });
        }
        for (const doc of approval ? documents : []) {
          const documentPath = `/api/v1/artifacts/${doc.artifact_id}`;
          if (path === documentPath)
            return Response.json({ id: doc.artifact_id, versions: [{ number: doc.version }] });
          if (path === `${documentPath}/reviews`)
            return Response.json(
              answer
                ? [
                    {
                      ask_id: ask,
                      version: doc.version,
                      state: "approved",
                      reason: answer.text,
                      actor: { kind: "user", id: owner, act: answer.act },
                    },
                  ]
                : []
            );
        }
        if (path === askPath) {
          if (readBackUnavailable && keyedRequests.length > 0)
            return new Response("Fixture upstream unavailable", { status: 503 });
          if (retireBeforeSending) {
            const retire = retireBeforeSending;
            retireBeforeSending = undefined;
            await retire();
          }
          return Response.json({
            ask: {
              id: ask,
              issue_key: "DEMO-1",
              kind: approval ? "approval" : "question",
              question: linked ? `Can you approve the deployment ${deploymentLink}?` : "Proceed?",
              created_at: at,
              edited_at: null,
              state: answer ? "answered" : "open",
              waiting_on_person: owner,
              options: [{ label: "Proceed" }],
              ...(approval && { approval: { documents } }),
              answer,
            },
            answers: answer ? [answer] : [],
          });
        }
        return new Response("", { status: 404 });
      },
    });
    const cleanup = async () => {
      if (closing) return;
      closing = true;
      server.stop(true);
      await worker?.terminate();
      await rm(dir, { recursive: true, force: true });
    };
    onTestFinished(cleanup);
    try {
      const config = join(dir, "proxy.yaml");
      const ledgerPath = join(dir, "ledger.md");
      const noticePath = join(dir, "owner-notice");
      const privateReportPath = join(dir, "legion", "owner-proxy", "reports.jsonl");
      const attestation = join(dir, "isolated-dispatch-origin");
      if (staged) {
        await Bun.write(attestation, server.url.origin);
        await chmod(attestation, 0o600);
      }
      const releaseLog = join(dir, "write-release");
      const inheritanceLog = join(dir, "child-inheritance");
      const observe = (label: string) =>
        `inherited=no\n[ "\${OWNER_PROXY_ACT_CREDENTIAL-}" != '${bearer}' ] || inherited=yes\nprintf '%s %s\\n' "${label}" "$inherited" >> "$ACT_INHERITANCE_LOG"\n`;
      const ledger = openLedger(ledgerPath);
      const fixture = join(dir, "agent-secrets");
      const dispatchFixture = join(dir, "dispatch");
      await Promise.all([
        Bun.write(
          fixture,
          `#!/bin/sh
if [ "$1" = --fixture-inheritance-control ]; then
  ${observe("control")}  exit 0
fi
if [ "$1" = FIXTURE_READ=DISPATCH_TOKEN ]; then
  ${observe("read")}  while [ "$#" -gt 0 ] && [ "$1" != -- ]; do shift; done
  [ "$#" -gt 0 ] || exit 6
  shift
  exec "$@"
fi
[ "$1" = --grant ] && [ "$2" = live-grant-from-start ] || exit 4
[ "$3" = FIXTURE_WRITE=OWNER_PROXY_ACT_CREDENTIAL ] || exit 5
${observe("write")}printf '%s\\n' "$2" >> "$ACT_RELEASE_LOG"
[ "$ACT_SCENARIO" != lost ] || exit 78
shift 3
[ "$1" = --reason ] && [ "$3" = -- ] || exit 6
shift 3
export OWNER_PROXY_ACT_CREDENTIAL=${bearer}
exec "$@"
`
        ),
        Bun.write(
          dispatchFixture,
          `#!/bin/bash
[ "$1" = api ] || exit 4
${observe("dispatch")}while [ "$#" -gt 0 ] && [ "$1" != --path ]; do shift; done
[ "$#" -eq 2 ] || exit 7
port="\${DISPATCH_URL#http://127.0.0.1:}"
[[ "$port" =~ ^[0-9]+$ ]] || exit 7
exec 3<>"/dev/tcp/127.0.0.1/$port" || exit 7
printf 'GET %s HTTP/1.0\\r\\nHost: 127.0.0.1\\r\\nAuthorization: Bearer %s\\r\\nConnection: close\\r\\n\\r\\n' "$2" '${bearer}' >&3
IFS=$' \\r' read -r version status description <&3
[[ "$status" == 200 ]] || exit 22
while IFS= read -r header <&3 && [[ "$header" != $'\\r' ]]; do :; done
IFS= read -r -d '' body <&3
printf '%s' "$body"
`
        ),
      ]);
      await Promise.all([chmod(fixture, 0o700), chmod(dispatchFixture, 0o700)]);
      const observed = Bun.spawnSync([fixture, "--fixture-inheritance-control"], {
        env: {
          ...process.env,
          OWNER_PROXY_ACT_CREDENTIAL: bearer,
          ACT_INHERITANCE_LOG: inheritanceLog,
        },
      });
      expect(observed.exitCode).toBe(0);
      expect(await Bun.file(inheritanceLog).text()).toBe("control yes\n");
      await Bun.write(inheritanceLog, "");
      const projectKinds =
        scenario === "accepted-project"
          ? "projects: { DEMO: { kinds: { questions: decide } } }\n"
          : "";
      await Bun.write(
        config,
        `owner:\n  email: ${owner}\n  github: owner\nledger: ${ledgerPath}\nreport_to: file:${noticePath}\nmodel: example\nkinds:\n  approvals: ${approval ? "decide" : "off"}\n  questions: ${approval ? "off" : "decide"}\n  code_owner_reviews: off\n  deployments: off\ncredentials:\n  dispatch: { read: FIXTURE_READ, write: FIXTURE_WRITE }\nsample: 0\n${projectKinds}`
      );
      const row = (entry: Record<string, unknown>) =>
        newEntry({ session: judge, actor: judge, ...entry });
      const rowsToSeed: ProxyEntry[] = [];
      const seed = {
        ...ledger,
        async append(entry: ProxyEntry) {
          rowsToSeed.push(entry);
          return entry;
        },
      };
      const principle = row({
        type: "principle_line",
        kind: "proxy",
        project: "DEMO",
        line: "Retain a staged backup before recording a fixture answer.",
        answer_links: ["dispatch://DEMO-1/ask/fixture"],
      });
      rowsToSeed.push(principle);
      const loaded = loadConfig(config);
      const scopes = scenario === "accepted-project" ? [undefined, "DEMO"] : [undefined];
      await appendDecideMeasurements(seed, loaded, kind, judge, scopes);
      const start = row({
        type: "start",
        kind: "proxy",
        state: "active",
        at: new Date(Date.parse(loaded.changed_at) - 100).toISOString(),
      });
      rowsToSeed.push(
        start,
        row({
          type: "grant_status",
          kind: "proxy",
          start_id: start.id,
          config_at: loaded.changed_at,
          write_holds: {},
          write_grants: { FIXTURE_WRITE: "live-grant-from-start" },
          write_grant_expiries: { FIXTURE_WRITE: null },
        })
      );
      const { revision: instructionsRevision } = await readJudgeInstructions(
        loaded,
        "DEMO",
        rowsToSeed
      );
      if (scenario === "retired-instructions") {
        retireBeforeSending = () =>
          ledger.append(
            row({
              type: "principle_retired",
              kind: "proxy",
              project: "DEMO",
              principle_id: principle.id,
              reason: "owner_rejected",
            })
          );
      }
      const source = {
        kind,
        item: `dispatch://DEMO-1/ask/${ask}`,
        project: "DEMO",
        revision: approval ? { documents } : null,
      };
      const draw = row({
        ...source,
        type: "sample_draw",
        mode: "decide",
        rate: 0,
        sampled: false,
      });
      const verdict = row({
        ...source,
        type: "verdict",
        state: "final",
        mode: "decide",
        arrived: at,
        instructions_revision: instructionsRevision,
        judge_session: judge,
        sample: false,
        verdict: "act",
        action: approval ? "approve" : "answer",
        ...(!approval && { selected: ["Proceed"] }),
        act_text: "Proceed with the recorded plan.",
        evidence: [{ link: "dispatch://DEMO-1", quote: "Ready" }],
      });
      rowsToSeed.push(draw, verdict);
      const markdown = rowsToSeed.reduce(
        (text, entry) =>
          insertInDay(
            text,
            (entry.arrived ?? entry.at).slice(0, 10),
            entrySection(entry),
            renderEntry(entry)
          ),
        ""
      );
      await Bun.write(ledgerPath, markdown);
      const env = {
        ...process.env,
        PATH: `${dir}:${process.env.PATH}`,
        XDG_STATE_HOME: dir,
        OMP_SESSION_ID: judge,
        DISPATCH_URL: server.url.origin,
        DISPATCH_TOKEN_BROKER: "0",
        OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION: staged ? attestation : undefined,
        ACT_SCENARIO: scenario,
        ACT_RELEASE_LOG: releaseLog,
        ACT_INHERITANCE_LOG: inheritanceLog,
        ...(missingRoute && { OWNER_PROXY_SHADOW_DISPATCH_ORIGIN: server.url.origin }),
        OWNER_PROXY_ACT_CREDENTIAL: "ambient-credential-control",
      };
      const executor = new Worker(bundledCliWorker, { env, execArgv: [] });
      worker = executor;
      let workerError: Error | undefined;
      let rejectCommand: ((error: Error) => void) | undefined;
      executor.on("error", (error: Error) => {
        if (closing) return;
        workerError = error;
        rejectCommand?.(error);
      });
      executor.on("exit", (code) => {
        if (closing) return;
        workerError ??= new Error(`Act command worker exited with ${code}`);
        rejectCommand?.(workerError);
      });
      const runCLI = async (argv: string[], session = judge) => {
        if (workerError) throw workerError;
        const { promise, resolve, reject } = Promise.withResolvers<CommandReply>();
        rejectCommand = reject;
        executor.once("message", resolve);
        try {
          executor.postMessage({ argv, session });
          return await promise;
        } finally {
          executor.off("message", resolve);
          rejectCommand = undefined;
        }
      };
      const runAs = (session: string, entry: string, ...args: string[]) =>
        runCLI(["act", "--config", config, "--entry", entry, ...args], session);
      const run = (entry = verdict.id, ...args: string[]) => runAs(judge, entry, ...args);
      const originalPath = join(dir, "original.md");
      let stagedContents: string | undefined;
      if (staged) {
        stagedContents = await Bun.file(ledgerPath).text();
        await Bun.write(originalPath, stagedContents);
        writeLedgerLocation(config, originalPath);
        for (const args of [[], ["--recover"]]) {
          const [refused, result] = await run(verdict.id, ...args);
          expect(calls).toEqual([]);
          expect(refused).toBe(1);
          expect(result.error).toContain("owner-proxy switch-ledger");
          expect(await Bun.file(ledgerPath).text()).toBe(stagedContents);
        }
        const [switched, receipt] = await runCLI(["switch-ledger", "--config", config]);
        expect(switched, JSON.stringify(receipt)).toBe(0);
        expect(readLedgerLocation(config)).toBe(ledgerPath);
      }
      const [exit, result] = await run();
      expect(exit, JSON.stringify({ result, calls })).toBe(0);
      expect(result.status).toBe(
        accepted
          ? "confirmed"
          : unknown || committedUnattributed
            ? "unknown"
            : inFlight || committedReadFault
              ? "pending"
              : "cancelled"
      );
      if (stagedContents !== undefined)
        expect(await Bun.file(originalPath).text()).toBe(stagedContents);
      const rows = await ledger.readDays();
      const act = rows.filter(
        (record) =>
          record.item === verdict.item && record.id !== verdict.id && record.id !== draw.id
      );
      expect(act.map((record) => record.type)).toEqual(
        accepted
          ? ["intent", "sending", "sent", "confirmed"]
          : inFlight || committedReadFault
            ? ["intent", "sending", "sent"]
            : unknown || committedUnattributed
              ? ["intent", "sending", "sent", "unknown"]
              : refusal
                ? ["intent", "sending", "cancelled"]
                : ["intent", "cancelled"]
      );
      for (const record of act.filter(({ type }) =>
        ["sending", "sent", "confirmed"].includes(type)
      )) {
        expect(record).toMatchObject({
          judge_session: judge,
          mode_scope: scenario === "accepted-project" ? "project" : "owner",
        });
        expect(record.token_id).toBe(token);
      }
      if (keyedRequests.length) {
        expect(keyedRequests[0]?.key).toMatch(/^owner-proxy:[0-9a-f]{64}$/);
        expect(act.find(({ type }) => type === "sending")?.dispatch_write).toEqual({
          path: writePath,
          ...keyedRequests[0],
        });
      }
      const routeCatalogue = ["GET /api/v1", "GET /api/v2"];
      const documentReads = approval
        ? documents.map(({ artifact_id }) => `GET /api/v1/artifacts/${artifact_id}`)
        : [];
      const releasedReads = [
        "GET /auth/whoami",
        ...routeCatalogue,
        `GET ${askPath}`,
        ...documentReads,
      ];
      if (accepted) {
        expect(act.at(-1)).toMatchObject({
          source_id: "911",
          source_id_kind: "event",
          source_event_id: 911,
          acted_at: at,
          read_back: { answer },
        });
        expect(calls).toEqual([
          ...routeCatalogue,
          ...releasedReads,
          `POST ${writePath}`,
          `GET ${askPath}`,
          ...(committed ? ["GET /api/v1/events/log"] : ["GET /api/v2/events/910"]),
          "GET /api/v2/events/911",
          ...documentReads.flatMap((read) => [`${read}/reviews`, read]),
        ]);
        expect(await Bun.file(releaseLog).text()).toBe("live-grant-from-start\n");
      } else if (inFlight) {
        const pending = act.at(-1);
        if (!pending) throw new Error("Missing the in-flight checkpoint");
        expect(pending.dispatch_key_outcome).toBe("in_flight");
        expect(keyedRequests).toHaveLength(1);
        const beforeRecovery = calls.length;
        const [recoveryExit, receipt] = await runAs(recoveryJudge, pending.id, "--recover");
        expect(recoveryExit, JSON.stringify(receipt)).toBe(0);
        expect(receipt.status).toBe("confirmed");
        expect(keyedRequests).toEqual([keyedRequests[0], keyedRequests[0]]);
        expect(calls.slice(beforeRecovery)).toEqual([
          "GET /auth/whoami",
          `GET ${askPath}`,
          `POST ${writePath}`,
          `GET ${askPath}`,
          "GET /api/v2/events/910",
          "GET /api/v2/events/911",
          ...documentReads.flatMap((read) => [`${read}/reviews`, read]),
        ]);
        const confirmed = (await ledger.readDays()).find(({ id }) => id === receipt.entry);
        expect(confirmed).toMatchObject({
          source_id: "911",
          judge_session: judge,
          token_id: token,
        });
        if (approval)
          expect(confirmed?.read_back).toMatchObject({
            reviews: documents.map(({ version }) =>
              expect.objectContaining({ version, state: "approved" })
            ),
          });
      } else if (committedReadFault) {
        const [intent, , pending] = act;
        if (!intent || !pending) throw new Error("Missing the committed act");
        expect(pending).toMatchObject({
          type: "sent",
          dispatch_key_outcome: "committed_no_receipt",
        });
        expect(await Bun.file(privateReportPath).exists()).toBe(false);
        if (expiredReadBack) {
          const file = await Bun.file(ledgerPath).text();
          const original = renderEntry(intent);
          expect(file).toContain(original);
          const expired = {
            ...intent,
            at: new Date(Date.now() - 25 * 60 * 60 * 1000).toISOString(),
          };
          await Bun.write(ledgerPath, file.replace(original, renderEntry(expired)));
        } else {
          readBackUnavailable = false;
        }
        const [recoveryExit, outcome] = await run(pending.id, "--recover");
        expect(recoveryExit).toBe(0);
        expect(outcome.status).toBe(expiredReadBack ? "unknown" : "confirmed");
        expect(keyedRequests).toHaveLength(1);
        const after = await ledger.readDays();
        const terminal = after.find(({ id }) => id === outcome.entry);
        if (expiredReadBack) {
          expect(terminal).toMatchObject({ type: "unknown", state: "committed_unattributed" });
          expect(
            after.filter(({ failure_type }) => failure_type === "dispatch_committed_unattributed")
          ).toEqual([expect.objectContaining({ failure_key: keyedRequests[0]?.key })]);
          const beforeRecovery = calls.slice();
          expect((await run(terminal?.id, "--recover"))[0]).toBe(0);
          expect(calls).toEqual(beforeRecovery);
        } else {
          expect(terminal).toMatchObject({ type: "confirmed", source_event_id: 911 });
          expect(
            after.some(({ failure_type }) => failure_type === "dispatch_committed_unattributed")
          ).toBe(false);
        }
      } else if (committedUnattributed) {
        const terminal = act.at(-1);
        if (!terminal) throw new Error("Missing the committed checkpoint");
        expect(terminal).toMatchObject({ type: "unknown", state: "committed_unattributed" });
        const beforeRecovery = calls.slice();
        const [recoveryExit] = await runAs(recoveryJudge, terminal.id, "--recover");
        expect(recoveryExit).toBe(0);
        expect(calls).toEqual(beforeRecovery);
        expect(keyedRequests).toHaveLength(1);
        expect(
          (await ledger.readDays()).filter(
            (entry) => entry.failure_type === "dispatch_committed_unattributed"
          )
        ).toEqual([expect.objectContaining({ failure_key: keyedRequests[0]?.key })]);
        expect(await Bun.file(privateReportPath).text()).toContain(
          "dispatch_committed_unattributed"
        );
      } else if (unknown) {
        expect(calls.filter((call) => call === `POST ${askPath}/answer`)).toHaveLength(1);
        expect(act.some((entry) => entry.type === "confirmed")).toBe(false);
        expect(await Bun.file(privateReportPath).text()).toContain(`dispatch://DEMO-1/ask/${ask}`);
      } else if (refusal) {
        expect(act.at(-1)).toMatchObject({ reason: refusal, state: "retry" });
        expect(answer).toBeNull();
        expect(calls).toEqual([...routeCatalogue, ...releasedReads, `POST ${askPath}/answer`]);
      } else if (noIdentityToken) {
        expect(keyedRequests).toEqual([]);
        expect(calls).toEqual([...routeCatalogue, "GET /auth/whoami"]);
        expect(answer).toBeNull();
        expect(act.at(-1)).toMatchObject({ state: "retry", mode: "decide" });
      } else if (scenario === "pre-send") {
        expect(calls).toEqual([...routeCatalogue, "GET /auth/whoami"]);
        expect(answer).toBeNull();
        expect(act.at(-1)).toMatchObject({ state: "retry", mode: "decide" });
      } else if (missingRoute) {
        expect(await Bun.file(releaseLog).exists()).toBe(false);
        expect(calls).toEqual(routeCatalogue);
        expect(answer).toBeNull();
        expect(act.at(-1)).toMatchObject({ act_failure: "pre_send_failure", state: "retry" });
        const notice = await Bun.file(privateReportPath).text();
        expect(notice).toContain(server.url.origin);
        expect(notice).toContain("GET /api/v2/events/{id}");
        expect(notice).toContain(`dispatch://DEMO-1/ask/${ask}`);
        const legacy = await fetch(`${server.url.origin}/api/v1/events/log?view=ids&after=0`, {
          headers: { Authorization: `Bearer ${bearer}` },
        });
        expect(legacy.status).toBe(200);
        expect(await legacy.json()).toEqual([
          { id: 910, project: "DEMO", kind: "question", type: "ask.opened" },
        ]);
      } else if (scenario === "retired-instructions") {
        expect(calls).toEqual([...routeCatalogue, ...releasedReads]);
        expect(answer).toBeNull();
        expect(
          rows.some(
            ({ type, principle_id }) =>
              type === "principle_retired" && principle_id === principle.id
          )
        ).toBe(true);
        expect(act.at(-1)).toMatchObject({ state: "retry" });
        const inheritance = (await Bun.file(inheritanceLog).text()).trim().split("\n");
        expect([...new Set(inheritance)].sort()).toEqual(["dispatch no", "read no", "write no"]);
      } else if (linked) {
        expect(calls).toEqual([...routeCatalogue, ...releasedReads]);
        expect(answer).toBeNull();
        const receipt = await ledger.append(
          row({
            type: "confirmed",
            kind: "deployments",
            state: "confirmed",
            mode: "decide",
            item: deploymentLink,
            link: deploymentLink,
            project: "DEMO",
            revision: { run_id: 841, run_attempt: 1, environment_id: 12 },
            judge_session: judge,
            token_id: "deployment-source-token",
            source_id: "841/12:Owner proxy act fixture (judge fixture).",
            act_text: "Approved the judged deployment.",
            action: "approve",
            read_back: {
              run: { id: 841 },
              environment: { id: 12, name: "production" },
              review: {
                state: "approved",
                user: { login: "owner" },
                environments: [{ id: 12, name: "production" }],
              },
            },
          })
        );
        expect((await run(receipt.id, "--recover"))[0]).toBe(0);
        expect(calls.filter((call) => call === `POST ${askPath}/answer`)).toHaveLength(0);
        const [recoveryExit, recovery] = await runAs(recoveryJudge, receipt.id, "--recover");
        expect(recoveryExit, JSON.stringify({ recovery, calls })).toBe(0);
        expect(recovery.linked_question?.status).toBe("confirmed");
        const posted = answer as { text?: string; act?: { session?: string } } | null;
        const postedText = posted?.text ?? "";
        expect(postedText).toContain(deploymentLink);
        expect(posted?.act?.session).toBe(recoveryJudge);
        expect(calls.filter((call) => call === `POST ${askPath}/answer`)).toHaveLength(1);
        expect((await run(receipt.id, "--recover"))[0]).toBe(0);
        expect(calls.filter((call) => call === `POST ${askPath}/answer`)).toHaveLength(1);
        expect(postedText).toMatch(/\bGitHub did not identify\b[^.!?\n]*\battempt\b/i);
        expect(postedText).not.toMatch(/\battempt\s+\d+\b/i);
      } else {
        expect(act.at(-1)).toMatchObject({
          mode: "shadow",
        });
        expect(calls).toEqual(routeCatalogue);
      }
      const callCount = calls.length;
      const [second, replay] = await run();
      expect(second).toBe(0);
      expect(replay.status).toBe("replaced");
      expect(calls).toHaveLength(callCount);
      const reported =
        scenario === "pre-send" ||
        noIdentityToken ||
        unknown ||
        committedUnattributed ||
        expiredReadBack ||
        missingRoute ||
        scenario === "retired-instructions";
      const journal = Bun.file(privateReportPath);
      expect(await journal.exists()).toBe(reported);
      if (reported) {
        const queued = (await journal.text())
          .split("\n")
          .filter(Boolean)
          .map((line) => JSON.parse(line))
          .filter((entry) => entry.failure?.item === verdict.item);
        const type =
          unknown || committedUnattributed || expiredReadBack
            ? "unknown_write"
            : "pre_send_failure";
        const terminal = (await ledger.readDays()).findLast(
          ({ item, type: phase }) =>
            item === verdict.item && phase === (type === "unknown_write" ? "unknown" : "cancelled")
        );
        expect(terminal).toBeDefined();
        expect(queued).toEqual([
          expect.objectContaining({
            destination: `file:${noticePath}`,
            delivery_key: expect.any(String),
            failure: expect.objectContaining({ key: `${type}:${terminal?.id}`, type }),
          }),
        ]);
      }
      expect(await Bun.file(noticePath).exists()).toBe(false);
      expect(await Bun.file(ledgerPath).text()).not.toContain(bearer);
      completed = true;
    } finally {
      await cleanup();
    }
  };
  test(`Dispatch act through the CLI: ${scenario}`, runScenario);
}
