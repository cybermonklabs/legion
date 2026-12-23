import { createRequire } from "node:module";
import {
  AGENT_STREAM_HISTORY_PROBE,
  type AgentStreamHistoryPageRead,
  type AgentStreamTurnFrame,
  DISPATCH_AGENT_HISTORY_PROBE_HEADER,
  isAgentStreamTurnFrame,
  pictureCaption,
  pictureSyntax,
  readAgentStreamHistoryPage,
  readAgentStreamImagePiece,
} from "@legion/contracts";
import type { Browser, BrowserType, Locator, Page, Request, Route } from "@playwright/test";
import { pickDeliveryMode } from "./delivery-mode";
import { noteWatchedRows, type Report, type RowWatch } from "./live-conversation-check";
import {
  type Budget,
  blocks,
  type Fields,
  fields,
  readObject,
  text,
  WaitTimeout,
  waitFor,
} from "./live-conversation-runtime";

const rowWatchBinding = "__liveConversationRowWatch";

const require = createRequire(new URL("../../../packages/dispatch/package.json", import.meta.url));
const { chromium }: { chromium: BrowserType } = require("@playwright/test");
const probeHeader = DISPATCH_AGENT_HISTORY_PROBE_HEADER.toLowerCase();
const HELD_TURN_DRAW_MS = 5000;
/** These no longer hold once the driver's own fetch has decoded the body. */
const REENCODED_HEADERS: Readonly<Record<string, true>> = {
  "content-encoding": true,
  "content-length": true,
  "transfer-encoding": true,
};

function historyPageSession(url: URL, origin: string): string | undefined {
  const before = url.searchParams.get("before");
  if (url.origin !== origin || before === null || before === AGENT_STREAM_HISTORY_PROBE) {
    return undefined;
  }
  return /^\/api\/v1\/agents\/([^/]+)\/stream\/history$/.exec(url.pathname)?.[1];
}

export type Wire = { frame: Fields; mode: "frame" | "replay" | "page" };
export type HistoryRead = { status: number; frames: number; earlier: boolean; bodyRead: boolean };

export type HistoryProbeResponse = { url: string; status: number; probeHeader: boolean };
export type SendMode = "steer" | "aside";
export type ComposerPicture = { name: string; mimeType: string; buffer: Buffer };
export type HeldAnswer = {
  readonly stored: Promise<{ status: number; request: Fields; answer: Fields }>;
  readonly stop: () => Promise<void>;
  readonly drop: () => Promise<void>;
};
export type SendBinding = {
  sendId: string;
  sameElement: boolean;
  index: number;
  rows: number;
  focusKept: boolean;
  held: boolean;
};
export type ReaderTarget = "history" | "inside-send";
export type ReaderPlace = {
  anchorId: string;
  anchorTop: number;
  anchorBottom: number;
  scrollTop: number;
  fromEnd: number;
};
type SendWindow = "before-land" | "after-land";
type Insertion = {
  id: string;
  aboveSend: boolean;
  sameSend: boolean;
  focusKept: boolean;
  window: SendWindow | null;
  anchorTop: number | null;
  scrollTop: number | null;
  record?: number;
  batch?: number;
  turnOrder?: "before" | "after" | null;
};
type TurnChange = {
  record: number;
  batch: number;
  rowId: string;
  sameElement: boolean;
  from: string | null;
  to: string;
  index: number;
  rows: number;
  ids: string[];
};
export type SendOrder = {
  records: number;
  batches: number;
  shown: string[];
  drawn: { record: number | null; batch: number; index: number; rows: number } | null;
  turn: TurnChange | null;
};
export type SendWatch = {
  readerTarget: ReaderTarget;
  sendId: string | null;
  canScroll: boolean;
  baselines: Record<SendWindow, ReaderPlace | null>;
  insertions: Insertion[];
  finalPlace: { window: SendWindow | null; anchorTop: number | null; scrollTop: number | null };
  order: SendOrder;
};
type SendWatchWindow = Window & {
  __liveConversationSendWatch?: {
    record: Omit<SendWatch, "finalPlace">;
    samples: Set<Promise<void>>;
    afterLayout: () => Promise<void>;
    place: () => SendWatch["finalPlace"];
    binding: (id: string, held: boolean) => SendBinding | null;
    stop: () => void;
  };
};
export type StoredSend = { id: string; body: string; watch?: SendWatch };
export type FormQuestion = { question: string; choices: string[] };
export type Row = {
  dispatchTurn: string | null;
  event: { source: string | null; body: string | null; expanded: string | null };
  foldedBody?: string;
  id: string;
  model: string;
  pending: boolean;
  pictures: boolean[];
  reasoning: string[];
  testId: string;
  text: string[];
  /** `main`'s older card names no call (`callId` null) and names its tool in its button, with no
   *  title. */
  tools: {
    callId: string | null;
    name: string;
    title: string;
    args: string;
    output: string;
    form: FormQuestion[];
  }[];
};

export class ConversationPage {
  readonly frames: Wire[] = [];
  readonly replies: { session: string; responding: boolean }[] = [];
  readonly errors: string[] = [];
  readonly historyProbeErrors: string[] = [];
  readonly historyProbeResponses: HistoryProbeResponse[] = [];
  readonly historyProbeFailures: string[] = [];
  private readonly probesInFlight = new Set<Request>();
  readonly documentProbes = {
    historyProbeErrors: [] as string[],
    historyProbeResponses: [] as HistoryProbeResponse[],
  };
  readonly pages: HistoryRead[] = [];
  readonly page: Page;
  readonly url: string;
  session = "";
  olderDispatch = false;
  /** Such a web draws an event frame or an Oh My Pi Envoy card as a person's row, its source
   *  heading first. */
  predatesEventRows = false;
  recordsReference = false;
  beside: ConversationPage | undefined;
  readonly recorded: Report[] = [];
  private document = 0;
  private readonly foldedBodies = new Map<string, string>();
  private rowWatch: RowWatch | undefined;
  private rowWatchBound = false;

  constructor(
    page: Page,
    url: string,
    readonly signal: AbortSignal
  ) {
    this.page = page;
    this.url = url;
    page.on("pageerror", () => this.errors.push("pageerror"));
    page.on("console", (message) => {
      if (message.type() !== "error") return;
      this.errors.push("browser console error");
      const at = message.location().url;
      if (!this.isHistoryProbe(at)) return;
      this.historyProbeErrors.push(at);
      this.documentProbes.historyProbeErrors.push(at);
    });
    // Playwright delivers the main frame's navigation in order with the requests, answers and
    // console messages around it, so each event after it is the new document's.
    page.on("framenavigated", (frame) => {
      if (frame !== page.mainFrame()) return;
      this.document++;
      this.foldedBodies.clear();
      // Its own capture alone: `main`'s view beside it keeps the frames its own document took.
      this.clearOwnCapture();
      this.probesInFlight.clear();
      this.documentProbes.historyProbeErrors.length = 0;
      this.documentProbes.historyProbeResponses.length = 0;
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
    page.on("request", (request) => {
      if (this.isHistoryProbe(request.url())) this.probesInFlight.add(request);
    });
    page.on("response", (response) => {
      if (!this.isHistoryProbe(response.url())) return;
      const answer = {
        probeHeader: response.request().headers()[probeHeader] === "true",
        status: response.status(),
        url: response.url(),
      };
      this.historyProbeResponses.push(answer);
      if (this.probesInFlight.delete(response.request())) {
        this.documentProbes.historyProbeResponses.push(answer);
      }
    });
    page.on("requestfailed", (request) => {
      if (!this.isHistoryProbe(request.url())) return;
      this.probesInFlight.delete(request);
      this.historyProbeFailures.push(request.url());
    });
  }

  historyProbesInFlight(): string[] {
    return [...this.probesInFlight].map((request) => request.url());
  }

  private isHistoryProbe(address: string): boolean {
    let url: URL;
    try {
      url = new URL(address);
    } catch {
      return false;
    }
    const session = /^\/api\/v[12]\/agents\/([^/]+)\/stream\/history$/.exec(url.pathname)?.[1];
    return (
      url.origin === this.url &&
      session !== undefined &&
      decodeURIComponent(session) === this.session &&
      url.searchParams.getAll("before").join("\n") === AGENT_STREAM_HISTORY_PROBE
    );
  }

  /** Chromium can report a fetch the thread read to its end as aborted and then keep no body for
   *  the page's `Response`, so a capture read from that response can lose a page the thread drew:
   *  the driver fetches each history page itself and captures it from those bytes. */
  async routeHistoryPages(): Promise<void> {
    await this.page.route(
      (url) => historyPageSession(url, this.url) !== undefined,
      (route) => this.answerHistoryPage(route)
    );
  }

  /** The thread may have dropped its read meanwhile (a reload, or its own abort), which leaves the
   *  route nothing to answer. */
  private async answerHistoryPage(route: Route): Promise<void> {
    const document = this.document;
    const session = historyPageSession(new URL(route.request().url()), this.url);
    const response = await route.fetch().catch(() => undefined);
    if (response === undefined) {
      await route.abort().catch(() => {});
      return;
    }
    const body = await response.body().catch(() => undefined);
    let page: AgentStreamHistoryPageRead | undefined;
    let image = false;
    try {
      const read: unknown = body === undefined ? undefined : JSON.parse(body.toString("utf8"));
      if (session !== undefined) {
        const sessionID = decodeURIComponent(session);
        page = readAgentStreamHistoryPage(read, sessionID);
        image = readAgentStreamImagePiece(read, sessionID) !== undefined;
      }
    } catch {
      page = undefined;
    }
    if (session !== undefined && !image)
      this.capturePage(document, session, response.status(), page);
    if (body === undefined) {
      await route.abort().catch(() => {});
      return;
    }
    const headers = Object.fromEntries(
      Object.entries(response.headers()).filter(
        ([name]) => REENCODED_HEADERS[name.toLowerCase()] !== true
      )
    );
    await route.fulfill({ body, headers, status: response.status() }).catch(() => {});
  }

  private capturePage(
    document: number,
    session: string,
    status: number,
    body: AgentStreamHistoryPageRead | undefined
  ): void {
    if (document !== this.document || decodeURIComponent(session) !== this.session) return;
    const frames = blocks(body?.frames);
    for (const frame of frames) this.frames.push({ frame, mode: "page" });
    this.pages.push({
      bodyRead: body !== undefined,
      earlier: body?.earlier !== undefined,
      frames: frames.length,
      status,
    });
  }

  async open(session: string, responding = true): Promise<void> {
    this.session = session;
    await this.page.goto(`${this.url}/agents/${encodeURIComponent(session)}/live`, {
      waitUntil: "domcontentloaded",
    });
    await this.page.getByTestId("agent-thread").waitFor({ timeout: 60000 });
    await this.waitResponder(0, responding);
    await this.beside?.open(session, responding);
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
    await this.page.reload({ waitUntil: "domcontentloaded" });
    await this.waitResponder(0);
    await this.replayed();
  }

  async replayed(): Promise<void> {
    await waitFor(
      "the page's nonempty replay",
      async () => this.frames.find(({ mode }) => mode === "replay"),
      60000,
      this.signal
    );
  }

  clearCapture(): void {
    this.clearOwnCapture();
    this.beside?.clearCapture();
  }

  private clearOwnCapture(): void {
    this.frames.length = 0;
    this.replies.length = 0;
    this.pages.length = 0;
  }

  async loadEarlier(): Promise<boolean | undefined> {
    const thread = this.page.getByTestId("agent-thread");
    const button = thread.getByRole("button", { exact: true, name: "Load earlier turns" });
    const ready = await waitFor(
      "an enabled Load earlier turns",
      async () => ((await button.isVisible()) && (await button.isEnabled()) ? true : undefined),
      15000,
      this.signal
    ).catch((error: unknown) => {
      if (error instanceof WaitTimeout) return false;
      throw error;
    });
    if (!ready) return undefined;
    const shown = thread.locator("[data-message-id]");
    const before = await shown.count();
    const read = this.pages.length;
    await button.click();
    const page = await waitFor(
      "the history page Load earlier turns read",
      async () => this.pages[read],
      15000,
      this.signal
    );
    if (page.status !== 200) throw new Error(`Load earlier turns: HTTP ${page.status}`);
    if (!page.bodyRead) throw new Error("Load earlier turns: the page's body could not be read");
    if (page.frames > 0) {
      await waitFor(
        "the thread to draw the history page",
        async () => ((await shown.count()) > before ? true : undefined),
        15000,
        this.signal
      ).catch((error: unknown) => {
        if (!(error instanceof WaitTimeout)) throw error;
      });
    }
    return page.earlier;
  }

  async send(
    message: string,
    reader: ReaderTarget = "history",
    {
      mode = "steer",
      held,
      picture,
    }: { mode?: SendMode; held?: HeldAnswer; picture?: ComposerPicture } = {}
  ): Promise<StoredSend> {
    const composer = this.page.getByTestId("agent-composer");
    await pickDeliveryMode(this.page.getByRole("combobox", { name: "Delivery mode" }), mode);
    const box = composer.locator("textarea");
    await box.fill(message);
    const written =
      picture === undefined ? message : await this.attachPicture(composer, box, message, picture);
    const url = `${this.url}/api/v1/agents/${encodeURIComponent(this.session)}/messages`;
    await this.page.getByTestId("agent-thread").evaluate(
      (viewport, { url, reader }) => {
        const host = window as SendWatchWindow;
        host.__liveConversationSendWatch?.stop();
        const existing = new Set(
          Array.from(viewport.querySelectorAll('[data-message-id^="send:"]'), (row) =>
            row.getAttribute("data-message-id")
          )
        );
        const keyOf = (row: Element) =>
          row.getAttribute("data-dispatch-turn") ?? row.getAttribute("data-message-id") ?? "";
        const order: SendOrder = {
          records: 0,
          batches: 0,
          shown: Array.from(viewport.querySelectorAll("[data-message-id]"), keyOf),
          drawn: null,
          turn: null,
        };
        const record: Omit<SendWatch, "finalPlace"> = {
          readerTarget: reader,
          sendId: null,
          canScroll: false,
          baselines: { "before-land": null, "after-land": null },
          insertions: [],
          order,
        };
        const anchors: Record<SendWindow, Element | null> = {
          "before-land": null,
          "after-land": null,
        };
        const samples = new Set<Promise<void>>();
        let sendRow: Element | null = null;
        let landed = false;
        let stopped = false;
        const windowNow = (): SendWindow => (landed ? "after-land" : "before-land");
        const end = () =>
          (viewport.firstElementChild?.getBoundingClientRect().height ?? 0) -
          viewport.getBoundingClientRect().height;
        const placeReader = (at: SendWindow) => {
          if (stopped) return;
          const last = end();
          record.canScroll ||= last > 1;
          if (last <= 0 || sendRow === null || !sendRow.isConnected) return;
          const top = viewport.getBoundingClientRect().top;
          if (reader === "inside-send") {
            const send = sendRow.getBoundingClientRect();
            const sendTop = viewport.scrollTop + send.top - top;
            const room = Math.min(send.height, last - sendTop);
            if (room <= 2) return;
            viewport.scrollTop = sendTop + room / 2;
          } else {
            const shown = Array.from(viewport.querySelectorAll("[data-message-id]"));
            const sendIndex = shown.indexOf(sendRow);
            if (sendIndex < 0) return;
            let index = Math.max(0, sendIndex - 3);
            while (
              index > 0 &&
              viewport.scrollTop + (shown[index]?.getBoundingClientRect().top ?? top) - top >=
                last - 1
            ) {
              index--;
            }
            const target = shown[index];
            if (!target) return;
            viewport.scrollTop += target.getBoundingClientRect().top - top;
          }
          requestAnimationFrame(() => {
            if (stopped || windowNow() !== at) return;
            const fromEnd = end() - viewport.scrollTop;
            if (fromEnd <= 1) return;
            const viewportTop = viewport.getBoundingClientRect().top;
            const anchor =
              reader === "inside-send"
                ? sendRow
                : Array.from(viewport.querySelectorAll("[data-message-id]")).find(
                    (row) => row.getBoundingClientRect().top >= viewportTop
                  );
            if (!anchor?.isConnected) return;
            const box = anchor.getBoundingClientRect();
            const anchorTop = box.top - viewportTop;
            const anchorBottom = box.bottom - viewportTop;
            if (reader === "inside-send" && (anchorTop >= -1 || anchorBottom <= 1)) return;
            anchors[at] = anchor;
            record.baselines[at] = {
              anchorId: anchor.getAttribute("data-message-id") ?? "",
              anchorTop,
              anchorBottom,
              scrollTop: viewport.scrollTop,
              fromEnd,
            };
          });
        };
        const place = () => {
          const at = windowNow();
          const anchor = anchors[at];
          return {
            window: anchor === null ? null : at,
            anchorTop: anchor?.isConnected
              ? anchor.getBoundingClientRect().top - viewport.getBoundingClientRect().top
              : null,
            scrollTop: anchor === null ? null : viewport.scrollTop,
          };
        };
        const afterLayout = () => {
          const laidOut = Promise.withResolvers<void>();
          requestAnimationFrame(() =>
            requestAnimationFrame(() => {
              const channel = new MessageChannel();
              channel.port1.onmessage = () => {
                channel.port1.close();
                channel.port2.close();
                laidOut.resolve();
              };
              channel.port2.postMessage(null);
            })
          );
          return laidOut.promise;
        };
        const onInserted = (added: Map<Element, number>, batch: number) => {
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
          const at = windowNow();
          const rows: Insertion[] = [];
          for (const [row, seq] of added) {
            if (!viewport.contains(row)) continue;
            const insertion: Insertion = {
              id: row.getAttribute("data-message-id") ?? "",
              aboveSend: Boolean(
                row.compareDocumentPosition(shown) & Node.DOCUMENT_POSITION_FOLLOWING
              ),
              sameSend,
              focusKept,
              window: null,
              anchorTop: null,
              scrollTop: null,
              record: seq,
              batch,
            };
            record.insertions.push(insertion);
            rows.push(insertion);
          }
          if (rows.length > 0 && anchors[at] !== null) {
            const sample = afterLayout().then(() => {
              if (windowNow() !== at) return;
              const settled = place();
              for (const insertion of rows) Object.assign(insertion, settled);
            });
            samples.add(sample);
            void sample.then(() => samples.delete(sample));
          }
          if (drawn) placeReader("before-land");
        };
        const noteOrder = (
          added: Map<Element, number>,
          changes: [MutationRecord, number][],
          batch: number
        ) => {
          if (order.drawn === null && sendRow !== null) {
            const rows = Array.from(viewport.querySelectorAll("[data-message-id]"));
            order.drawn = {
              record: added.get(sendRow) ?? null,
              batch,
              index: rows.indexOf(sendRow),
              rows: rows.length,
            };
          }
          if (order.turn !== null) return;
          for (const [index, [change, seq]] of changes.entries()) {
            const row = change.target;
            if (!(row instanceof Element)) continue;
            const id = row.getAttribute("data-message-id") ?? "";
            const watched =
              row === sendRow ||
              (record.sendId === null
                ? id.startsWith("send:") && !existing.has(id)
                : id === record.sendId);
            if (!watched) continue;
            let next: MutationRecord | undefined;
            for (let later = index + 1; later < changes.length && next === undefined; later++) {
              const candidate = changes[later]?.[0];
              if (candidate?.target === row) next = candidate;
            }
            const to = next === undefined ? row.getAttribute("data-dispatch-turn") : next.oldValue;
            if (to === null || to === change.oldValue || !to.startsWith("dispatch:")) continue;
            const rows = Array.from(viewport.querySelectorAll("[data-message-id]"));
            order.turn = {
              record: seq,
              batch,
              rowId: id,
              sameElement: row === sendRow,
              from: change.oldValue,
              to,
              index: rows.indexOf(row),
              rows: rows.length,
              ids: rows.map(keyOf),
            };
            return;
          }
        };
        const onRows = (mutations: MutationRecord[]) => {
          if (mutations.length === 0) return;
          const batch = order.batches++;
          const added = new Map<Element, number>();
          const changes: [MutationRecord, number][] = [];
          for (const mutation of mutations) {
            const seq = order.records++;
            if (mutation.type === "attributes") changes.push([mutation, seq]);
            for (const node of mutation.addedNodes) {
              if (!(node instanceof Element)) continue;
              if (node.matches("[data-message-id]") && !added.has(node)) added.set(node, seq);
              for (const row of node.querySelectorAll("[data-message-id]")) {
                if (!added.has(row)) added.set(row, seq);
              }
            }
          }
          onInserted(added, batch);
          noteOrder(added, changes, batch);
        };
        const observer = new MutationObserver(onRows);
        const onScroll = () => {
          if (!landed || end() - viewport.scrollTop > 1) return;
          viewport.removeEventListener("scroll", onScroll);
          requestAnimationFrame(() => placeReader("after-land"));
        };
        const pageFetch = window.fetch;
        window.fetch = ((input: RequestInfo | URL, init?: RequestInit) => {
          const answer = pageFetch(input, init);
          const request = input instanceof Request ? input : undefined;
          if (
            (init?.method ?? request?.method)?.toUpperCase() === "POST" &&
            new URL(request?.url ?? String(input), location.href).href === url
          ) {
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
          samples,
          afterLayout,
          place,
          binding: (id, held) => {
            if (record.sendId === null) return null;
            const shown = viewport.querySelector(
              `[data-message-id="${CSS.escape(record.sendId)}"]`
            );
            if (shown?.getAttribute("data-dispatch-turn") !== `dispatch:${id}`) return null;
            const stillHeld = shown.hasAttribute("data-send-held");
            if (stillHeld && !held) return null;
            const rows = Array.from(viewport.querySelectorAll("[data-message-id]"));
            return {
              sendId: record.sendId,
              sameElement: shown === sendRow,
              index: rows.indexOf(shown),
              rows: rows.length,
              focusKept: Boolean(
                document
                  .querySelector('[data-testid="agent-composer"]')
                  ?.contains(document.activeElement) || shown.contains(document.activeElement)
              ),
              held: stillHeld,
            };
          },
          stop: () => {
            stopped = true;
            onRows(observer.takeRecords());
            observer.disconnect();
            viewport.removeEventListener("scroll", onScroll);
            window.fetch = pageFetch;
          },
        };
        host.__liveConversationSendWatch = state;
        observer.observe(viewport, {
          subtree: true,
          childList: true,
          attributes: true,
          attributeFilter: ["data-dispatch-turn"],
          attributeOldValue: true,
        });
        viewport.addEventListener("scroll", onScroll, { passive: true });
      },
      { url, reader }
    );
    try {
      const answered = async (): Promise<{ status: number; request: Fields; answer: Fields }> => {
        if (held !== undefined) return held.stored;
        const response = await this.page.waitForResponse(
          (response) =>
            response.url() === url &&
            response.request().method() === "POST" &&
            fields(response.request().postDataJSON()).body === written,
          { timeout: 60000 }
        );
        return {
          status: response.status(),
          request: fields(response.request().postDataJSON()),
          answer: fields(await response.json()),
        };
      };
      const [stored] = await Promise.all([
        answered(),
        composer.getByRole("button", { name: "Send" }).click(),
      ]);
      if (stored.status !== 201) throw new Error(`Dispatch Send: HTTP ${stored.status}`);
      if (stored.request.delivery !== mode) {
        throw new Error(`The live page did not send in the ${mode} delivery mode`);
      }
      const { id, body, author } = stored.answer;
      if (fields(author).kind !== "user" || typeof id !== "string" || !id || body !== written) {
        throw new Error("Dispatch did not store the fixture user's exact Send text");
      }
      return { body, id };
    } catch (error) {
      await this.endSendWatch().catch(() => {});
      throw error;
    }
  }

  private async attachPicture(
    composer: Locator,
    box: Locator,
    words: string,
    picture: ComposerPicture
  ): Promise<string> {
    await composer.locator('input[type="file"]').setInputFiles(picture);
    const opening = `${words} ![${pictureCaption(picture.name)}](dispatch://agent/${this.session}/artifact/`;
    return waitFor(
      "the composer to add the uploaded picture's line",
      async () => {
        const draft = await box.inputValue();
        return draft.startsWith(opening) &&
          draft.slice(words.length + 1).replace(pictureSyntax(), "") === ""
          ? draft
          : undefined;
      },
      60000,
      this.signal
    );
  }

  async sendAndEndWatch(message: string): Promise<StoredSend> {
    const stored = await this.send(message);
    await this.endSendWatch();
    return stored;
  }

  async holdSendAnswer(body: string): Promise<HeldAnswer> {
    const url = `${this.url}/api/v1/agents/${encodeURIComponent(this.session)}/messages`;
    const stored = Promise.withResolvers<{ status: number; request: Fields; answer: Fields }>();
    const routes: Route[] = [];
    let holding = true;
    const hold = async (route: Route): Promise<void> => {
      const request = route.request();
      if (!holding || request.method() !== "POST" || fields(request.postDataJSON()).body !== body) {
        await route.fallback();
        return;
      }
      routes.push(route);
      if (routes.length > 1) return;
      try {
        const response = await route.fetch();
        stored.resolve({
          status: response.status(),
          request: fields(request.postDataJSON()),
          answer: fields(await response.json()),
        });
      } catch (error) {
        stored.reject(error);
      }
    };
    await this.page.route(url, hold);
    return {
      stored: stored.promise,
      stop: async () => {
        holding = false;
        await this.page.unroute(url, hold);
      },
      drop: async () => {
        for (const route of routes.splice(0)) await route.abort().catch(() => {});
      },
    };
  }

  async waitBound(id: string, held = false): Promise<SendBinding> {
    return waitFor(
      "the pending Send's binding to its stored message",
      async () =>
        (await this.page.evaluate(
          ({ id, held }) => {
            const state = (window as SendWatchWindow).__liveConversationSendWatch;
            if (!state) throw new Error("Dispatch Send watch was not started");
            return state.binding(id, held);
          },
          { id, held }
        )) ?? undefined,
      60000,
      this.signal
    );
  }

  async keptTakes(session: string): Promise<string[]> {
    return this.page.evaluate((session) => {
      const ids: string[] = [];
      for (const storage of [window.localStorage, window.sessionStorage]) {
        for (let index = 0; index < storage.length; index++) {
          const key = storage.key(index) ?? "";
          if (!key.startsWith("dispatch.agents.takes:") || !key.endsWith(`:${session}`)) continue;
          try {
            const kept = JSON.parse(storage.getItem(key) ?? "{}") as {
              takes?: { messageId?: unknown }[];
            };
            for (const take of kept.takes ?? []) {
              if (typeof take.messageId === "string") ids.push(take.messageId);
            }
          } catch {}
        }
      }
      return ids;
    }, session);
  }

  async endSendWatch(): Promise<SendWatch> {
    return this.page.getByTestId("agent-thread").evaluate(async (viewport) => {
      const host = window as SendWatchWindow;
      const state = host.__liveConversationSendWatch;
      if (!state) throw new Error("Dispatch Send watch was not started");
      state.stop();
      await Promise.all(state.samples);
      await state.afterLayout();
      const finalPlace = state.place();
      const turn = state.record.order.turn;
      for (const insertion of state.record.insertions) {
        if (insertion.record === undefined) continue;
        insertion.turnOrder = null;
        if (turn) insertion.turnOrder = insertion.record < turn.record ? "before" : "after";
      }
      delete host.__liveConversationSendWatch;
      viewport.scrollTop = viewport.scrollHeight;
      return { ...state.record, finalPlace };
    });
  }

  async readSendWatch(
    from = 0
  ): Promise<{ count: number; afterLand: boolean; checkedAbove: boolean }> {
    return this.page.evaluate((from) => {
      const state = (window as SendWatchWindow).__liveConversationSendWatch;
      if (!state) throw new Error("Dispatch Send watch was not started");
      const { baselines, insertions } = state.record;
      return {
        count: insertions.length,
        afterLand: baselines["after-land"] !== null,
        checkedAbove: insertions.slice(from).some((row) => row.aboveSend && row.window !== null),
      };
    }, from);
  }

  async watchRows(markers: readonly string[]): Promise<void> {
    if (!this.rowWatchBound) {
      await this.page.exposeBinding(rowWatchBinding, (_source, reported: unknown) => {
        const watch = this.rowWatch;
        const { change, at, rows } = fields(reported);
        if (watch === undefined || typeof change !== "number" || typeof at !== "number") return;
        const read = blocks(rows).map((row) => ({ id: text(row.id), text: text(row.text) }));
        noteWatchedRows(watch, change, at, read);
      });
      this.rowWatchBound = true;
    }
    this.rowWatch = { markers, changes: 0, seen: {}, doubled: [] };
    await this.page.getByTestId("agent-thread").evaluate((thread, binding) => {
      const report = Reflect.get(window, binding) as
        | ((change: unknown) => Promise<void>)
        | undefined;
      const start = performance.now();
      let change = 0;
      new MutationObserver(() => {
        change += 1;
        const rows = Array.from(thread.querySelectorAll("[data-message-id]")).flatMap((row) =>
          row.getClientRects().length === 0
            ? []
            : [{ id: row.getAttribute("data-message-id") ?? "", text: row.textContent ?? "" }]
        );
        void report?.({ change, at: performance.now() - start, rows });
      }).observe(thread, {
        attributeFilter: ["data-message-id"],
        characterData: true,
        childList: true,
        subtree: true,
      });
    }, rowWatchBinding);
  }

  endRowWatch(): RowWatch | undefined {
    const watch = this.rowWatch;
    this.rowWatch = undefined;
    return watch;
  }

  async stop(): Promise<void> {
    const button = this.page.getByRole("button", { exact: true, name: "Stop" });
    await button.waitFor({ timeout: 60000 });
    let turn: AgentStreamTurnFrame | undefined;
    for (const { frame } of this.frames) {
      if (isAgentStreamTurnFrame(frame) && (turn === undefined || frame.seq > turn.seq)) {
        turn = frame;
      }
    }
    if (!turn?.running || !turn.stoppable) {
      throw new Error("The page showed Stop without a running turn it may stop");
    }
    const url = `${this.url}/api/v1/agents/${encodeURIComponent(this.session)}/interrupts`;
    const [answer] = await Promise.all([
      this.page.waitForResponse(
        (response) => response.url() === url && response.request().method() === "POST",
        { timeout: 15000 }
      ),
      button.click(),
    ]);
    const { outcome, turn_id } = fields(await answer.json());
    if (answer.status() !== 200 || outcome !== "stopped" || turn_id !== turn.turnId) {
      throw new Error(`The live view's Stop answered ${answer.status()} ${text(outcome)}`);
    }
    await this.page.getByText("The turn stopped.", { exact: true }).waitFor({ timeout: 15000 });
  }

  async pickModel(): Promise<boolean> {
    const picker = this.page.getByRole("combobox", { exact: true, name: "Model" });
    const shown = await picker.waitFor({ timeout: 15000 }).then(
      () => true,
      () => false
    );
    this.signal.throwIfAborted();
    if (!shown) return false;
    const { current, offered } = await picker.evaluate((node) => {
      const select = node as HTMLSelectElement;
      return {
        current: select.value,
        offered: Array.from(select.options).flatMap((option) =>
          option.disabled ? [] : [option.value]
        ),
      };
    });
    const others = offered.filter((model) => model !== current);
    const model = others.find((value) => value.includes("haiku")) ?? others[0];
    if (model === undefined) return false;
    const url = `${this.url}/api/v1/agents/${encodeURIComponent(this.session)}/messages`;
    const body = `/model ${model}`;
    const [stored] = await Promise.all([
      this.page.waitForResponse(
        (response) =>
          response.url() === url &&
          response.request().method() === "POST" &&
          fields(response.request().postDataJSON()).body === body,
        { timeout: 60000 }
      ),
      picker.selectOption(model),
    ]);
    if (stored.status() !== 201) {
      throw new Error(`The model picker's switch: HTTP ${stored.status()}`);
    }
    return true;
  }

  async rows(budget: Budget, expandTools: boolean, eventIds: ReadonlySet<string>): Promise<Row[]> {
    const thread = this.page.getByTestId("agent-thread");
    for (;;) {
      await this.#openFolds(thread, budget, expandTools, eventIds);
      const read = await thread.evaluate(
        async (root, { drawMs, ms, openRuns, openTools }) => {
          const visibleText = (element: Element | null) =>
            element instanceof HTMLElement && element.getClientRects().length > 0
              ? element.innerText
              : "";
          const exactText = (element: Element | null) =>
            element !== null && element.getClientRects().length > 0 ? element.textContent : null;
          const rowOf = (node: Element): Row => {
            const prose = Array.from(node.querySelectorAll(".dispatch-markdown"));
            const reasoning = '[data-testid="agent-reasoning"]';
            return {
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
              pictures: Array.from(
                node.querySelectorAll('[data-testid="agent-image"]'),
                (picture) => {
                  const image = picture.querySelector("img");
                  return image?.complete === true && image.naturalWidth > 0;
                }
              ),
              reasoning: prose.filter((part) => part.closest(reasoning)).map(visibleText),
              testId: node.getAttribute("data-testid") ?? "",
              text: prose.filter((part) => !part.closest(reasoning)).map(visibleText),
              tools: Array.from(
                node.querySelectorAll('[data-testid="agent-tool-call"]'),
                (card) => {
                  const output = visibleText(
                    card.querySelector('[data-testid="agent-tool-result"]')
                  );
                  // A to-do update's row and a subagent start's rows have no header
                  // (packages/dispatch/web/src/features/agent-view/parts/activity-rows.tsx).
                  const line = card.querySelector(
                    ':scope > [data-testid="agent-plan-row"], :scope > [data-testid="agent-subagent-call"], :scope > [data-testid="agent-subagent-row"]'
                  );
                  if (line !== null) {
                    const kind = line.getAttribute("data-testid");
                    // One subagent's words are its row's first element, the press that opens the
                    // subagent's transcript.
                    const words = kind === "agent-subagent-row" ? line.firstElementChild : line;
                    const [lead = null, next = null] = Array.from(
                      words?.querySelectorAll(":scope > span") ?? []
                    );
                    const name = visibleText(lead?.querySelector(":scope > span") ?? lead);
                    return {
                      callId: card.getAttribute("data-tool-call-id"),
                      args: visibleText(card.querySelector('[data-slot="tool-fallback-args"] pre')),
                      name,
                      // A call that started several subagents says so in its lead, after its name.
                      title:
                        kind === "agent-subagent-call"
                          ? visibleText(lead)
                              .slice(name.length)
                              .replace(/^\s*·\s*/u, "")
                          : visibleText(next),
                      output,
                      form: [],
                    };
                  }
                  const header = card.querySelector('[data-testid="agent-tool-header"]');
                  if (header === null) {
                    return {
                      callId: null,
                      args: visibleText(card.querySelector("pre")),
                      name: visibleText(card.querySelector("button > span:first-child")),
                      title: "",
                      output,
                      form: [],
                    };
                  }
                  // The head draws the header as a design `Row`, whose title is the call's kind
                  // word; a merge base's web draws the kind word and the title as its own spans.
                  const kindWord = header.querySelector('[data-row-part="title"]');
                  const [name, title] =
                    kindWord === null
                      ? Array.from(header.querySelectorAll(":scope > span"))
                      : [kindWord, header.querySelector('[data-slot="tool-fallback-title"]')];
                  return {
                    callId: card.getAttribute("data-tool-call-id"),
                    args: visibleText(card.querySelector('[data-slot="tool-fallback-args"] pre')),
                    name: visibleText(name ?? null),
                    title: visibleText(title ?? null),
                    output: visibleText(
                      card.querySelector('[data-testid="agent-tool-result"]') ??
                        card.querySelector('[data-testid="agent-terminal"] pre')
                    ),
                    // As `FormWords` in packages/dispatch/web/src/features/agent-view/parts/
                    // question-form.tsx draws an answered question's form in the opened card.
                    form: Array.from(
                      card.querySelectorAll(':scope > [data-slot="tool-fallback-content"] > p'),
                      (question) => {
                        const list = question.nextElementSibling;
                        return {
                          question: visibleText(question),
                          choices:
                            list?.tagName === "UL" ? Array.from(list.children, visibleText) : [],
                        };
                      }
                    ),
                  };
                }
              ),
            };
          };
          const held = (node: Element) => node.hasAttribute("data-turn-held");
          // Each turn keyed by its id and the number of turns before it of the same id, so a
          // turn drawn twice is read twice.
          const turns = () => {
            const seen = new Map<string, number>();
            return Array.from(root.querySelectorAll("[data-message-id]"), (node) => {
              const id = node.getAttribute("data-message-id") ?? "";
              const nth = seen.get(id) ?? 0;
              seen.set(id, nth + 1);
              return { id, key: `${nth} ${id}`, node };
            });
          };
          // A fold inside a folded run is hidden with the run's box (`RunMemberBox`, packages/
          // dispatch/web/src/features/agent-view/parts/tool-group.tsx), which keeps the member's
          // turn in the page under its id: a read that leaves runs folded reads that turn in its
          // place and waits on none of its folds.
          const inFoldedRun = '[data-slot="tool-group-content"][hidden]';
          const eventFold = 'button[data-testid="agent-event-toggle"][aria-expanded="false"]';
          const folds = [
            '[data-testid="agent-reasoning-toggle"][aria-expanded="false"]',
            // A notice draws its words only while its fold is open, and a long event its whole
            // words, so every event's fold opens.
            eventFold,
            ...(openRuns
              ? ['button[data-testid="agent-tool-group-toggle"][aria-expanded="false"]']
              : []),
            ...(openTools ? ['[data-testid="agent-tool-call"] button[aria-expanded="false"]'] : []),
          ].join(", ");
          const closedFolds = (node: Element) => {
            const all = Array.from(node.querySelectorAll(folds)).filter(
              (fold) => openRuns || fold.closest(inFoldedRun) === null
            );
            return { event: all.find((fold) => fold.matches(eventFold)) ?? null, all };
          };
          // A run's fold can stand in an earlier turn, so a turn holding a member of a folded run
          // is read once the run has opened.
          const runFolded = (node: Element) => openRuns && node.querySelector(inFoldedRun) !== null;
          const opening = turns().filter(
            ({ node }) => held(node) || node.getClientRects().length > 0
          );
          const order = opening.map(({ key }) => key);
          const places = new Map(order.map((key, index) => [key, index]));
          const rows = new Map<string, Row>();
          const pending = new Set<string>();
          for (const { key, node } of opening) {
            if (
              held(node) ||
              runFolded(node) ||
              closedFolds(node).all.length > 0 ||
              node.querySelector("[data-markdown-pending]") !== null
            ) {
              pending.add(key);
            } else {
              rows.set(key, rowOf(node));
            }
          }
          const previews: [string, string][] = [];
          if (pending.size === 0) {
            return { kind: "read" as const, order, rows: [...rows], previews };
          }
          // A held turn draws its folds only once it is drawn in full. The browser's clicks of
          // `#openFolds` on every held turn of a long thread would outlast an observation's bound,
          // so the folds open here, each after the checks Playwright makes before its own click:
          // Playwright scrolls again, centred, where something covers the fold.
          const unclickable = (fold: HTMLElement): string | undefined => {
            if (fold.getClientRects().length === 0) return "is visible";
            if (fold.hasAttribute("disabled") || fold.getAttribute("aria-disabled") === "true") {
              return "is enabled";
            }
            for (const block of ["nearest", "center"] as const) {
              fold.scrollIntoView({ block, inline: "nearest" });
              const box = fold.getBoundingClientRect();
              const hit = root.ownerDocument.elementFromPoint(
                box.left + box.width / 2,
                box.top + box.height / 2
              );
              if (hit !== null && fold.contains(hit)) return undefined;
            }
            return "takes the pointer";
          };
          const end = performance.now() + ms;
          const tick = () => {
            const { promise, resolve } = Promise.withResolvers<void>();
            setTimeout(resolve, 16);
            return promise;
          };
          const find = (key: string) => turns().find((turn) => turn.key === key);
          // `ImageGenerating` (packages/dispatch/web/src/features/agent-view/parts/image.tsx) tells
          // only a screen reader that a picture's bytes are still on their way; its failed state
          // loads no further.
          const picturesLoading = (node: Element) =>
            node.querySelector('[data-slot="image-preview-loading"]') !== null ||
            Array.from(node.querySelectorAll('[data-slot="image-generating"]')).some(
              (slot) => slot.querySelector(".sr-only") !== null
            );
          // The view formats a part's words only once it nears the screen, and marks it
          // `data-markdown-pending` until then: the read brings each such part near, as a reader's
          // scroll does, and reads its turn once it has formatted.
          const nearSince = new Map<Element, number>();
          const top = root.scrollTop;
          try {
            for (const key of order) {
              while (pending.has(key)) {
                const turn = find(key);
                if (turn === undefined) return { kind: "changed" as const };
                if (held(turn.node)) {
                  turn.node.scrollIntoView({ block: "start" });
                  const asked = performance.now();
                  for (let drawn = turn; held(drawn.node); ) {
                    if (performance.now() >= end) return { kind: "late" as const, id: turn.id };
                    if (performance.now() - asked >= drawMs) {
                      return { kind: "undrawn" as const, id: turn.id };
                    }
                    await tick();
                    const now = find(key);
                    if (now === undefined) return { kind: "changed" as const };
                    drawn = now;
                  }
                }
                let opened = false;
                // A fold that fails a check this pass: Playwright would wait on it, and so the
                // read waits, until its bound.
                let refused: { id: string; check: string } | undefined;
                let loading: string | undefined;
                const drawnTurns = turns();
                // Each of the opening's turns by its place among them alone, so a turn drawn since
                // the opening moves none of them.
                const standing = drawnTurns.flatMap(({ key: drawnKey }) =>
                  places.has(drawnKey) ? [drawnKey] : []
                );
                if (standing.length !== order.length) return { kind: "changed" as const };
                for (const { id, key: drawnKey, node } of drawnTurns) {
                  if (!pending.has(drawnKey) || held(node)) continue;
                  if (standing.indexOf(drawnKey) !== places.get(drawnKey)) {
                    return { kind: "misplaced" as const, id };
                  }
                  // A turn whose element was replaced as a fold's check scrolled: the next pass
                  // reads it.
                  if (!node.isConnected) {
                    opened = true;
                    continue;
                  }
                  if (node.getClientRects().length === 0) {
                    pending.delete(drawnKey);
                    continue;
                  }
                  const { event: eventClosed, all: closed } = closedFolds(node);
                  if (closed.length === 0) {
                    if (runFolded(node)) {
                      opened = true;
                      continue;
                    }
                    const unformatted = node.querySelector("[data-markdown-pending]");
                    if (unformatted !== null) {
                      if (drawnKey === key) {
                        const since = nearSince.get(unformatted);
                        if (since === undefined) {
                          unformatted.scrollIntoView({ block: "center", inline: "nearest" });
                          nearSince.set(unformatted, performance.now());
                        } else if (performance.now() - since >= drawMs) {
                          return { kind: "unformatted" as const, id };
                        }
                      }
                      opened = true;
                      continue;
                    }
                    // A turn drawn in full from its held form draws its pictures from their
                    // bytes, which load a moment later: a turn drawn in full since the last pass
                    // waits on its new element's pictures.
                    if (picturesLoading(node)) {
                      loading = id;
                      opened = true;
                      continue;
                    }
                    rows.set(drawnKey, rowOf(node));
                    pending.delete(drawnKey);
                    continue;
                  }
                  // What an event's closed fold draws of its body is read before the fold opens:
                  // none of it, for a notice or a compaction.
                  if (eventClosed !== null) {
                    previews.push([
                      id,
                      node.querySelector('[data-testid="agent-event-body"]')?.textContent ?? "",
                    ]);
                  }
                  for (const fold of closed) {
                    // A fold an earlier click took out of the turn, or opened, is not one to click
                    // now: the next pass finds what the turn holds then.
                    if (
                      !(fold instanceof HTMLElement) ||
                      !node.contains(fold) ||
                      fold.getAttribute("aria-expanded") !== "false"
                    ) {
                      continue;
                    }
                    const check = unclickable(fold);
                    if (check === undefined) fold.click();
                    else refused = { id, check };
                  }
                  opened = true;
                }
                if (opened) {
                  if (performance.now() >= end) {
                    if (refused !== undefined) return { kind: "unclickable" as const, ...refused };
                    return loading === undefined
                      ? { kind: "late" as const, id: turn.id }
                      : { kind: "loading" as const, id: loading };
                  }
                  await tick();
                }
              }
            }
          } finally {
            root.scrollTop = top;
          }
          return { kind: "read" as const, order, rows: [...rows], previews };
        },
        {
          drawMs: HELD_TURN_DRAW_MS,
          ms: budget.remaining(),
          openRuns: expandTools || eventIds.size > 0,
          openTools: expandTools,
        },
        { timeout: budget.remaining() }
      );
      if (read.kind === "changed") continue;
      if (read.kind === "late") {
        throw new WaitTimeout(`Timed out waiting for the thread's turn ${read.id} to draw`);
      }
      if (read.kind === "loading") {
        throw new WaitTimeout(
          `Timed out waiting for the pictures of the thread's turn ${read.id} to load`
        );
      }
      if (read.kind === "undrawn") {
        throw new Error(
          `The thread's turn ${read.id} was not drawn in full within ${HELD_TURN_DRAW_MS} ms of being scrolled into view`
        );
      }
      if (read.kind === "unformatted") {
        throw new Error(
          `A part of the thread's turn ${read.id} was not formatted within ${HELD_TURN_DRAW_MS} ms of being scrolled into view`
        );
      }
      if (read.kind === "misplaced") {
        throw new Error(
          `The thread's turn ${read.id} drew away from the place its held form held among the thread's turns`
        );
      }
      if (read.kind === "unclickable") {
        throw new Error(
          `A fold of the thread's turn ${read.id} still failed, at the read's bound, the check Playwright waits on before a click: that it ${read.check}`
        );
      }
      for (const [id, preview] of read.previews) {
        if (!this.foldedBodies.has(id)) this.foldedBodies.set(id, preview);
      }
      const rows = new Map(read.rows);
      return read.order.flatMap((key) => {
        const row = rows.get(key);
        return row === undefined ? [] : [{ ...row, foldedBody: this.foldedBodies.get(row.id) }];
      });
    }
  }

  /** Every event's fold opens in the page instead (`rows`), once the read has taken what that fold
   *  draws while closed. */
  async #openFolds(
    thread: Locator,
    budget: Budget,
    expandTools: boolean,
    eventIds: ReadonlySet<string>
  ): Promise<void> {
    if (expandTools || eventIds.size > 0) {
      // A run of calls of one kind hides each call, and its own fold, until the run opens, and a
      // run of subagent calls hides the notices it holds.
      const runs = thread
        .getByTestId("agent-tool-group-toggle")
        .and(thread.locator('button[aria-expanded="false"]'));
      await openEach(runs, budget);
    }
    if (expandTools) {
      // A card's header opens its result, and so does a to-do or subagent row's `result` control,
      // and then its raw arguments' toggle and an execute call's lines past its terminal's first
      // twenty each open their own.
      const collapsed = thread
        .getByTestId("agent-tool-call")
        .locator('button[aria-expanded="false"]');
      await openEach(collapsed, budget);
    }
    const foldedReasoning = thread
      .getByTestId("agent-reasoning-toggle")
      .and(thread.locator('[aria-expanded="false"]'));
    await openEach(foldedReasoning, budget);
  }
}

const FOLD_CLICK_MS = 1_000;

/**
 * A toggle can leave the page between the count and the click, as the thread draws a row again or
 * windows it out, and a click whose target never comes would wait out the whole budget: so each
 * click waits a second at most, and a click that times out counts the folds again.
 */
async function openEach(folded: Locator, budget: Budget): Promise<void> {
  while ((await folded.count()) > 0) {
    try {
      await folded.first().click({ timeout: Math.min(FOLD_CLICK_MS, budget.remaining()) });
    } catch (error) {
      if (!(error instanceof Error && error.name === "TimeoutError")) throw error;
    }
  }
}

/**
 * The test sessions talk to their model separately, so the page reaches only `url`'s origin.
 * Closing the page when `signal` aborts also cancels an in-flight Playwright wait.
 */
async function conversationPage(
  browser: Browser,
  url: string,
  person: string,
  signal: AbortSignal
): Promise<{ view: ConversationPage; finish: (trace: string) => Promise<void> }> {
  const context = await browser.newContext({ extraHTTPHeaders: { "X-Dispatch-User": person } });
  context.setDefaultTimeout(15000);
  await context.route("**/*", async (route) => {
    if (new URL(route.request().url()).origin === url) await route.continue();
    else await route.abort();
  });
  // DOM snapshots preserve what Chromium drew without the screencast's large JPEGs.
  await context.tracing.start({ snapshots: true, sources: false });
  const page = await context.newPage();
  const stop = () => {
    void page.close().catch(() => {});
  };
  signal.addEventListener("abort", stop, { once: true });
  return {
    view: new ConversationPage(page, url, signal),
    finish: async (trace) => {
      signal.removeEventListener("abort", stop);
      await context.tracing.stop({ path: trace });
    },
  };
}

export async function withBrowser<T>(
  url: string,
  person: string,
  executablePath: string | undefined,
  trace: string,
  signal: AbortSignal,
  run: (view: ConversationPage) => Promise<T>,
  beside?: { url: string; trace: string }
): Promise<T> {
  signal.throwIfAborted();
  const browser = await chromium.launch({ executablePath });
  try {
    const head = await conversationPage(browser, url, person, signal);
    try {
      const main = beside && {
        ...(await conversationPage(browser, beside.url, person, signal)),
        trace: beside.trace,
      };
      try {
        signal.throwIfAborted();
        await head.view.routeHistoryPages();
        await main?.view.routeHistoryPages();
        head.view.beside = main?.view;
        return await run(head.view);
      } finally {
        await main?.finish(main.trace);
      }
    } finally {
      await head.finish(trace);
    }
  } finally {
    await browser.close();
  }
}
