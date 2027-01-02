#!/usr/bin/env bun
import {
  DISPATCH_LIVE_VIEW_MESSAGE_SOURCE,
  DISPATCH_MESSAGE_SOURCE_HEADER,
} from "../../../packages/contracts/src/dispatch-api";
import { liveSocketURL, SCRIPT_WEB_BUILD } from "./live-socket";

const usage = `agent-roles-view.ts: a person in Dispatch's live view, as AGENT_ROLES_VIEW of agent-roles.sh

  agent-roles-view.ts rows SESSION        prints how many rows of the conversation the person sees
  agent-roles-view.ts say SESSION TEXT    the person writes TEXT to the agent
  agent-roles-view.ts stop SESSION        the person stops the agent's turn

It makes the calls of Dispatch's page /agents/SESSION/live at STAGING_RUN_DISPATCH_URL, as the person
STAGING_RUN_PERSON. It names the person in the header X-Dispatch-User, so it works only on a Dispatch that trusts
that header, as a copy's does. Exit 1: it could not, and it says why. Exit 2: the words are wrong.`;

const VIEW_WAIT_MS = 200_000;
const SUB = "view";

interface Frame {
  readonly kind?: string;
  readonly seq?: number;
  readonly message?: { readonly id?: string };
  readonly running?: boolean;
  readonly stoppable?: boolean;
  readonly turnId?: string;
}

interface Relayed {
  readonly type?: string;
  readonly sub?: string;
  readonly event?: string;
  readonly data?: Frame & { readonly frames?: readonly Frame[]; readonly responding?: boolean };
  readonly code?: string;
  readonly message?: string;
  readonly reason?: string;
}

const BunWebSocket = WebSocket as unknown as new (
  url: string,
  options: { readonly headers: Record<string, string> }
) => WebSocket;

function setting(name: string): string {
  const value = process.env[name];
  if (!value) throw new Error(`${name} is not set`);
  return value;
}

async function post(path: string, body: object, headers: Record<string, string> = {}) {
  const answer = await fetch(new URL(path, setting("STAGING_RUN_DISPATCH_URL")), {
    method: "POST",
    headers: {
      "X-Dispatch-User": setting("STAGING_RUN_PERSON"),
      "Content-Type": "application/json",
      "Idempotency-Key": crypto.randomUUID(),
      ...headers,
    },
    body: JSON.stringify(body),
    signal: AbortSignal.timeout(60_000),
  });
  const text = await answer.text();
  if (!answer.ok) throw new Error(`POST ${path} answered ${answer.status}: ${text}`);
  return text;
}

const turnOf = (frames: readonly Frame[]) =>
  frames
    .filter((frame) => frame.kind === "turn")
    .sort((one, other) => (one.seq ?? 0) - (other.seq ?? 0))
    .at(-1);

async function watch<Seen>(
  session: string,
  read: (frames: readonly Frame[]) => Seen | undefined,
  missing: string,
  act: (seen: Seen) => unknown
): Promise<void> {
  const url = liveSocketURL(setting("STAGING_RUN_DISPATCH_URL"), SCRIPT_WEB_BUILD);
  const headers = { "X-Dispatch-User": setting("STAGING_RUN_PERSON") };
  const socket = new BunWebSocket(url.href, { headers });
  const found = Promise.withResolvers<Seen>();
  let frames: Frame[] | undefined;
  let state = "no replay of the conversation came";
  const subscribe = () => {
    frames = undefined;
    const view = { kind: "agent", session_id: session };
    socket.send(JSON.stringify({ type: "subscribe", sub: SUB, view }));
  };
  socket.addEventListener("open", subscribe);
  socket.addEventListener("message", (event) => {
    const relayed: Relayed = JSON.parse(String(event.data));
    if (relayed.type === "error" && (relayed.sub === undefined || relayed.sub === SUB)) {
      found.reject(
        new Error(`Dispatch refused the live view: ${relayed.code}: ${relayed.message}`)
      );
      return;
    }
    if (relayed.sub !== SUB) return;
    if (relayed.type === "ended") {
      state = `Dispatch ended the view (${relayed.reason})`;
      setTimeout(subscribe, 1_000);
      return;
    }
    if (relayed.type !== "agent" || !relayed.data) return;
    if (relayed.event === "responder") {
      if (!relayed.data.responding) state = "no session answers Dispatch for it";
      return;
    }
    if (relayed.event === "replay") frames = [...(relayed.data.frames ?? [])];
    else frames?.push(relayed.data);
    if (!frames) return;
    const seen = read(frames);
    if (seen !== undefined) found.resolve(seen);
    else state = `its turn is ${JSON.stringify(turnOf(frames) ?? null)}`;
  });
  socket.addEventListener("close", (event) => {
    found.reject(new Error(`the live socket closed (${event.code} ${event.reason})`));
  });
  const late = setTimeout(() => found.reject(new Error(`${missing}: ${state}`)), VIEW_WAIT_MS);
  try {
    await act(await found.promise);
  } finally {
    clearTimeout(late);
    socket.close(1000);
  }
}

const words = {
  rows: {
    takes: 1,
    run: (session: string) =>
      watch(
        session,
        (frames) => {
          const rows = frames.flatMap((frame) =>
            frame.kind === "message" && frame.message?.id ? [frame.message.id] : []
          );
          return new Set(rows).size;
        },
        "the live view showed no conversation",
        (rows) => console.log(rows)
      ),
  },
  say: {
    takes: 2,
    run: (session: string, text: string) =>
      post(
        `/api/v2/agents/${encodeURIComponent(session)}/comments`,
        { body: text, delivery: "steer" },
        { [DISPATCH_MESSAGE_SOURCE_HEADER]: DISPATCH_LIVE_VIEW_MESSAGE_SOURCE }
      ),
  },
  stop: {
    takes: 1,
    run: (session: string) =>
      watch(
        session,
        (frames) => {
          const turn = turnOf(frames);
          return turn?.running && turn.stoppable ? turn.turnId : undefined;
        },
        "no turn that the person can stop runs",
        async (turnId) => {
          const path = `/api/v2/agents/${encodeURIComponent(session)}/interrupts`;
          const answer = await post(path, { turn_id: turnId });
          const stop: { outcome?: string } = JSON.parse(answer);
          if (stop.outcome !== "stopped") throw new Error(`the turn was not stopped: ${answer}`);
        }
      ),
  },
};

const [word = "", ...given] = process.argv.slice(2);
if (word === "--help" || word === "-h") {
  console.log(usage);
  process.exit(0);
}
const chosen = Object.hasOwn(words, word) ? words[word as keyof typeof words] : undefined;
const [session = "", text = ""] = given;
if (!chosen || given.length !== chosen.takes || !session) {
  console.error(usage);
  process.exit(2);
}
try {
  await chosen.run(session, text);
  process.exit(0);
} catch (error) {
  const why = error instanceof Error ? error.message : error;
  console.error(`agent-roles-view.ts ${word} ${session}: ${why}`);
  process.exit(1);
}
