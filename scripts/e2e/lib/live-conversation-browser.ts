import { createRequire } from "node:module";
import type { BrowserType, Page } from "@playwright/test";
import {
  type Budget,
  blocks,
  type Fields,
  fields,
  readObject,
  text,
  waitFor,
} from "./live-conversation-runtime";

const require = createRequire(new URL("../../../packages/dispatch/package.json", import.meta.url));
const { chromium }: { chromium: BrowserType } = require("@playwright/test");

export type Wire = { frame: Fields; mode: "frame" | "replay" };
type ReaderPlace = { anchorId: string; anchorTop: number; scrollTop: number };
export type SendWatch = {
  sendId: string | null;
  canScroll: boolean;
  baseline: ReaderPlace | null;
  insertions: {
    id: string;
    aboveSend: boolean;
    sameSend: boolean;
    focusKept: boolean;
    anchorTop: number | null;
    scrollTop: number | null;
  }[];
};
type SendWatchWindow = Window & {
  __liveConversationSendWatch?: {
    record: SendWatch;
    observer: MutationObserver;
    sendRow: Element | null;
    anchorRow: Element | null;
  };
};
export type StoredSend = { id: string; body: string; watch?: SendWatch };
export type Row = {
  dispatchTurn: string | null;
  event: { source: string | null; body: string | null; expanded: string | null };
  foldedBody?: string;
  id: string;
  model: string;
  pending: boolean;
  reasoning: string[];
  testId: string;
  text: string[];
  tools: { name: string; args: string; output: string }[];
};

/** Observe the socket used by the page, not an auxiliary replay subscription. */
export class ConversationPage {
  readonly frames: Wire[] = [];
  readonly replies: { session: string; responding: boolean }[] = [];
  readonly errors: string[] = [];
  readonly page: Page;
  readonly url: string;
  session = "";
  private document = 0;
  private readonly foldedBodies = new Map<string, string>();

  constructor(
    page: Page,
    url: string,
    readonly signal: AbortSignal
  ) {
    this.page = page;
    this.url = url;
    page.on("pageerror", () => this.errors.push("pageerror"));
    page.on("console", (message) => {
      if (message.type() === "error") this.errors.push("browser console error");
    });
    page.on("websocket", (socket) => {
      if (new URL(socket.url()).pathname !== "/ws/live") return;
      const document = this.document;
      const subscriptions = new Map<string, string>();
      socket.on("framesent", ({ payload }) => {
        const message = readObject(String(payload));
        const view = fields(message.view);
        if (message.type === "subscribe" && view.kind === "agent") {
          subscriptions.set(text(message.sub), text(view.session_id));
        }
      });
      socket.on("framereceived", ({ payload }) => {
        if (document !== this.document) return;
        const message = readObject(String(payload));
        const session = subscriptions.get(text(message.sub));
        if (!session || session !== this.session) return;
        if (message.type === "error") this.errors.push(`socket error: ${text(message.code)}`);
        if (message.type !== "agent") return;
        const data = fields(message.data);
        if (message.event === "responder") {
          this.replies.push({ responding: data.responding === true, session });
        } else if (message.event === "frame") {
          this.frames.push({ frame: data, mode: "frame" });
        } else if (message.event === "replay") {
          for (const frame of blocks(data.frames)) this.frames.push({ frame, mode: "replay" });
        }
      });
    });
  }

  async open(session: string, responding = true): Promise<void> {
    this.document++;
    this.foldedBodies.clear();
    this.clearCapture();
    this.session = session;
    await this.page.goto(`${this.url}/agents/${encodeURIComponent(session)}/live`, {
      waitUntil: "domcontentloaded",
    });
    await this.page.getByTestId("agent-thread").waitFor({ timeout: 60000 });
    await this.waitResponder(0, responding);
  }

  async waitResponder(from: number, responding = true): Promise<void> {
    await waitFor(
      "the page's agent responder verdict",
      async () =>
        this.replies
          .slice(from)
          .find((reply) => reply.responding === responding && reply.session === this.session),
      60000,
      this.signal
    );
  }

  async reload(): Promise<void> {
    this.document++;
    this.foldedBodies.clear();
    this.clearCapture();
    await this.page.reload({ waitUntil: "domcontentloaded" });
    await this.waitResponder(0);
    await waitFor(
      "the page's nonempty replay after reload",
      async () => this.frames.find(({ mode }) => mode === "replay"),
      60000,
      this.signal
    );
  }

  clearCapture(): void {
    this.frames.length = 0;
    this.replies.length = 0;
  }

  async send(message: string): Promise<StoredSend> {
    const composer = this.page.getByTestId("agent-composer");
    await this.page.getByRole("combobox", { name: "Delivery mode" }).selectOption("steer");
    await composer.locator("textarea").fill(message);
    await this.page.getByTestId("agent-thread").evaluate((viewport) => {
      const host = window as SendWatchWindow;
      host.__liveConversationSendWatch?.observer.disconnect();
      // Earlier Sends keep their local keys after the session takes them.
      const existing = new Set(
        Array.from(viewport.querySelectorAll('[data-message-id^="send:"]'), (row) =>
          row.getAttribute("data-message-id")
        )
      );
      const record: SendWatch = {
        sendId: null,
        canScroll: false,
        baseline: null,
        insertions: [],
      };
      const observer = new MutationObserver((mutations) => {
        const added = new Set<Element>();
        for (const mutation of mutations) {
          for (const node of mutation.addedNodes) {
            if (!(node instanceof Element)) continue;
            if (node.matches("[data-message-id]")) added.add(node);
            for (const row of node.querySelectorAll("[data-message-id]")) added.add(row);
          }
        }
        if (added.size === 0) return;
        const sendRow =
          record.sendId === null
            ? Array.from(viewport.querySelectorAll('[data-message-id^="send:"]')).find(
                (row) => !existing.has(row.getAttribute("data-message-id"))
              )
            : viewport.querySelector(`[data-message-id="${CSS.escape(record.sendId)}"]`);
        if (!sendRow) return;
        if (state.sendRow === null) {
          state.sendRow = sendRow;
          record.sendId = sendRow.getAttribute("data-message-id");
        }
        const sameSend = state.sendRow.isConnected && state.sendRow === sendRow;
        const focusKept = Boolean(
          document
            .querySelector('[data-testid="agent-composer"]')
            ?.contains(document.activeElement) || sendRow.contains(document.activeElement)
        );
        const anchorTop = state.anchorRow?.isConnected
          ? state.anchorRow.getBoundingClientRect().top
          : null;
        const scrollTop = record.baseline === null ? null : viewport.scrollTop;
        for (const row of added) {
          if (!viewport.contains(row)) continue;
          record.insertions.push({
            id: row.getAttribute("data-message-id") ?? "",
            aboveSend: Boolean(
              row.compareDocumentPosition(sendRow) & Node.DOCUMENT_POSITION_FOLLOWING
            ),
            sameSend,
            focusKept,
            anchorTop,
            scrollTop,
          });
        }
      });
      const state: NonNullable<SendWatchWindow["__liveConversationSendWatch"]> = {
        record,
        observer,
        sendRow: null,
        anchorRow: null,
      };
      host.__liveConversationSendWatch = state;
      observer.observe(viewport, { subtree: true, childList: true });
    });
    const url = `${this.url}/api/v1/agents/${encodeURIComponent(this.session)}/messages`;
    const [stored] = await Promise.all([
      this.page.waitForResponse(
        (response) => response.url() === url && response.request().method() === "POST",
        { timeout: 60000 }
      ),
      composer.getByRole("button", { name: "Send" }).click(),
    ]);
    if (stored.status() !== 201) throw new Error(`Dispatch Send: HTTP ${stored.status()}`);
    if (fields(stored.request().postDataJSON()).delivery !== "steer") {
      throw new Error("The live page did not send in Dispatch Send mode");
    }
    const { id, body, author } = fields(await stored.json());
    if (fields(author).kind !== "user" || typeof id !== "string" || !id || body !== message) {
      throw new Error("Dispatch did not store the fixture user's exact Send text");
    }
    await this.page.getByTestId("agent-thread").evaluate(async (viewport) => {
      const state = (window as SendWatchWindow).__liveConversationSendWatch;
      if (!state) throw new Error("Dispatch Send watch was not started");
      const rect = viewport.getBoundingClientRect();
      // The viewport reserves old scroll range outside the transcript's content wrapper.
      const end = (viewport.firstElementChild?.getBoundingClientRect().height ?? 0) - rect.height;
      state.record.canScroll = end > 0;
      if (!state.record.canScroll || !state.sendRow) return;
      const rows = Array.from(viewport.querySelectorAll("[data-message-id]"));
      const sendIndex = rows.indexOf(state.sendRow);
      const top = rect.top;
      let index = Math.max(0, sendIndex - 3);
      // A short tail can clamp a near-Send target to the live end rather than scroll up.
      while (
        index > 0 &&
        viewport.scrollTop + (rows[index]?.getBoundingClientRect().top ?? top) - top >= end - 1
      ) {
        index--;
      }
      const target = rows[index];
      if (!target) return;
      viewport.scrollTop += target.getBoundingClientRect().top - top;
      const { promise, resolve } = Promise.withResolvers<void>();
      requestAnimationFrame(() => resolve());
      await promise;
      const viewportTop = viewport.getBoundingClientRect().top;
      const anchor = Array.from(viewport.querySelectorAll("[data-message-id]")).find(
        (row) => row.getBoundingClientRect().top >= viewportTop
      );
      if (!anchor) throw new Error("Dispatch Send reader anchor was not drawn");
      state.anchorRow = anchor;
      state.record.baseline = {
        anchorId: anchor.getAttribute("data-message-id") ?? "",
        anchorTop: anchor.getBoundingClientRect().top,
        scrollTop: viewport.scrollTop,
      };
    });
    return { body, id };
  }

  async endSendWatch(): Promise<SendWatch> {
    return this.page.getByTestId("agent-thread").evaluate((viewport) => {
      const host = window as SendWatchWindow;
      const state = host.__liveConversationSendWatch;
      if (!state) throw new Error("Dispatch Send watch was not started");
      state.observer.disconnect();
      delete host.__liveConversationSendWatch;
      viewport.scrollTop = viewport.scrollHeight;
      return state.record;
    });
  }

  async rows(budget: Budget, expandTools: boolean, eventIds: ReadonlySet<string>): Promise<Row[]> {
    // Open only collapsed cards. Use the same deadline for all the clicks and the DOM read.
    const thread = this.page.getByTestId("agent-thread");
    if (expandTools) {
      const collapsed = thread
        .getByTestId("agent-tool-call")
        .locator('button[aria-expanded="false"]');
      while ((await collapsed.count()) > 0) {
        await collapsed.first().click({ timeout: budget.remaining() });
      }
    }
    if (eventIds.size > 0) {
      const collapsed = thread
        .getByTestId("agent-event-toggle")
        .and(thread.locator('button[aria-expanded="false"]'));
      const ids = await collapsed.evaluateAll((buttons) =>
        buttons.map((button) =>
          button.closest("[data-message-id]")?.getAttribute("data-message-id")
        )
      );
      for (const id of ids) {
        if (!id || !eventIds.has(id)) continue;
        const row = thread.locator(`[data-message-id=${JSON.stringify(id)}]`);
        const preview = await row.getByTestId("agent-event-body").textContent({
          timeout: budget.remaining(),
        });
        if (preview !== null && !this.foldedBodies.has(id)) this.foldedBodies.set(id, preview);
        await row.getByTestId("agent-event-toggle").click({ timeout: budget.remaining() });
      }
    }
    const rows = await thread.evaluate(
      (root) => {
        const visibleText = (element: Element | null) =>
          element instanceof HTMLElement && element.getClientRects().length > 0
            ? element.innerText
            : "";
        const exactText = (element: Element | null) =>
          element !== null && element.getClientRects().length > 0 ? element.textContent : null;
        return Array.from(root.querySelectorAll("[data-message-id]")).flatMap((node) => {
          if (node.getClientRects().length === 0) return [];
          const prose = Array.from(node.querySelectorAll(".dispatch-markdown"));
          const reasoning = '[data-testid="agent-reasoning"]';
          return [
            {
              dispatchTurn: node.getAttribute("data-dispatch-turn"),
              event: {
                source: exactText(node.querySelector('[data-testid="agent-event-source"]')),
                body: exactText(node.querySelector('[data-testid="agent-event-body"]')),
                expanded:
                  node
                    .querySelector('[data-testid="agent-event-toggle"]')
                    ?.getAttribute("aria-expanded") ?? null,
              },
              id: node.getAttribute("data-message-id") ?? "",
              model: visibleText(node.querySelector('[data-testid="agent-message-model"]')),
              pending: node.querySelector("[data-markdown-pending]") !== null,
              reasoning: prose.filter((part) => part.closest(reasoning)).map(visibleText),
              testId: node.getAttribute("data-testid") ?? "",
              text: prose.filter((part) => !part.closest(reasoning)).map(visibleText),
              tools: Array.from(
                node.querySelectorAll('[data-testid="agent-tool-call"]'),
                (card) => ({
                  args: visibleText(card.querySelector("pre")),
                  name: visibleText(card.querySelector("button > span:first-child")),
                  output: visibleText(card.querySelector('[data-testid="agent-tool-result"]')),
                })
              ),
            },
          ];
        });
      },
      undefined,
      { timeout: budget.remaining() }
    );
    return rows.map((row) => ({ ...row, foldedBody: this.foldedBodies.get(row.id) }));
  }
}

export async function withBrowser<T>(
  url: string,
  person: string,
  executablePath: string | undefined,
  trace: string,
  signal: AbortSignal,
  run: (view: ConversationPage) => Promise<T>
): Promise<T> {
  signal.throwIfAborted();
  const browser = await chromium.launch({ executablePath });
  try {
    const context = await browser.newContext({ extraHTTPHeaders: { "X-Dispatch-User": person } });
    context.setDefaultTimeout(15000);
    // Allow only this proof's Dispatch origin. The test sessions talk to their model separately.
    await context.route("**/*", async (route) => {
      if (new URL(route.request().url()).origin === url) await route.continue();
      else await route.abort();
    });
    // DOM snapshots preserve what Chromium drew without the screencast's large JPEGs.
    await context.tracing.start({ snapshots: true, sources: false });
    const page = await context.newPage();
    // Closing the page also cancels an in-flight Playwright wait.
    const stop = () => {
      void page.close().catch(() => {});
    };
    signal.addEventListener("abort", stop, { once: true });
    try {
      signal.throwIfAborted();
      return await run(new ConversationPage(page, url, signal));
    } finally {
      signal.removeEventListener("abort", stop);
      await context.tracing.stop({ path: trace });
    }
  } finally {
    await browser.close();
  }
}
