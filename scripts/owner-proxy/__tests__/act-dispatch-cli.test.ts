import { expect, test } from "bun:test";
import { chmod, mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry, renderEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { readJudgeInstructions } from "../../../skills/owner-proxy/scripts/lib/judge-instructions.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import {
  readLedgerLocation,
  writeLedgerLocation,
} from "../../../skills/owner-proxy/scripts/lib/lifecycle-location.ts";
import { appendDecideMeasurements } from "./fixtures/decide-measurements.ts";

const command = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url)
  .pathname;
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
  const timeout = scenario === "deployment-link" ? 150_000 : 75_000;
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
    const dir = await mkdtemp(join(tmpdir(), "owner-proxy-test-secrets-"));
    const commentsPath = "/api/v1/issues/DEMO-1/comments";
    const noticeAuthor = { kind: "session", id: judge, owner, proven: true };
    const comments: { id: string; body: string; author: typeof noticeAuthor }[] = [];
    const calls: string[] = [];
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
        if (path === "/api/v1/whoami") {
          return Response.json({ kind: "agent", session: noticeAuthor.id, owner });
        }
        if (path === commentsPath) {
          if (request.method === "GET") return Response.json(comments);
          const input = await request.json();
          expect(input.actor).toEqual({ kind: "session", id: noticeAuthor.id });
          const comment = {
            id: crypto.randomUUID(),
            body: input.body,
            author: noticeAuthor,
            edited_at: null,
          };
          comments.push(comment);
          return Response.json(
            { ...comment, issue_key: "DEMO-1", people: [owner] },
            {
              status: 201,
              headers: { "Idempotency-Key": request.headers.get("idempotency-key") ?? "" },
            }
          );
        }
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
            return Response.json({ code: refusal }, { status: 409, headers });
          if (inFlight && keyedRequests.length === 1)
            return Response.json({ code: "KEY_IN_FLIGHT" }, { status: 409, headers });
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
          if (committed) return Response.json({ code: "KEY_COMMITTED" }, { status: 409, headers });
          return Response.json(
            { id: ask, answer, write_recipients: { event_ids: [910, 911] } },
            { headers }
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
    try {
      const config = join(dir, "proxy.yaml");
      const ledgerPath = join(dir, "ledger.md");
      const noticePath = join(dir, "owner-notice");
      const privateReportPath = join(dir, "legion", "owner-proxy", "reports.jsonl");
      const attested =
        scenario === "pre-send" ||
        scenario === "retired-instructions" ||
        committedUnattributed ||
        expiredReadBack;
      const attestation = join(dir, "isolated-dispatch-origin");
      if (attested || staged) {
        await Bun.write(attestation, server.url.origin);
        await chmod(attestation, 0o600);
      }
      const releaseLog = join(dir, "write-release");
      const inheritanceLog = join(dir, "child-inheritance");
      const observe = (label: string) =>
        `inherited=no\n[ "\${OWNER_PROXY_ACT_CREDENTIAL-}" != '${bearer}' ] || inherited=yes\nprintf '%s %s\\n' "${label}" "$inherited" >> "$ACT_INHERITANCE_LOG"\n`;
      const flock = Bun.which("flock");
      if (!flock) throw new Error("The fixture needs flock");
      const flockFixture = join(dir, "flock");
      await Bun.write(
        flockFixture,
        `#!/bin/sh\ncase "$*" in\n  *.ledger-location.lock*) label=location;;\n  '--exclusive --wait 5 0') label=report;;\n  *) label=ledger;;\nesac\n${observe("$label")}exec "${flock}" "$@"\n`
      );
      await chmod(flockFixture, 0o700);
      const observed = Bun.spawnSync([flockFixture, "--version"], {
        env: {
          ...process.env,
          OWNER_PROXY_ACT_CREDENTIAL: bearer,
          ACT_INHERITANCE_LOG: inheritanceLog,
        },
      });
      expect(observed.exitCode).toBe(0);
      expect(await Bun.file(inheritanceLog).text()).toBe("ledger yes\n");
      await Bun.write(inheritanceLog, "");
      const ledger = openLedger(ledgerPath);
      const fixture = join(dir, "agent-secrets");
      await Bun.write(
        fixture,
        `#!/bin/sh\n[ "$1" = --grant ] && [ "$2" = live-grant-from-start ] || exit 4\n[ "$3" = FIXTURE_WRITE=OWNER_PROXY_ACT_CREDENTIAL ] || exit 5\nprintf '%s\\n' "$2" >> "$ACT_RELEASE_LOG"\n[ "$ACT_SCENARIO" != lost ] || exit 78\nshift 3\n[ "$1" = --reason ] && [ "$3" = -- ] || exit 6\nshift 3\nexec env OWNER_PROXY_ACT_CREDENTIAL=${bearer} "$@"\n`
      );
      await chmod(fixture, 0o700);
      const dispatchFixture = join(dir, "dispatch");
      await Bun.write(
        dispatchFixture,
        `#!/bin/sh
[ "$1" = api ] || exit 4
shift
if [ "$1" = --path ] && [ "$3" = --method ] && [ "$4" = POST ]; then
  [ "$2" = '${commentsPath}' ] && [ "$5" = --idempotency-key ] && [ "$7" = --keyed-outcome ] || exit 7
  ${observe("notice")}  receipt=$(tee "$ACT_NOTICE" | curl -fsS -H 'Authorization: Bearer ${bearer}' -H 'Content-Type: application/json' -H "Idempotency-Key: $6" --data-binary @- "$DISPATCH_URL$2") || exit $?
  printf '%s\\n' "$receipt" | jq '{status: "created", receipt: .}'
  exit $?
fi
while [ "$#" -gt 0 ] && [ "$1" != --path ]; do shift; done
shift
exec curl -fsS -H 'Authorization: Bearer ${bearer}' "$DISPATCH_URL$1"
`
      );
      await chmod(dispatchFixture, 0o700);
      const envoyFixture = join(dir, "envoy");
      await Bun.write(envoyFixture, '#!/bin/sh\n[ "$1" = send ] || exit 7\ncat >/dev/null\n');
      await chmod(envoyFixture, 0o700);
      const brokerReadFixture = await Bun.file(fixture).text();
      await Bun.write(
        fixture,
        brokerReadFixture.replace(
          '[ "$1" = --grant ]',
          'if [ "$1" = FIXTURE_READ=DISPATCH_TOKEN ]; then\n  while [ "$1" != -- ]; do shift; done\n  shift\n  exec "$@"\nfi\n[ "$1" = --grant ]'
        )
      );
      const projectKinds =
        scenario === "accepted-project"
          ? "projects: { DEMO: { kinds: { questions: decide } } }\n"
          : "";
      await Bun.write(
        config,
        `owner:\n  email: ${owner}\n  github: owner\nledger: ${ledgerPath}\nreport_to: dispatch://DEMO-1\nmodel: example\nkinds:\n  approvals: ${approval ? "decide" : "off"}\n  questions: ${approval ? "off" : "decide"}\n  code_owner_reviews: off\n  deployments: off\ncredentials:\n  dispatch: { read: FIXTURE_READ, write: FIXTURE_WRITE }\nsample: 0\n${projectKinds}`
      );
      const row = (entry: Record<string, unknown>) =>
        newEntry({ session: judge, actor: judge, ...entry });
      const principle = await ledger.append(
        row({
          type: "principle_line",
          kind: "proxy",
          project: "DEMO",
          line: "Retain a staged backup before recording a fixture answer.",
          answer_links: ["dispatch://DEMO-1/ask/fixture"],
        })
      );
      const loaded = loadConfig(config);
      const scopes = scenario === "accepted-project" ? [undefined, "DEMO"] : [undefined];
      await appendDecideMeasurements(ledger, loaded, kind, judge, scopes);
      const start = await ledger.append(row({ type: "start", kind: "proxy", state: "active" }));
      await ledger.append(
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
        await ledger.readDays()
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
      const verdict = await ledger.append(
        row({
          type: "verdict",
          kind,
          state: "final",
          mode: "decide",
          item: `dispatch://DEMO-1/ask/${ask}`,
          project: "DEMO",
          revision: approval ? { documents } : null,
          arrived: at,
          instructions_revision: instructionsRevision,
          judge_session: judge,
          sample: false,
          sample_draw: 0.25,
          verdict: "act",
          action: approval ? "approve" : "answer",
          ...(!approval && { selected: ["Proceed"] }),
          act_text: "Proceed with the recorded plan.",
          evidence: [{ link: "dispatch://DEMO-1", quote: "Ready" }],
        })
      );
      const env = {
        ...process.env,
        PATH: `${dir}:${process.env.PATH}`,
        XDG_STATE_HOME: dir,
        OMP_SESSION_ID: judge,
        DISPATCH_URL: server.url.origin,
        DISPATCH_TOKEN_BROKER: "0",
        OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION: attested ? attestation : undefined,
        ACT_SCENARIO: scenario,
        ACT_NOTICE: noticePath,
        ACT_RELEASE_LOG: releaseLog,
        ACT_INHERITANCE_LOG: inheritanceLog,
        ...(missingRoute && { OWNER_PROXY_SHADOW_DISPATCH_ORIGIN: server.url.origin }),
        OWNER_PROXY_ACT_CREDENTIAL: "ambient-credential-control",
      };
      const runAs = (session: string, entry: string, ...args: string[]) => {
        const child = Bun.spawn(
          [process.execPath, command, "act", "--config", config, "--entry", entry, ...args],
          { env: { ...env, OMP_SESSION_ID: session }, stdout: "pipe", stderr: "inherit" }
        );
        return Promise.all([child.exited, new Response(child.stdout).json()]);
      };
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
        const switcher = Bun.spawn(
          [process.execPath, command, "switch-ledger", "--config", config],
          {
            env: { ...env, OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION: attestation },
            stdout: "pipe",
            stderr: "inherit",
          }
        );
        const [switched, receipt] = await Promise.all([
          switcher.exited,
          new Response(switcher.stdout).json(),
        ]);
        expect(switched, JSON.stringify(receipt)).toBe(0);
        expect(readLedgerLocation(config)).toBe(ledgerPath);
      }
      const [exit, result] = await run();
      expect(exit).toBe(0);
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
      const act = rows.filter((record) => record.item === verdict.item && record.id !== verdict.id);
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
        const [recoveryExit, receipt] = await runAs(recoveryJudge, pending.id, "--recover");
        expect(recoveryExit, JSON.stringify(receipt)).toBe(0);
        expect(receipt.status).toBe("confirmed");
        expect(keyedRequests).toEqual([keyedRequests[0], keyedRequests[0]]);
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
        expect(comments).toHaveLength(0);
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
        expect(await Bun.file(noticePath).text()).toContain(`dispatch://DEMO-1/ask/${ask}`);
        const reports = rows.filter(
          (record) => record.type === "report" && record.failure_item === verdict.item
        );
        expect(reports.filter(({ owner_delivered }) => owner_delivered === true)).toEqual([
          expect.objectContaining({ owner_receipt: comments[0]?.id }),
        ]);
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
        expect(comments).toHaveLength(1);
        const inheritance = (await Bun.file(inheritanceLog).text()).trim().split("\n");
        expect([...new Set(inheritance)].sort()).toEqual([
          "ledger no",
          "location no",
          "notice no",
          "report no",
        ]);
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
      expect(await Bun.file(privateReportPath).exists()).toBe(reported);
      expect(await Bun.file(noticePath).exists()).toBe(attested);
      expect(comments).toHaveLength(attested ? 1 : 0);
      expect(await Bun.file(ledgerPath).text()).not.toContain(bearer);
    } finally {
      server.stop(true);
      await rm(dir, { recursive: true, force: true });
    }
  };
  test(`Dispatch act through the CLI: ${scenario}`, runScenario, timeout);
}
