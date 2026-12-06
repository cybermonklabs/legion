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
type SendWindow = "before-land" | "after-land";
export type SendWatch = {
  sendId: string | null;
  canScroll: boolean;
  baselines: Record<SendWindow, ReaderPlace | null>;
  insertions: {
    id: string;
    aboveSend: boolean;
    sameSend: boolean;
    focusKept: boolean;
    window: SendWindow | null;
    anchorTop: number | null;
    scrollTop: number | null;
  }[];
  /** The reader's place once the last insertion's resize and frame work has run. */
  finalPlace: { window: SendWindow | null; anchorTop: number | null; scrollTop: number | null };
};
type SendWatchWindow = Window & {
  __liveConversationSendWatch?: {
    record: Omit<SendWatch, "finalPlace">;
    place: () => SendWatch["finalPlace"];
    stop: () => void;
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
    const url = `${this.url}/api/v1/agents/${encodeURIComponent(this.session)}/messages`;
    await this.page.getByTestId("agent-thread").evaluate((viewport, url) => {
      const host = window as SendWatchWindow;
      host.__liveConversationSendWatch?.stop();
      // Earlier Sends keep their local keys after the session takes them.
      const existing = new Set(
        Array.from(viewport.querySelectorAll('[data-message-id^="send:"]'), (row) =>
          row.getAttribute("data-message-id")
        )
      );
      const record: Omit<SendWatch, "finalPlace"> = {
        sendId: null,
        canScroll: false,
        baselines: { "before-land": null, "after-land": null },
        insertions: [],
      };
      const anchors: Record<SendWindow, Element | null> = {
        "before-land": null,
        "after-land": null,
      };
      let sendRow: Element | null = null;
      let landed = false;
      // The viewport reserves old scroll range outside the transcript's content wrapper.
      const end = () =>
        (viewport.firstElementChild?.getBoundingClientRect().height ?? 0) -
        viewport.getBoundingClientRect().height;
      const scrollUp = (at: SendWindow) => {
        if (host.__liveConversationSendWatch !== state) return;
        const last = end();
        record.canScroll ||= last > 1;
        const shown = Array.from(viewport.querySelectorAll("[data-message-id]"));
        const sendIndex = sendRow === null ? -1 : shown.indexOf(sendRow);
        if (last <= 0 || sendIndex < 0) return;
        const top = viewport.getBoundingClientRect().top;
        let index = Math.max(0, sendIndex - 3);
        // A short tail can clamp a near-Send target to the live end rather than scroll up.
        while (
          index > 0 &&
          viewport.scrollTop + (shown[index]?.getBoundingClientRect().top ?? top) - top >= last - 1
        ) {
          index--;
        }
        const target = shown[index];
        if (!target) return;
        viewport.scrollTop += target.getBoundingClientRect().top - top;
        // Read the place a frame later, after the page has handled the scroll.
        requestAnimationFrame(() => {
          if (host.__liveConversationSendWatch !== state) return;
          // A reader within 1px of the live end is not scrolled up.
          if (end() - viewport.scrollTop <= 1) return;
          const viewportTop = viewport.getBoundingClientRect().top;
          const anchor = Array.from(viewport.querySelectorAll("[data-message-id]")).find(
            (row) => row.getBoundingClientRect().top >= viewportTop
          );
          if (!anchor) return;
          anchors[at] = anchor;
          record.baselines[at] = {
            anchorId: anchor.getAttribute("data-message-id") ?? "",
            anchorTop: anchor.getBoundingClientRect().top,
            scrollTop: viewport.scrollTop,
          };
        });
      };
      // The reader's place in the current window, or nulls before its scroll-up has settled.
      const place = () => {
        const at: SendWindow = landed ? "after-land" : "before-land";
        const anchor = anchors[at];
        return {
          window: anchor === null ? null : at,
          anchorTop: anchor?.isConnected ? anchor.getBoundingClientRect().top : null,
          scrollTop: anchor === null ? null : viewport.scrollTop,
        };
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
        const shown =
          record.sendId === null
            ? Array.from(viewport.querySelectorAll('[data-message-id^="send:"]')).find(
                (row) => !existing.has(row.getAttribute("data-message-id"))
              )
            : viewport.querySelector(`[data-message-id="${CSS.escape(record.sendId)}"]`);
        if (!shown) return;
        const drawn = sendRow === null;
        if (drawn) record.sendId = shown.getAttribute("data-message-id");
        sendRow ??= shown;
        const sameSend = sendRow.isConnected && sendRow === shown;
        const focusKept = Boolean(
          document
            .querySelector('[data-testid="agent-composer"]')
            ?.contains(document.activeElement) || shown.contains(document.activeElement)
        );
        const reader = place();
        for (const row of added) {
          if (!viewport.contains(row)) continue;
          record.insertions.push({
            id: row.getAttribute("data-message-id") ?? "",
            aboveSend: Boolean(
              row.compareDocumentPosition(shown) & Node.DOCUMENT_POSITION_FOLLOWING
            ),
            sameSend,
            focusKept,
            ...reader,
          });
        }
        // The rows drawn with the Send were recorded before the reader scrolled up.
        if (drawn) scrollUp("before-land");
      });
      // After the land the page takes the reader to the live end by design; scroll up from there.
      const onScroll = () => {
        if (!landed || end() - viewport.scrollTop > 1) return;
        viewport.removeEventListener("scroll", onScroll);
        requestAnimationFrame(() => scrollUp("after-land"));
      };
      const pageFetch = window.fetch;
      window.fetch = ((input: RequestInfo | URL, init?: RequestInit) => {
        const answer = pageFetch(input, init);
        const request = input instanceof Request ? input : undefined;
        if (
          (init?.method ?? request?.method)?.toUpperCase() === "POST" &&
          new URL(request?.url ?? String(input), location.href).href === url
        ) {
          // Registered before the page's own continuation, so the land is marked first.
          void answer.then(
            () => {
              landed = true;
            },
            () => {}
          );
        }
        return answer;
      }) as typeof window.fetch;
      const state: NonNullable<SendWatchWindow["__liveConversationSendWatch"]> = {
        record,
        place,
        stop: () => {
          observer.disconnect();
          viewport.removeEventListener("scroll", onScroll);
          window.fetch = pageFetch;
        },
      };
      host.__liveConversationSendWatch = state;
      observer.observe(viewport, { subtree: true, childList: true });
      viewport.addEventListener("scroll", onScroll, { passive: true });
    }, url);
    try {
      const [stored] = await Promise.all([
        // An earlier Send's POST to this session, retried, must not stand for this one.
        this.page.waitForResponse(
          (response) =>
            response.url() === url &&
            response.request().method() === "POST" &&
            fields(response.request().postDataJSON()).body === message,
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
      return { body, id };
    } catch (error) {
      // The scenario ends only a stored Send's watch. A failed cleanup must not hide this error.
      await this.endSendWatch().catch(() => {});
      throw error;
    }
  }

  async endSendWatch(): Promise<SendWatch> {
    return this.page.getByTestId("agent-thread").evaluate(async (viewport) => {
      const host = window as SendWatchWindow;
      const state = host.__liveConversationSendWatch;
      if (!state) throw new Error("Dispatch Send watch was not started");
      // A resize or frame callback queued after the last insertion can still move the reader.
      const frames = Promise.withResolvers<void>();
      requestAnimationFrame(() => requestAnimationFrame(() => frames.resolve()));
      await frames.promise;
      const finalPlace = state.place();
      state.stop();
      delete host.__liveConversationSendWatch;
      viewport.scrollTop = viewport.scrollHeight;
      return { ...state.record, finalPlace };
    });
  }

  /**
   * The running Send watch's insertion count, and whether an insertion from index `from` on was
   * drawn above the Send. The watch keeps running.
   */
  async readSendWatch(from = 0): Promise<{ count: number; aboveSince: boolean }> {
    return this.page.evaluate((from) => {
      const state = (window as SendWatchWindow).__liveConversationSendWatch;
      if (!state) throw new Error("Dispatch Send watch was not started");
      const { insertions } = state.record;
      return {
        count: insertions.length,
        aboveSince: insertions.slice(from).some((row) => row.aboveSend),
      };
    }, from);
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
