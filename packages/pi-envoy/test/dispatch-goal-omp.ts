import { expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { existsSync, readFileSync } from "node:fs";
import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import { legacyAgentSubject } from "@legion/contracts";
import { deliverSubject } from "@legion/envoy-client/consumer-delivery";
import { type GoalDelivery, renderInbound } from "@legion/envoy-client/delivery";
import { ENVOY_PLUGIN_INTERFACE_KEY } from "@legion/pi-shared/interface";
import {
  type Cleanup,
  deliveryFor,
  type Interactive,
  messageStream,
  ompRoot,
  ownMessages,
  type Reply,
  type Request,
  relayFrameHeaders,
  sendRelayFrame,
  serveStandin,
  spawnInteractive,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled, timeLeft, until } from "@legion/test-fixtures/wait";
import { connect, headers, type NatsConnection } from "nats";

export const issue = "GOAL-32";
export const title = "Restore the test publisher";
const goalId = "goal-publisher";
const itemId = "item-publisher";
export const itemTitle = "Verify publisher acknowledgement";
const dispatchToken = fixtureSecret("dsp");
const plugin = join(import.meta.dir, "../extensions/envoy.ts");

const objective = {
  title,
  spec: { link: `dispatch://${issue}/spec`, version: 5 },
  plan_link: `dispatch://${issue}/artifact/plan-md`,
};

export const holder = (session_id: string) => ({ kind: "session", session_id });

interface Observation {
  readonly kind: string;
  readonly session: string;
  readonly status?: string;
  readonly id?: string;
}

type GoalReadFault = "missing-session" | "missing-items" | "unavailable" | "hang" | "hang-items";

interface GoalRead {
  readonly path: string;
  status?: number;
  found?: boolean;
}

export async function goalRig(binary: string, cleanup: Cleanup, nats?: string) {
  const root = await ompRoot(binary, "dispatch-goal", cleanup);
  let owner = "other-goal-holder";
  let goalOpen = true;
  let status = "open";
  let assignedItem: string | undefined;
  let removed: string | undefined;
  let extraItems = 0;
  let route: GoalReadFault | undefined;
  let connection: NatsConnection | undefined;
  let seq = 0;
  const provider: Request[] = [];
  const plansRead: string[] = [];
  const goalReads: GoalRead[] = [];
  const goalReadsAtRequest: GoalRead[][] = [];
  const localEnds: Record<string, unknown>[] = [];
  const observations: Observation[] = [];
  let seen = 0;
  let model: Reply | undefined;
  async function holdGoalRead(request: globalThis.Request): Promise<Response> {
    const released = Promise.withResolvers<void>();
    request.signal.addEventListener("abort", () => released.resolve(), { once: true });
    cleanup.push(async () => released.resolve());
    if (!request.signal.aborted) await released.promise;
    return new Response(null, { status: 503 });
  }
  const { base, requests } = serveStandin(cleanup, async (url, body, request) => {
    if (url.pathname === "/anthropic/v1/messages") {
      const turn = { path: url.pathname, body };
      provider.push(turn);
      goalReadsAtRequest.push(goalReads.map((read) => ({ ...read })));
      const planned = model;
      model = undefined;
      return new Response(
        messageStream(
          typeof planned === "function"
            ? planned(turn)
            : (planned ?? [{ type: "text", text: "Acknowledged." }]),
          `msg_${provider.length}`
        ),
        { headers: { "content-type": "text/event-stream" } }
      );
    }
    if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
    const goal = { goal_id: goalId, issue, holder: holder(owner), objective, ended_at: null };
    const goals = /^\/api\/v2\/sessions\/([^/]+)\/goals$/.exec(url.pathname);
    if (goals !== null) {
      const read: GoalRead = { path: url.pathname };
      goalReads.push(read);
      if (request.headers.get("authorization") !== `Bearer ${dispatchToken}`) {
        read.status = 403;
        return new Response(null, { status: 403 });
      }
      const session = decodeURIComponent(goals[1] ?? "");
      plansRead.push(session);
      if (route === "unavailable") {
        read.status = 503;
        return Response.json(
          { code: "UNAVAILABLE", error: "Dispatch is unavailable" },
          { status: 503 }
        );
      }
      if (route === "missing-session") {
        read.status = 404;
        return Response.json(
          { code: "NOT_FOUND", error: `no route for GET ${url.pathname}` },
          { status: 404 }
        );
      }
      if (route === "hang") return holdGoalRead(request);
      const relation = session === owner ? "holder" : "item_holder";
      read.status = 200;
      read.found = goalOpen && (session === owner || session === assignedItem);
      return Response.json({
        goals: read.found ? [{ goal, relation, item_ids: [itemId] }] : [],
      });
    }
    if (url.pathname === `/api/v2/issues/${issue}/items`) {
      const read: GoalRead = { path: url.pathname };
      goalReads.push(read);
      if (route === "hang-items") return holdGoalRead(request);
      if (route === "missing-items") {
        read.status = 503;
        return Response.json({ code: "NO_ROUTE", error: "Not deployed" }, { status: 503 });
      }
      read.status = 200;
      return Response.json({
        goal,
        items: [
          ...Array.from({ length: extraItems }, (_, i) => ({
            item_id: `extra-${i}`,
            block_id: `block-extra-${i}`,
            kind: "owner",
            title: `Review the supporting publisher evidence and record the independent result for candidate ${i}`,
            state: "open",
            holder_session: "other-item-holder",
          })),
          {
            item_id: itemId,
            issue,
            block_id: "b-publisher",
            kind: "owner",
            title: itemTitle,
            state: status,
            holder_session: assignedItem ?? "item-owner",
            removed_at: removed,
            waits_on: status === "waiting" ? { kind: "issue", ref: "WAIT-12" } : null,
            revision: 2,
          },
        ],
        closed: { done: 0, dropped: 0 },
      });
    }
    if (url.pathname === `/api/v2/goals/${goalId}/local-ends` && request.method === "POST") {
      if (
        request.headers.get("authorization") !== `Bearer ${dispatchToken}` ||
        body.session_id !== owner ||
        !goalOpen
      ) {
        return new Response(null, { status: 403 });
      }
      localEnds.push(body);
      return Response.json({ ...body, goal_id: goalId, recorded_at: new Date().toISOString() });
    }
    if (url.pathname === "/api/v1/asks/open") return new Response(null, { status: 503 });
    if (/^\/api\/v1\/agents\/[^/]+\/answers$/.test(url.pathname)) {
      return Response.json({
        session_id: url.pathname.split("/")[4],
        since: new Date().toISOString(),
        total: 0,
        items: [],
      });
    }
    return Response.json({
      session_id: body.session_id,
      machine_id: "goal-omp",
      dir: root.workspace,
      topics: [],
      ...deliveryFor(url.pathname, body, "goal-omp"),
    });
  });
  await writeStandinProfile(root.home, base, [
    "goal:",
    "  continuationModes: []",
    "compaction:",
    "  keepRecentTokens: 1",
    "  autoContinue: false",
  ]);
  const probe = join(root.root, "goal-probe.ts");
  const journal = join(root.root, "observations.jsonl");
  await writeFile(
    probe,
    `
import { appendFileSync } from 'node:fs';
export default function(pi) {
  function observe(kind, ctx, data = {}) {
    appendFileSync(${JSON.stringify(journal)}, JSON.stringify({kind, session: ctx.sessionManager.getSessionId(), ...data}) + '\\n');
  }
  pi.on('session_start', (_, ctx) => {
    if (process.env.GOAL_TEST_MANAGED === '1') pi.appendEntry('legion-managed-session', { session_id: ctx.sessionManager.getSessionId() });
    if (process.env.GOAL_TEST_ARCHITECT === '1') {
      const file = ctx.sessionManager.getSessionFile();
      if (!file) throw new Error('architect control has no transcript');
      globalThis[Symbol.for(${JSON.stringify(Symbol.keyFor(ENVOY_PLUGIN_INTERFACE_KEY))})].bootstrappedSession.file = file;
    }
    observe('start', ctx);
  });
  pi.on('goal_updated', (event, ctx) => observe('native', ctx, {status: event.goal?.status, id: event.goal?.id}));
  pi.on('mode_changed', (event, ctx) => observe('mode', ctx, {status: event.state.goal.status}));
  pi.on('agent_end', (_, ctx) => observe('end', ctx));
  pi.on('session_compact', (_, ctx) => observe('compact', ctx));
  pi.on('message_end', (event, ctx) => {
    if (event.message.customType === 'envoy-message') observe('card', ctx, {id: event.message.details?.goalWake});
  });
}
`
  );
  function trace(): readonly Observation[] {
    if (existsSync(journal)) {
      const rows = readFileSync(journal, "utf8").split("\n");
      for (; seen < rows.length - 1; seen++) observations.push(JSON.parse(rows[seen] ?? ""));
    }
    return observations;
  }
  const env = {
    ENVOY_URL: base,
    ENVOY_NATS_URL: nats ?? "",
    DISPATCH_URL: base,
    DISPATCH_TOKEN: dispatchToken,
    DISPATCH_STATE_DIR: join(root.root, "dispatch-state"),
  };
  if (nats !== undefined) {
    connection = await connect({ servers: nats });
    const opened = connection;
    cleanup.push(() => opened.close());
  }
  return {
    sessions: root.sessions,
    provider,
    plansRead,
    goalReadsAtRequest,
    localEnds,
    requests,
    trace,
    state(change: {
      owner?: string;
      open?: boolean;
      status?: string;
      assignedItem?: string;
      removed?: boolean;
      extraItems?: number;
      route?: GoalReadFault;
    }) {
      owner = change.owner ?? owner;
      goalOpen = change.open ?? goalOpen;
      status = change.status ?? status;
      assignedItem = change.assignedItem ?? assignedItem;
      if (change.removed) removed = new Date().toISOString();
      extraItems = change.extraItems ?? extraItems;
      if ("route" in change) route = change.route;
    },
    reply(reply: Reply) {
      model = reply;
    },
    request(index: number) {
      return until(`model request ${index}`, () => provider[index]);
    },
    registered(session: string, after = 0) {
      return until(`Envoy registration for ${session}`, () =>
        requests.find(
          ({ path, body }, index) =>
            index >= after && path === "/v1/interests/subscribe" && body.session_id === session
        )
      );
    },
    tui(args: string[], mode: "envoy" | "bare" | "managed" = "envoy") {
      return spawnInteractive(
        binary,
        {
          ...root,
          extensions: mode === "bare" ? [probe] : [probe, plugin],
          args,
          env: {
            ...env,
            ...(mode === "managed" ? { GOAL_TEST_MANAGED: "1", LEGION_ROLE: "implementer" } : {}),
          },
        },
        cleanup
      );
    },
    rpc(onFrame: (frame: object) => void, args: string[] = [], architect = false) {
      return spawnRpc(
        binary,
        {
          ...root,
          extensions: [probe, plugin],
          env: {
            ...env,
            ...(architect
              ? { GOAL_TEST_MANAGED: "1", GOAL_TEST_ARCHITECT: "1", LEGION_ROLE: "architect" }
              : {}),
          },
          args,
          onFrame,
        },
        cleanup
      );
    },
    async deliver(
      sessionID: string,
      type: GoalDelivery["type"],
      payload: Record<string, unknown>,
      token: string = randomUUID(),
      waitFor: "received" | "written" = "received"
    ) {
      if (connection === undefined) throw new Error("test has no NATS relay");
      const subject = legacyAgentSubject(sessionID);
      seq++;
      const at = new Date();
      const raw = JSON.stringify({
        event_id: `event-${token}`,
        dedupe_key: `frame-${token}`,
        source: "dispatch",
        source_event_id: String(seq),
        topic: subject,
        issued_at: at.getTime(),
        trace_id: token,
        payload_summary: `Fixture ${type}`,
        payload: JSON.stringify({
          id: seq,
          seq,
          actor: { kind: "user", id: "publisher-owner" },
          issue_key: issue,
          type,
          notify: true,
          created_at: at.toISOString(),
          payload: { goal_id: goalId, issue, at: at.toISOString(), ...payload },
        }),
      });
      expect(renderInbound(raw, sessionID, subject).goalDelivery?.type).toBe(type);
      const frame = {
        connection,
        newHeaders: headers,
        sessionID,
        subject,
        seq,
        payload: Buffer.from(raw),
      };
      if (waitFor === "received") {
        await sendRelayFrame(frame);
        return;
      }

      let delivered = 0;
      await until(`the session to settle the ${token} wake`, async () => {
        let refusal: string | undefined;
        try {
          const replies = await frame.connection.requestMany(
            deliverSubject(sessionID),
            frame.payload,
            {
              headers: relayFrameHeaders({ ...frame, delivered: ++delivered }),
              maxWait: Math.max(1, Math.floor(timeLeft())),
            }
          );
          for await (const reply of replies) {
            const word = new TextDecoder().decode(reply.data);
            if (word === "done") return true;
            if (word.startsWith("refused:")) refusal = word;
            if (word === "nak" && refusal === "refused:busy") return false;
            if (word === "nak") throw new Error(`wake ${token} refused: ${refusal ?? word}`);
          }
        } catch (error) {
          if (error instanceof Error && "code" in error && error.code === "503") return false;
          throw error;
        }
        throw new Error(`the terminal did not settle wake ${token}`);
      });
    },
    started(session: string) {
      return { holder: holder(session), objective };
    },
    wake(wake_id: string) {
      return { item_id: itemId, revision: 2, wake_id, reason: "check_repeat" };
    },
    async stop(terminal: Interactive) {
      await submit(terminal, "/quit");
      try {
        expect(await settled("interactive Oh My Pi exits", terminal.exited)).toBe(0);
      } catch (error) {
        throw new Error(`Oh My Pi did not quit:\n${terminal.screen()}`, { cause: error });
      }
    },
  };
}

export async function submit(terminal: Interactive, text: string): Promise<void> {
  terminal.write(text);
  await until(`the interactive editor to show ${text}`, () => terminal.screen().includes(text));
  terminal.write("\r");
}

export function contextIn(request: Request): string | undefined {
  const texts = ownMessages(request.body).flatMap((value) => {
    if (typeof value !== "object" || value === null || !("content" in value)) return [];
    if (typeof value.content === "string") return [value.content];
    if (!Array.isArray(value.content)) return [];
    return value.content.map((part: { text?: string }) => part.text ?? "");
  });
  const found = texts.filter((text) => text.startsWith("[Dispatch goal context]"));
  expect(found.length).toBeLessThanOrEqual(1);
  return found[0];
}

export function requestHasGoalTool(request: Request): boolean {
  return (
    Array.isArray(request.body.tools) && request.body.tools.some((tool) => tool?.name === "goal")
  );
}
