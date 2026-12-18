// Dispatch's live view in Chromium, and Dispatch's own records, as the served rows read them. The
// page is the person: every request carries X-Dispatch-User. A script the page runs before its
// own records, at the animation frame after each change of the page, the first time each run
// token shows in an assistant row and in a user row, so a row can read when the browser drew it.
import { appendFileSync, existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import type {
  BrowserContext,
  Locator,
  Page,
} from "../../../packages/dispatch/node_modules/@playwright/test";
import { field, PERSON, type RunRecord, type Stack, waitFor } from "./served-rows-stack";
import { sendRowSelector } from "./session-recovery-host";

/** A delivery attempt as Dispatch's message read gives it. */
export interface Delivery {
  attempt: number;
  session_id: string;
  state: string;
  error?: string | null;
  reply_id?: string | null;
  accepted_as?: string | null;
  accepted_at?: string | null;
  write_receipt?: string | null;
  written_at?: string | null;
  write_receipt_expired_at?: string | null;
  withdrawn_at?: string | null;
  held_reason?: string | null;
  held_at?: string | null;
  handoff?: string | null;
  handed_over_at?: string | null;
  reply_reason?: string | null;
  taken?: unknown;
}

/** A person's Send from the composer: the stored message's id, when Send was pressed and when the
 *  POST's answer came. */
export interface SentMessage {
  id: string;
  clickedAt: number;
  answeredAt: number;
}

/** A row of the live view that shows a person's Send, as the page draws it now. */
export interface RowState {
  testid: string | null;
  messageId: string | null;
  text: string;
  notices: string[];
  controls: string[];
}

const DRAWS = `(() => {
  if ("__servedRowsDraws" in window) return;
  const TOKEN = /SR[A-Z0-9]+-[0-9a-f]{10}/g;
  const seen = { assistant: {}, user: {} };
  Object.defineProperty(window, "__servedRowsDraws", { value: seen });
  const users = '[data-testid="agent-message-user"],[data-testid="agent-message-other"],[data-testid="agent-send-held"]';
  const scan = () => {
    const now = Date.now();
    for (const row of document.querySelectorAll('[data-testid="agent-message-assistant"]'))
      for (const token of (row.textContent || "").match(TOKEN) || []) seen.assistant[token] ??= now;
    for (const row of document.querySelectorAll(users))
      for (const token of (row.textContent || "").match(TOKEN) || []) seen.user[token] ??= now;
  };
  let queued = false;
  new MutationObserver(() => {
    if (queued) return;
    queued = true;
    requestAnimationFrame(() => { queued = false; scan(); });
  }).observe(document, { subtree: true, childList: true, characterData: true });
})();`;

const ROWS = (
  token: string
) => `[...document.querySelectorAll('[data-testid="agent-message-user"],[data-testid="agent-message-other"],[data-testid="agent-send-held"]')]
  .filter((row) => (row.textContent ?? "").includes(${JSON.stringify(token)}))
  .map((row) => ({
    testid: row.getAttribute("data-testid"),
    messageId: row.getAttribute("data-message-id") ?? row.getAttribute("data-dispatch-turn"),
    text: row.innerText,
    notices: [...row.querySelectorAll('[data-testid="agent-delivery-notice"]')].map((notice) => notice.textContent ?? ""),
    controls: [...row.querySelectorAll('button,[role="button"],a')].map((control) => (control.getAttribute("aria-label") || control.textContent || "").trim()),
  }))`;

export class Dispatch {
  constructor(private readonly stack: Stack) {}

  private async read(path: string): Promise<unknown> {
    const answer = await fetch(`${this.stack.dispatch}${path}`, {
      headers: { "X-Dispatch-User": PERSON },
      signal: AbortSignal.timeout(10_000),
    });
    if (!answer.ok) throw new Error(`Dispatch answered ${answer.status} to ${path}`);
    return answer.json();
  }

  /** The stored message `id` with its delivery attempts. */
  async message(id: string): Promise<{ body: string; deliveries: Delivery[] }> {
    const thread = await this.read(`/api/v1/messages/${id}`);
    const message = field(thread, "message");
    const deliveries = field(message, "deliveries");
    return {
      body: String(field(message, "body") ?? ""),
      deliveries: Array.isArray(deliveries) ? deliveries : [],
    };
  }

  /** The newest delivery attempt of message `id`. */
  async latest(id: string): Promise<Delivery | undefined> {
    return (await this.message(id)).deliveries.at(-1);
  }

  /** The session's held count and reason, as Dispatch's agent list stores them. */
  async held(session: string): Promise<{ count: unknown; reason: unknown }> {
    const body = await this.read("/api/v1/agents");
    const listed = Array.isArray(body) ? body : field(body, "agents");
    const agent = (Array.isArray(listed) ? listed : []).find(
      (item) => field(item, "session_id") === session
    );
    return {
      count: field(agent, "held_count") ?? null,
      reason: field(agent, "held_reason") ?? null,
    };
  }

  /** Whether Dispatch lists the session among its agents. */
  async lists(session: string): Promise<boolean> {
    const body = await this.read("/api/v1/agents");
    const listed = Array.isArray(body) ? body : field(body, "agents");
    return (Array.isArray(listed) ? listed : []).some(
      (item) => field(item, "session_id") === session
    );
  }

  /** A Stop of turn `turn` of `session`, as the person's page posts it, and Dispatch's answer. */
  async interrupt(session: string, turn: string): Promise<{ status: number; body: unknown }> {
    const answer = await fetch(`${this.stack.dispatch}/api/v1/agents/${session}/interrupts`, {
      method: "POST",
      headers: { "X-Dispatch-User": PERSON, "content-type": "application/json" },
      body: JSON.stringify({ turn_id: turn }),
      signal: AbortSignal.timeout(30_000),
    });
    const text = await answer.text();
    let body: unknown = text;
    try {
      body = JSON.parse(text);
    } catch {}
    return { status: answer.status, body };
  }
}

/** What a press of the composer's Send meets: the box's draft, whether Send says it takes no
 *  press (`aria-disabled`), its label, where it is, and what a press at its middle reaches. */
async function sendState(box: Locator, button: Locator): Promise<Record<string, unknown>> {
  return {
    draft: await box.inputValue().catch(() => null),
    ariaDisabled: await button.getAttribute("aria-disabled").catch(() => null),
    label: await button.innerText().catch(() => null),
    at: await button.boundingBox().catch(() => null),
    reaches: await button
      .evaluate((element) => {
        const rect = element.getBoundingClientRect();
        const hit = document.elementFromPoint(rect.x + rect.width / 2, rect.y + rect.height / 2);
        if (hit === null) return null;
        if (hit === element || element.contains(hit)) return "the Send button";
        return `${hit.tagName.toLowerCase()} "${(hit.textContent ?? "").trim().slice(0, 60)}"`;
      })
      .catch(() => null),
  };
}

/** What a view keeps beyond what its rows read: with `socketFrames`, every frame of the page's live
 *  socket (`/ws/live`), both ways, in `socket-<session>.jsonl` in the row's directory. */
export interface ViewOptions {
  socketFrames?: boolean;
}

export class LiveView {
  page!: Page;
  session = "";
  private shots = 0;
  private sockets = 0;
  private recording = false;

  constructor(
    private readonly context: BrowserContext,
    private readonly stack: Stack,
    private readonly record: RunRecord,
    private readonly dir: string
  ) {}

  async open(session: string, options: ViewOptions = {}): Promise<void> {
    this.session = session;
    this.page ??= await this.context.newPage();
    await this.page.addInitScript(DRAWS);
    if (options.socketFrames && !this.recording) {
      this.recording = true;
      this.recordSocketFrames();
    }
    await this.page.goto(`${this.stack.dispatch}/agents/${encodeURIComponent(session)}/live`, {
      waitUntil: "domcontentloaded",
    });
    await this.page.getByRole("combobox", { name: "Delivery mode" }).selectOption("steer");
    await this.page.getByTestId("agent-composer").waitFor({ timeout: 60_000 });
    this.record.emit({ kind: "view-open", session });
  }

  /** Where the page's live socket frames go (`ViewOptions.socketFrames`). */
  get socketFramesPath(): string {
    return join(this.dir, `socket-${this.session.slice(0, 8)}.jsonl`);
  }

  /** The page's live socket frames as kept so far, in order: when the driver read each, which
   *  socket of the page carried it, which way, and the frame, parsed where it is JSON. */
  socketFrames(): { at: number; socket: number; way: "in" | "out"; frame: unknown }[] {
    if (!existsSync(this.socketFramesPath)) return [];
    return readFileSync(this.socketFramesPath, "utf8")
      .split("\n")
      .filter(Boolean)
      .map((line) => JSON.parse(line));
  }

  /** Keeps every frame of each live socket the page opens from now on, a reload's included. */
  private recordSocketFrames(): void {
    this.page.on("websocket", (socket) => {
      if (!new URL(socket.url()).pathname.endsWith("/ws/live")) return;
      const n = ++this.sockets;
      const keep = (way: "in" | "out", payload: string | Buffer) => {
        const text = typeof payload === "string" ? payload : payload.toString("utf8");
        let frame: unknown = text;
        try {
          frame = JSON.parse(text);
        } catch {}
        appendFileSync(
          this.socketFramesPath,
          `${JSON.stringify({ at: Date.now(), socket: n, way, frame })}\n`
        );
      };
      keep("out", "opened");
      socket.on("framereceived", ({ payload }) => keep("in", payload));
      socket.on("framesent", ({ payload }) => keep("out", payload));
      socket.on("close", () => keep("in", "closed"));
    });
  }

  async close(): Promise<void> {
    await this.page?.close();
  }

  /** Sends `body` from the composer, as the person does, and gives the stored message's id, the
   *  time of the click and the time the POST's answer came. The person presses Send once the box
   *  shows what they wrote and Send takes a press: Dispatch's Send swallows a press while it is
   *  refused or busy, and says so with `aria-disabled` (`components/RefusableButton.tsx`). One
   *  press: a press that posts nothing fails the row with why the click did not land. */
  async send(body: string): Promise<SentMessage> {
    const composer = this.page.getByTestId("agent-composer");
    const box = composer.locator("textarea");
    const button = composer.getByRole("button", { name: "Send", exact: true });
    const path = `/api/v1/agents/${this.session}/messages`;
    await box.fill(body);
    const ready = await waitFor(
      "the composer to hold the draft with Send taking a press",
      async () =>
        (await box.inputValue()) === body &&
        (await button.getAttribute("aria-disabled")) !== "true",
      10_000
    ).catch(() => false);
    const before = await sendState(box, button);
    if (!ready)
      throw new Error(
        `the composer never held the draft with Send taking a press: ${JSON.stringify(before)}`
      );
    const answer = this.page.waitForResponse(
      (response) =>
        response.request().method() === "POST" && new URL(response.url()).pathname === path,
      { timeout: 30_000 }
    );
    const clickedAt = Date.now();
    let clickError: unknown;
    const clicked = button.click({ timeout: 30_000 }).catch((error: unknown) => {
      clickError = error;
    });
    const response = await answer.catch(async (error: unknown) => {
      await clicked;
      const after = await sendState(box, button);
      const shot = await this.shot("send-not-posted").catch(() => null);
      throw new Error(
        `${String(error)}; the click ${clickError === undefined ? "resolved" : `failed: ${String(clickError)}`}; before the press ${JSON.stringify(before)}; at the failure ${JSON.stringify(after)} (${shot})`
      );
    });
    await clicked;
    const answeredAt = Date.now();
    if (!response.ok()) throw new Error(`the browser Send got ${response.status()} from Dispatch`);
    const id = String(field(await response.json(), "id"));
    this.record.emit({ kind: "send", session: this.session, id, clickedAt, answeredAt });
    return { id, clickedAt, answeredAt };
  }

  /** Whether the page offers Stop now. */
  async stopOffered(): Promise<boolean> {
    return (await this.page.getByRole("button", { exact: true, name: "Stop" }).count()) > 0;
  }

  /** Waits until the page offers no Stop: the turn before has ended on the page. Stop stands
   *  beside Send while a turn runs, and its removal moves Send, so a press made while Stop may
   *  still go can land on the button that then stands where Send was. */
  async stopGone(what: string): Promise<void> {
    await this.until(what, async () => !(await this.stopOffered()), 60_000);
  }

  /** Presses Stop and gives Dispatch's answer to it, with the time of the press and of the answer. */
  async stop(): Promise<{ pressedAt: number; answeredAt: number; status: number; body: unknown }> {
    const path = `/api/v1/agents/${this.session}/interrupts`;
    const answer = this.page.waitForResponse(
      (response) =>
        response.request().method() === "POST" && new URL(response.url()).pathname === path,
      { timeout: 90_000 }
    );
    const pressedAt = Date.now();
    await this.page.getByRole("button", { exact: true, name: "Stop" }).click();
    const response = await answer;
    const answeredAt = Date.now();
    let body: unknown;
    try {
      body = await response.json();
    } catch {
      body = await response.text();
    }
    const outcome = { pressedAt, answeredAt, status: response.status(), body };
    this.record.emit({ kind: "stop", session: this.session, ...outcome });
    return outcome;
  }

  /** What the page says of the last Stop press (agent-stop-outcome), or null. */
  async stopOutcome(): Promise<string | null> {
    const outcome = this.page.getByTestId("agent-stop-outcome");
    return (await outcome.count()) > 0 ? await outcome.first().innerText() : null;
  }

  /** The rows of the person's Send whose text holds `token`. */
  async rows(token: string): Promise<RowState[]> {
    return (await this.page.evaluate(ROWS(token))) as RowState[];
  }

  /** The row of the stored message `id`, by the id the page names it with. */
  async rowOf(id: string): Promise<RowState | undefined> {
    const row = this.page.locator(sendRowSelector(id)).first();
    if ((await row.count()) === 0) return undefined;
    return {
      testid: await row.getAttribute("data-testid"),
      messageId: id,
      text: await row.innerText(),
      notices: await row.getByTestId("agent-delivery-notice").allInnerTexts(),
      controls: (await row.locator('button,[role="button"],a').allInnerTexts()).map((text) =>
        text.trim()
      ),
    };
  }

  /** The session line (data-testid session-held), or null while the page shows none. */
  async sessionLine(): Promise<string | null> {
    const line = this.page.getByTestId("session-held");
    return (await line.count()) > 0 ? await line.first().innerText() : null;
  }

  /** When the page first drew `token` in an assistant row, or in a user row. */
  async drawn(
    token: string,
    kind: "assistant" | "user" = "assistant"
  ): Promise<number | undefined> {
    const at = await this.page.evaluate(
      ({ token, kind }) =>
        Reflect.get(Reflect.get(Reflect.get(window, "__servedRowsDraws") ?? {}, kind) ?? {}, token),
      { token, kind }
    );
    return typeof at === "number" ? at : undefined;
  }

  /** Waits until `probe` holds of the page, then gives its value. */
  async until<T>(what: string, probe: () => Promise<T>, capMs: number): Promise<NonNullable<T>> {
    return waitFor(what, probe, capMs, 200);
  }

  async shot(name: string): Promise<string> {
    const path = join(this.dir, `${String(++this.shots).padStart(2, "0")}-${name}.png`);
    await this.page.screenshot({ path, fullPage: false });
    this.record.emit({ kind: "screenshot", session: this.session, name, path });
    return path;
  }

  async reload(): Promise<void> {
    await this.page.reload({ waitUntil: "domcontentloaded" });
    await this.page.getByTestId("agent-thread").waitFor({ timeout: 60_000 });
    this.record.emit({ kind: "view-reloaded", session: this.session });
  }
}
