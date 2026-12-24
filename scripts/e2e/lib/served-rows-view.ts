import { appendFileSync, existsSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import type {
  BrowserContext,
  Locator,
  Page,
  Route,
} from "../../../packages/dispatch/node_modules/@playwright/test";
import {
  field,
  type Hidden,
  PERSON,
  privateIn,
  type RunRecord,
  type ShownState,
  type Stack,
  waitFor,
} from "./served-rows-stack";
import { sendRowSelector } from "./session-recovery-host";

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

export interface SentMessage {
  id: string;
  clickedAt: number;
  answeredAt: number;
}

export interface RowState {
  testid: string | null;
  messageId: string | null;
  text: string;
  notices: string[];
  controls: string[];
}

export interface HistoryReads {
  readonly bodies: string[];
  readonly failures: string[];
  stop(): Promise<void>;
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

  async message(id: string): Promise<{ body: string; deliveries: Delivery[] }> {
    const thread = await this.read(`/api/v1/messages/${id}`);
    const message = field(thread, "message");
    const deliveries = field(message, "deliveries");
    return {
      body: String(field(message, "body") ?? ""),
      deliveries: Array.isArray(deliveries) ? deliveries : [],
    };
  }

  async latest(id: string): Promise<Delivery | undefined> {
    return (await this.message(id)).deliveries.at(-1);
  }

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

  async lists(session: string): Promise<boolean> {
    const body = await this.read("/api/v1/agents");
    const listed = Array.isArray(body) ? body : field(body, "agents");
    return (Array.isArray(listed) ? listed : []).some(
      (item) => field(item, "session_id") === session
    );
  }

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

export interface ViewOptions {
  socketFrames?: boolean;
}

export type Showing =
  | { send: string; words: string; alone?: boolean; once?: string }
  | { stop: string };

function measureLine(
  element: Element,
  { words, scroll }: { words: string; scroll: boolean }
): { whole: boolean; box: { top: number; left: number; bottom: number; right: number } } {
  const holding = [element, ...element.querySelectorAll("*")].filter((node) =>
    (node as HTMLElement).innerText?.includes(words)
  );
  const line = (holding.at(-1) ?? element) as HTMLElement;
  if (scroll) line.scrollIntoView({ block: "center", behavior: "instant" });
  const { top, left, bottom, right } = line.getBoundingClientRect();
  const panel = element.closest('[data-testid="agent-conversation"]');
  const bounds = panel === null ? [] : [panel.getBoundingClientRect()];
  for (let node = line.parentElement; node !== null; node = node.parentElement) {
    const { overflowX, overflowY } = getComputedStyle(node);
    if (overflowX !== "visible" || overflowY !== "visible")
      bounds.push(node.getBoundingClientRect());
  }
  const whole =
    panel !== null &&
    top >= 0 &&
    bottom <= window.innerHeight &&
    bounds.every(
      (outer) =>
        top >= outer.top && bottom <= outer.bottom && left >= outer.left && right <= outer.right
    );
  return { whole, box: { top, left, bottom, right } };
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

  get socketFramesPath(): string {
    return join(this.dir, `socket-${this.session.slice(0, 8)}.jsonl`);
  }

  socketFrames(): { at: number; socket: number; way: "in" | "out"; frame: unknown }[] {
    if (!existsSync(this.socketFramesPath)) return [];
    return readFileSync(this.socketFramesPath, "utf8")
      .split("\n")
      .filter(Boolean)
      .map((line) => JSON.parse(line));
  }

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

  async stopOffered(): Promise<boolean> {
    return (await this.page.getByRole("button", { exact: true, name: "Stop" }).count()) > 0;
  }

  async stopGone(what: string): Promise<void> {
    await this.until(what, async () => !(await this.stopOffered()), 60_000);
  }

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

  async stopOutcome(): Promise<string | null> {
    const outcome = this.page.getByTestId("agent-stop-outcome");
    return (await outcome.count()) > 0 ? await outcome.first().innerText() : null;
  }

  async rows(token: string): Promise<RowState[]> {
    return (await this.page.evaluate(ROWS(token))) as RowState[];
  }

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

  async sessionLine(): Promise<string | null> {
    const line = this.page.getByTestId("session-held");
    return (await line.count()) > 0 ? await line.first().innerText() : null;
  }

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

  async until<T>(what: string, probe: () => Promise<T>, capMs: number): Promise<NonNullable<T>> {
    return waitFor(what, probe, capMs, 200);
  }

  async shot(name: string): Promise<string> {
    const path = join(this.dir, `${String(++this.shots).padStart(2, "0")}-${name}.png`);
    await this.page.screenshot({ path, fullPage: false });
    this.record.emit({ kind: "screenshot", session: this.session, name, path });
    return path;
  }

  async capture(state: ShownState, showing: Showing, hidden: readonly Hidden[]): Promise<string> {
    const target =
      "send" in showing
        ? this.page.locator(sendRowSelector(showing.send)).first()
        : this.page.getByTestId("agent-stop-outcome").first();
    const words = "send" in showing ? showing.words : showing.stop;
    const once = "send" in showing ? showing.once : undefined;
    const alone = "send" in showing && showing.alone === true;
    await this.page.bringToFront();
    await this.until(
      `the page to show ${state}: ${JSON.stringify(words)}${alone ? " alone in its row" : ""}`,
      async () => {
        if ((await target.count()) === 0) return false;
        const text = (await target.innerText()).trim();
        return (
          (alone ? text === words : text.includes(words)) &&
          (once === undefined || (await this.rows(once)).length === 1)
        );
      },
      60_000
    ).catch(async (error: unknown) => {
      const shown = (await target.count()) > 0 ? (await target.innerText()).slice(0, 300) : null;
      const rows =
        once === undefined ? "" : `; ${(await this.rows(once)).length} rows hold ${once}`;
      throw new Error(
        `${error instanceof Error ? error.message : String(error)}; its element ${shown === null ? "is not on the page" : `reads ${JSON.stringify(shown)}`}${rows}`
      );
    });
    const panel = this.page.getByTestId("agent-conversation");
    const masked = [
      this.page.getByTestId("agent-footer-machine"),
      this.page.getByTestId("agent-footer-dir"),
    ];
    const panelText = async () => {
      let text = await panel.innerText();
      for (const mask of masked)
        for (const each of await mask.allInnerTexts())
          if (each.trim() !== "") text = text.replaceAll(each, "");
      return text;
    };
    const path = join(this.dir, `${state}.png`);
    let moved: unknown;
    try {
      for (let tries = 0; tries < 3; tries++) {
        const text = await panelText();
        const shown = privateIn(text, hidden);
        if (shown.length > 0) throw new Error(`the page shows ${shown.join(", ")}`);
        const row = (await target.innerText()).trim();
        if (alone && row !== words)
          throw new Error(
            `the row that shows ${state} holds more than its words: ${JSON.stringify(row)}`
          );
        const before = await target.evaluate(measureLine, { words, scroll: true });
        if (!before.whole)
          throw new Error(
            `the line that shows ${state} is not whole in the panel: ${JSON.stringify(before.box)}`
          );
        await panel.screenshot({ path, animations: "disabled", caret: "hide", mask: masked });
        const after = await target.evaluate(measureLine, { words, scroll: false });
        if (JSON.stringify(after) === JSON.stringify(before) && (await panelText()) === text) {
          writeFileSync(join(this.dir, `${state}.txt`), text);
          this.record.emit({ kind: "state-screenshot", session: this.session, state, path });
          return path;
        }
        moved = { before: before.box, after: after.box };
      }
      throw new Error(
        `the panel changed during each of 3 pictures of ${state}: ${JSON.stringify(moved)}`
      );
    } catch (error) {
      rmSync(path, { force: true });
      throw error;
    }
  }

  async reload(): Promise<void> {
    await this.page.reload({ waitUntil: "domcontentloaded" });
    await this.page.getByTestId("agent-thread").waitFor({ timeout: 60_000 });
    this.record.emit({ kind: "view-reloaded", session: this.session });
  }

  async historyReads(): Promise<HistoryReads> {
    const bodies: string[] = [];
    const failures: string[] = [];
    const history = (url: URL) => url.pathname.endsWith("/stream/history");
    const read = async (route: Route) => {
      try {
        const response = await route.fetch();
        const body = await response.text();
        bodies.push(body);
        const headers = Object.fromEntries(
          Object.entries(response.headers()).filter(
            ([name]) => name !== "content-encoding" && name !== "content-length"
          )
        );
        await route.fulfill({ response, headers, body });
      } catch (error) {
        failures.push(String(error));
        await route.abort().catch(() => {});
      }
    };
    await this.page.route(history, read);
    return { bodies, failures, stop: () => this.page.unroute(history, read) };
  }
}
