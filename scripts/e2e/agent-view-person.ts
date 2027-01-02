#!/usr/bin/env bun
import { randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";
import type {
  AgentStreamFrame,
  AgentStreamHistoryPage,
  AgentStreamMessage,
  AgentStreamReplay,
  AgentStreamResponder,
  AgentStreamToolResult,
} from "../../packages/contracts/src/agent-stream";
import type { LiveServerFrame } from "../../packages/contracts/src/dispatch-api-live";
import { liveSocketURL, SCRIPT_WEB_BUILD } from "./lib/live-socket";

const usage = `agent-view-person.ts: a person in Dispatch's live view of one agent

  agent-view-person.ts rows SESSION
      how many rows of the conversation the person sees, with the earlier ones
  agent-view-person.ts read SESSION [--earlier] [--for SECONDS]
      {"state", "rows", "turn", "settings", "earlier", "refused"}: what the page would show. state is live,
      not-answering, too-many-views, connecting or unavailable. --earlier reads the earlier rows too, and
      --for keeps the view open and adds what comes in that time
  agent-view-person.ts say SESSION TEXT
      writes TEXT to the agent, and ends when the view has the row
  agent-view-person.ts stop SESSION
      stops the turn that the view shows
  agent-view-person.ts set SESSION model|thinking VALUE
  agent-view-person.ts crowd SESSION N
      {"asked", "live", "too-many-views", "not-answering", "connecting", "unavailable"}: opens N views at the
      same time and counts what each one says
  agent-view-person.ts --self-test

agent-view-cases.ts judges what such a person sees.

AGENT_VIEW_DISPATCH_URL is the address of Dispatch, and AGENT_VIEW_TOKEN_FILE names a file with the personal
token of the person, with "cookie" and the cookie of a browser, or with "user" and the email of the person, for
a Dispatch that takes the person from a header. say, stop and set print Dispatch's answer.
Exit 0: done. Exit 1: Dispatch or the agent refused it, and the last line says why. Exit 2: wrong arguments.`;

const openWait = 30_000;
const rowWait = 60_000;

export type Json = Record<string, unknown>;
type Kind<K> = Extract<AgentStreamFrame, { kind: K }>;
export type State = "connecting" | "live" | "not-answering" | "too-many-views" | "unavailable";
export type Person = { dispatch: string; token: string };
export type Heard =
  | { at: number; what: "frame"; frame: AgentStreamFrame; replayed: boolean }
  | { at: number; what: "state"; state: State };

export class Refused extends Error {}

export class View {
  readonly rows = new Map<string, AgentStreamMessage>();
  readonly results = new Map<string, AgentStreamToolResult>();
  state: State = "connecting";
  turn: Kind<"turn"> | null = null;
  settings: Kind<"settings"> | null = null;
  earlier: string | null = null;
  refused: string | null = null;
  newest = 0;
  replays = 0;
  private replayed = false;
  private conversation: Kind<"conversation"> | undefined;
  private readonly told = new Map<string, number>();
  private socket: WebSocket | null = null;
  private readonly watchers = new Set<() => void>();

  constructor(
    private readonly person: Person,
    private readonly session: string,
    private readonly heard: (heard: Heard) => void = () => {}
  ) {
    this.join();
  }

  join(): void {
    const headers = loginOf(this.person);
    const address = liveSocketURL(this.person.dispatch, SCRIPT_WEB_BUILD);
    this.replayed = false;
    this.socket = new WebSocket(address, { headers } as unknown as string[]);
    this.socket.onopen = () => this.subscribe();
    this.socket.onmessage = ({ data }) => {
      this.hear(JSON.parse(String(data)) as LiveServerFrame);
      this.tell();
    };
    this.socket.onclose = ({ code }) => {
      this.end(`the live socket closed with ${code}`);
      this.tell();
    };
  }

  close(): void {
    if (!this.socket) return;
    this.socket.onclose = null;
    this.socket.onmessage = null;
    this.socket.close();
    this.socket = null;
    this.become("connecting");
  }

  until(done: () => boolean, ms: number): Promise<boolean> {
    if (done()) return Promise.resolve(true);
    const { promise, resolve } = Promise.withResolvers<boolean>();
    const look = () => done() && finish(true);
    const limit = setTimeout(() => finish(false), ms);
    const finish = (value: boolean) => {
      clearTimeout(limit);
      this.watchers.delete(look);
      resolve(value);
    };
    this.watchers.add(look);
    return promise;
  }

  async opened(): Promise<void> {
    const settled = () => this.refused !== null || this.replayed;
    if (await this.until(settled, openWait)) {
      if (this.refused === null) return;
      throw new Refused(this.refused);
    }
    throw new Refused(`the view does not open: ${this.state}`);
  }

  async readEarlier(): Promise<void> {
    while (this.earlier !== null) {
      const at = `agents/${this.session}/stream/history?before=${encodeURIComponent(this.earlier)}`;
      const page = await call<AgentStreamHistoryPage>(this.person, "GET", at);
      for (const frame of page.frames) this.add(frame, false, true);
      this.earlier = page.earlier ?? null;
    }
  }

  shown() {
    const rows = [...this.rows.values()].sort((a, b) => a.at - b.at);
    const { state, turn, settings, earlier, refused } = this;
    return { state, rows, results: [...this.results.values()], turn, settings, earlier, refused };
  }

  private become(state: State): void {
    this.state = state;
    this.heard({ at: Date.now(), what: "state", state });
  }

  private tell(): void {
    for (const look of this.watchers) look();
  }

  private subscribe(): void {
    const view = { kind: "agent", session_id: this.session };
    this.socket?.send(JSON.stringify({ type: "subscribe", sub: "person", view }));
  }

  private end(why: string): void {
    this.refused ??= why;
    this.become("unavailable");
  }

  private hear(said: LiveServerFrame): void {
    if (said.type === "error") this.end(`${said.code}: ${said.message}`);
    if (said.type === "ended") {
      this.become("connecting");
      this.subscribe();
    }
    if (said.type !== "agent") return;
    if (said.event === "frame") this.add(said.data as AgentStreamFrame, true, false);
    if (said.event === "responder") {
      const crowded = (said.data as AgentStreamResponder & { reason?: string }).reason;
      const silent = crowded === "too_many_views" ? "too-many-views" : "not-answering";
      this.become(said.data.responding ? "live" : silent);
    }
    if (said.event === "replay") {
      const replay = said.data as AgentStreamReplay;
      if (replay.conversation && this.follow(replay.conversation) === "older") return;
      this.replayed = true;
      this.replays++;
      this.earlier = replay.earlier ?? null;
      for (const frame of replay.frames) this.add(frame, true, true);
    }
  }

  private follow(next: Kind<"conversation">): "older" | "same" | "new" {
    const now = this.conversation;
    if (now && next.seq < now.seq) return "older";
    this.conversation = next;
    this.newest = Math.max(this.newest, next.seq);
    this.heard({ at: Date.now(), what: "frame", frame: next, replayed: true });
    if (now ? next.id === now.id : next.changed !== true) return "same";
    this.forget(next.seq);
    return "new";
  }

  private forget(through: number): void {
    for (const rows of [this.rows, this.results])
      for (const id of rows.keys()) if ((this.told.get(id) ?? 0) <= through) rows.delete(id);
  }

  private add(frame: AgentStreamFrame, newest: boolean, replayed: boolean): void {
    if (frame.kind === "conversation") {
      if (this.follow(frame) === "new") this.subscribe();
      return;
    }
    this.heard({ at: Date.now(), what: "frame", frame, replayed });
    this.newest = Math.max(this.newest, frame.seq);
    if (frame.kind === "conversation-cleared") this.forget(frame.seq);
    if ("conversationSeq" in frame && frame.conversationSeq) this.forget(frame.conversationSeq);
    if (frame.kind === "message") {
      for (const old of frame.supersedes ?? []) this.rows.delete(old);
      if (newest || !this.rows.has(frame.message.id))
        this.rows.set(frame.message.id, frame.message);
      this.told.set(frame.message.id, frame.seq);
    }
    if (frame.kind === "tool-result") {
      this.results.set(frame.result.toolCallId, frame.result);
      this.told.set(frame.result.toolCallId, frame.seq);
    }
    if (frame.kind === "turn" && newest) this.turn = frame;
    if (frame.kind === "settings" && newest) this.settings = frame;
  }
}

function loginOf({ dispatch, token }: Person): Record<string, string> {
  const [form, value] = [token.replace(/ .*/s, ""), token.replace(/^\S+ /, "")];
  if (form === "cookie") return { cookie: value, origin: new URL(dispatch).origin };
  if (form === "user") return { "x-dispatch-user": value };
  return { authorization: `Bearer ${token}` };
}

export async function call<T = Json>(
  person: Person,
  method: string,
  path: string,
  body?: Json
): Promise<T> {
  const answer = await fetch(new URL(`/api/v2/${path}`, person.dispatch), {
    method,
    headers: {
      ...loginOf(person),
      ...(body && { "content-type": "application/json", "idempotency-key": randomUUID() }),
    },
    ...(body && { body: JSON.stringify(body) }),
  });
  const text = await answer.text();
  if (!answer.ok) throw new Refused(`${method} ${path.split("?")[0]}: ${answer.status} ${text}`);
  return JSON.parse(text) as T;
}

export async function inView<T>(person: Person, session: string, work: (view: View) => Promise<T>) {
  const view = new View(person, session);
  try {
    await view.opened();
    return await work(view);
  } finally {
    view.close();
  }
}

function say(person: Person, session: string, text: string): Promise<Json> {
  return inView(person, session, async (view) => {
    const sent = await call(person, "POST", `agents/${session}/comments`, {
      body: text,
      delivery: "steer",
    });
    const there = () => [...view.rows.values()].some((row) => row.dispatchMessageId === sent.id);
    if (await view.until(there, rowWait)) return sent;
    throw new Refused(`the message ${sent.id} does not come to the view: ${JSON.stringify(sent)}`);
  });
}

function stop(person: Person, session: string): Promise<Json> {
  return inView(person, session, async (view) => {
    await view.until(() => view.turn?.running === true, openWait);
    const { turn } = view;
    if (!turn?.running) throw new Refused("the view shows no running turn");
    if (!turn.stoppable) throw new Refused(`the view offers no stop: ${JSON.stringify(turn)}`);
    const order = { turn_id: turn.turnId };
    const answer = await call(person, "POST", `agents/${session}/interrupts`, order);
    if (answer.outcome === "cannot_stop") throw new Refused(JSON.stringify(answer));
    return answer;
  });
}

async function crowd(person: Person, session: string, many: number): Promise<Json> {
  const views = Array.from({ length: many }, () => new View(person, session));
  const counted: Json = { asked: many };
  const states: State[] = ["live", "too-many-views", "not-answering", "connecting", "unavailable"];
  await Promise.all(views.map((view) => view.until(() => view.state !== "connecting", openWait)));
  for (const state of states) counted[state] = views.filter((view) => view.state === state).length;
  for (const view of views) view.close();
  return counted;
}

function wrong(): never {
  console.error(usage);
  process.exit(2);
}

async function run(person: Person, args: string[]): Promise<unknown> {
  const [word, session, ...rest] = args;
  if (!session) wrong();
  switch (word) {
    case "rows":
      return inView(person, session, async (view) => {
        await view.readEarlier();
        return view.rows.size;
      });
    case "read": {
      const at = rest.indexOf("--for");
      const seconds = at < 0 ? 0 : Number(rest[at + 1]);
      if (!(seconds >= 0)) wrong();
      const view = new View(person, session);
      try {
        await view.opened().catch((error: unknown) => {
          if (!(error instanceof Refused)) throw error;
        });
        if (rest.includes("--earlier")) await view.readEarlier();
        if (seconds > 0) await view.until(() => view.refused !== null, seconds * 1000);
        return view.shown();
      } finally {
        view.close();
      }
    }
    case "say":
      return rest[0] ? say(person, session, rest[0]) : wrong();
    case "stop":
      return stop(person, session);
    case "set":
      if (!["model", "thinking"].includes(rest[0]) || !rest[1]) wrong();
      return call(person, "PATCH", `agents/${session}`, { [rest[0]]: rest[1] });
    case "crowd":
      return Number(rest[0]) > 0 ? crowd(person, session, Number(rest[0])) : wrong();
    default:
      return wrong();
  }
}

async function selfTest(): Promise<void> {
  const session = "11111111-2222-4333-8444-555555555555";
  const row = (id: string, at: number, dispatchMessageId?: string): AgentStreamFrame => ({
    v: 1,
    kind: "message",
    seq: at,
    message: { id, role: "user", at, parts: [], streaming: false, dispatchMessageId },
  });
  const room = 2;
  let open = 0;
  let starts = 0;
  let orders: string[] = [];
  let socket: Bun.ServerWebSocket<unknown> | undefined;
  const event = (name: string, data: AgentStreamFrame | AgentStreamReplay | Json) =>
    JSON.stringify({ type: "agent", sub: "person", event: name, data });
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    async fetch(request, serving) {
      const { pathname, searchParams } = new URL(request.url);
      const { headers } = request;
      if (
        headers.get("authorization") !== "Bearer person" &&
        headers.get("x-dispatch-user") !== "ada"
      )
        return new Response("who are you", { status: 401 });
      if (pathname === "/ws/live")
        return serving.upgrade(request) ? undefined : new Response(null, { status: 400 });
      const at = pathname.replace(`/api/v2/agents/${session}`, "");
      const body = request.method === "GET" ? "" : JSON.stringify(await request.json());
      orders.push(`${request.method} ${at} ${body}`);
      if (at === "/stream/history") {
        const last = searchParams.get("before") === "older";
        const page: AgentStreamHistoryPage = {
          v: 1,
          kind: "history",
          session_id: session,
          frames: [last ? row("a", 1) : row("b", 2)],
          ...(last ? {} : { earlier: "older" }),
        };
        return Response.json(page);
      }
      if (at === "/comments") {
        socket?.send(event("frame", row("new", 9, "m1")));
        return Response.json({ id: "m1" }, { status: 201 });
      }
      return Response.json({ outcome: "stopped" });
    },
    websocket: {
      message(client, data) {
        const asked = JSON.parse(String(data)) as { view: { session_id: string } };
        socket = client;
        if (asked.view.session_id !== session) {
          client.send(
            JSON.stringify({ type: "error", sub: "person", code: "NOT_FOUND", message: "no" })
          );
          return;
        }
        if (++open > room) {
          client.send(event("responder", { responding: false, reason: "too_many_views" }));
          return;
        }
        client.send(event("responder", { responding: true }));
        const replay: AgentStreamReplay = {
          v: 1,
          session_id: session,
          conversation: { v: 1, kind: "conversation", seq: starts * 10, id: `log:${starts}` },
          earlier: "old",
          frames: [
            row(starts === 0 ? "c" : `c${starts}`, starts * 10 + 3),
            { v: 1, kind: "turn", seq: 4, running: true, turnId: "t7", stoppable: true },
          ],
        };
        client.send(event("replay", replay));
      },
      close() {
        open--;
      },
    },
  });
  const person = { dispatch: `http://127.0.0.1:${server.port}`, token: "person" };
  const failed: string[] = [];
  const is = (what: string, seen: unknown, wanted: unknown) => {
    if (!Bun.deepEquals(seen, wanted))
      failed.push(`${what}: ${JSON.stringify(seen)}, not ${JSON.stringify(wanted)}`);
  };
  const refusal = (args: string[], who: Person = person) =>
    run(who, args).then(
      () => "nothing",
      (error: Error) => error.message
    );
  const emptied = async () => {
    while (open > 0) await Bun.sleep(5);
    orders = [];
  };

  is("rows", await run(person, ["rows", session]), 3);
  await emptied();
  const read = (await run(person, ["read", session])) as ReturnType<View["shown"]>;
  is("read", [read.state, read.rows.map(({ id }) => id)], ["live", ["c"]]);
  await emptied();
  const watching = new View(person, session);
  await watching.opened();
  const shownBy = () => watching.shown().rows.map(({ id }) => id);
  const ended = () => {
    open--;
    socket?.send(JSON.stringify({ type: "ended", sub: "person" }));
  };
  ended();
  await watching.until(() => watching.state === "connecting", 1000);
  await watching.until(() => watching.state === "live", 1000);
  is("the same conversation again", shownBy(), ["c"]);
  starts = 1;
  ended();
  await watching.until(() => watching.rows.has("c1"), 1000);
  is("another conversation", shownBy(), ["c1"]);
  watching.close();
  starts = 0;
  await emptied();
  is("rows of a named person", await run({ ...person, token: "user ada" }, ["rows", session]), 3);
  const nobody = await refusal(["rows", session], { ...person, token: "user bob" });
  is("a person that Dispatch does not know", /closed with/.test(nobody), true);
  await emptied();
  is("say", await run(person, ["say", session, "Hello."]), { id: "m1" });
  is("what say sent", orders, ['POST /comments {"body":"Hello.","delivery":"steer"}']);
  await emptied();
  is("stop", await run(person, ["stop", session]), { outcome: "stopped" });
  is("what stop sent", orders, ['POST /interrupts {"turn_id":"t7"}']);
  await emptied();
  await run(person, ["set", session, "model", "large"]);
  is("what set sent", orders, ['PATCH  {"model":"large"}']);
  const crowded = await run(person, ["crowd", session, "5"]);
  const counts = { asked: 5, live: 2, "too-many-views": 3 };
  is("crowd", crowded, { ...counts, "not-answering": 0, connecting: 0, unavailable: 0 });
  await emptied();
  const other = "99999999-2222-4333-8444-555555555555";
  is("an agent that the person may not see", await refusal(["rows", other]), "NOT_FOUND: no");
  is(
    "a stranger",
    /closed with/.test(await refusal(["rows", session], { ...person, token: "x" })),
    true
  );
  await server.stop(true);
  for (const line of failed) console.error(`FAIL ${line}`);
  if (failed.length > 0) process.exit(1);
  console.log("agent-view-person.ts: the self-test holds");
}

export function personOf(file: string | undefined): Person | null {
  const dispatch = process.env.AGENT_VIEW_DISPATCH_URL;
  return dispatch && file ? { dispatch, token: readFileSync(file, "utf8").trim() } : null;
}

const args = import.meta.main ? process.argv.slice(2) : [];
if (args[0] === "--self-test") await selfTest();
else if (import.meta.main) {
  const person = personOf(process.env.AGENT_VIEW_TOKEN_FILE);
  if (args.length === 0 || !person) wrong();
  try {
    const answer = await run(person, args);
    console.log(JSON.stringify(answer));
  } catch (error) {
    console.error(error instanceof Error ? error.message : String(error));
    process.exit(1);
  }
}
