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

/** The page's binding a row watch reports each change of the thread through (`watchRows`). */
const rowWatchBinding = "__liveConversationRowWatch";

const require = createRequire(new URL("../../../packages/dispatch/package.json", import.meta.url));
const { chromium }: { chromium: BrowserType } = require("@playwright/test");
/** `DISPATCH_AGENT_HISTORY_PROBE_HEADER` as `Request.headers()` names it: lower-cased. */
const probeHeader = DISPATCH_AGENT_HISTORY_PROBE_HEADER.toLowerCase();
/** How long a turn the thread's window holds undrawn may take to draw once it is scrolled into
 *  view: the window draws it on the scroll's next frame. */
const WINDOWED_TURN_DRAW_MS = 5000;
/** The headers of Dispatch's answer to a history page that no longer hold once the driver's own
 *  fetch has decoded the body (`answerHistoryPage`). */
const REENCODED_HEADERS: Readonly<Record<string, true>> = {
  "content-encoding": true,
  "content-length": true,
  "transfer-encoding": true,
};

/** The session, as the path names it, whose history page `url` reads on the Dispatch at `origin`
 *  (`/stream/history?before=<cursor>`, not the support probe); undefined for any other address. */
function historyPageSession(url: URL, origin: string): string | undefined {
  const before = url.searchParams.get("before");
  if (url.origin !== origin || before === null || before === AGENT_STREAM_HISTORY_PROBE) {
    return undefined;
  }
  return /^\/api\/v1\/agents\/([^/]+)\/stream\/history$/.exec(url.pathname)?.[1];
}

/** A frame the page's socket carried live (`frame`) or in a replay, or one a history page held. */
export type Wire = { frame: Fields; mode: "frame" | "replay" | "page" };
/**
 * A history page the thread read: its HTTP status, its frames, and whether it names an older one.
 * `bodyRead` is false where the driver could not read the page's body as a history page, which
 * then names no frame and no older page.
 */
export type HistoryRead = { status: number; frames: number; earlier: boolean; bodyRead: boolean };

/**
 * An answer to the page's history support probe: its address, its HTTP status, and whether the
 * probe's request sent `DISPATCH_AGENT_HISTORY_PROBE_HEADER` as exactly `true`, the header that
 * asks Dispatch to answer a session with no history reply 200 `supported: false` rather than 409.
 */
export type HistoryProbeResponse = { url: string; status: number; probeHeader: boolean };
/** The delivery mode the composer sends in: a Send, or an Aside. */
export type SendMode = "steer" | "aside";
/** A picture the composer's file input attaches, as Playwright hands a file to it. */
export type ComposerPicture = { name: string; mimeType: string; buffer: Buffer };
/**
 * A Send whose POST answer the page is not given (`ConversationPage.holdSendAnswer`): Dispatch
 * stores the message and delivers it, while the page's write stays out, as one whose answer is
 * lost on its way back. `stored` is Dispatch's answer as the driver read it.
 */
export type HeldAnswer = {
  readonly stored: Promise<{ status: number; request: Fields; answer: Fields }>;
  /** Stops holding: a later POST of the body goes through, as the reloaded page's resend does. */
  readonly stop: () => Promise<void>;
  /** Answers nothing to the requests it held, which belonged to a document since replaced. */
  readonly drop: () => Promise<void>;
};
/**
 * The pending Send when a poll first found the stored read had drawn its message
 * (`data-dispatch-turn`), with no write of it still out unless `held` was asked: whether the
 * element was the one drawn at the press, where it stood among the thread's rows at that poll, and
 * whether the focus stayed in the composer or the Send row. Rows can come after the record that
 * bound it and before that poll, so where the Send stood when it bound is `SendOrder.turn`'s.
 */
export type SendBinding = {
  sendId: string;
  sameElement: boolean;
  index: number;
  rows: number;
  focusKept: boolean;
  held: boolean;
};
/**
 * Where a Send watch puts the reader: on a row a few rows above the pending Send, in older history,
 * or inside the pending Send itself, with its top above the viewport's top edge.
 */
export type ReaderTarget = "history" | "inside-send";
/**
 * The place the reader settled into in one window, read a frame after the driver's scroll.
 * `anchorTop` and `anchorBottom` are the anchor row's edges as offsets from the viewport's top
 * edge, and `fromEnd` is the reader's distance from the live end.
 */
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
  /** Read when the row was drawn, as `focusKept` is. */
  sameSend: boolean;
  focusKept: boolean;
  /**
   * The window whose baseline the row is checked against, or null: that window had no baseline
   * when the row was drawn, or Dispatch accepted the Send before the row's place was read.
   * `anchorTop` (the anchor's offset) and `scrollTop` are read in a task after the layout and
   * resize observers of the second frame after the row was drawn.
   */
  window: SendWindow | null;
  anchorTop: number | null;
  scrollTop: number | null;
  /**
   * The number of the record that first added the row in its batch (`SendOrder`), that batch's
   * number, and whether that record came before or after `SendOrder.turn`, or null where no record
   * set the Send's `data-dispatch-turn` before the watch ended.
   */
  record?: number;
  batch?: number;
  turnOrder?: "before" | "after" | null;
};
/**
 * The first record that set the watched Send's `data-dispatch-turn` to a `dispatch:` identity: the
 * row it changed, by `data-message-id`, whether that row is the element drawn for the Send, the
 * value it replaced and the value it set, the row's index among the thread's rows and their count,
 * and the key of each of those rows top to bottom (`ids`: its `data-dispatch-turn`, else its
 * `data-message-id`), read once its batch had applied. A record holds the replaced value alone:
 * the value set is the replaced value of the row's next record in the batch, or, for its last, the
 * row's value when the batch is read.
 */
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
/**
 * The order of the MutationRecords a Send watch's observer was handed, both row insertions and
 * changes of a row's `data-dispatch-turn`. A record's number is its place in that one sequence,
 * and a batch's its place among the observer's callbacks and the stop's `takeRecords`, each from
 * 0. Records keep their order within a batch, so the numbers order an insertion against an
 * attribute change of the same batch. No record carries a time. `shown`, `drawn` and `turn` place
 * the Send at the record that bound it (`bindingProblems`, live-conversation-check.ts).
 */
export type SendOrder = {
  records: number;
  batches: number;
  /**
   * The key of each row the thread drew when the watch began, before the press, top to bottom,
   * as `TurnChange.ids` keys them.
   */
  shown: string[];
  /**
   * The batch that first drew the watched Send, the number of its record of the Send (null where
   * an earlier batch added it), and the Send's index among the thread's rows and their count, read
   * once that batch had applied.
   */
  drawn: { record: number | null; batch: number; index: number; rows: number } | null;
  /** Null where no record set the Send's `data-dispatch-turn` before the watch ended. */
  turn: TurnChange | null;
};
export type SendWatch = {
  readerTarget: ReaderTarget;
  sendId: string | null;
  canScroll: boolean;
  baselines: Record<SendWindow, ReaderPlace | null>;
  insertions: Insertion[];
  /** The reader's place once the last insertion's resize and frame work has run. */
  finalPlace: { window: SendWindow | null; anchorTop: number | null; scrollTop: number | null };
  order: SendOrder;
};
type SendWatchWindow = Window & {
  __liveConversationSendWatch?: {
    record: Omit<SendWatch, "finalPlace">;
    /** The reads of recorded rows' places that have not run yet. */
    samples: Set<Promise<void>>;
    /** Resolves in a task after the layout and resize observers of the second frame from now. */
    afterLayout: () => Promise<void>;
    place: () => SendWatch["finalPlace"];
    /** The watched Send once its row names stored message `id` (`SendBinding`), else null. */
    binding: (id: string, held: boolean) => SendBinding | null;
    stop: () => void;
  };
};
export type StoredSend = { id: string; body: string; watch?: SendWatch };
/** A question a call asks the person, and the choices it offers, in their order. */
export type FormQuestion = { question: string; choices: string[] };
export type Row = {
  dispatchTurn: string | null;
  event: { source: string | null; body: string | null; expanded: string | null };
  foldedBody?: string;
  id: string;
  model: string;
  pending: boolean;
  /** Each picture the row draws from its frame's image cursor (`agent-image`): whether it drew
   *  its bytes, a loaded `img`, rather than its waiting or failed state. */
  pictures: boolean[];
  reasoning: string[];
  testId: string;
  text: string[];
  /**
   * Each call's card or row: the call it names (`data-tool-call-id`), what its header or its row
   * calls it and the title it shows after that, its raw arguments, what it answered or printed,
   * and the questions an opened question card draws above its answer, each with its list of
   * choices. A to-do update's row and a subagent start's row have no header: their row's own line
   * calls the call "To-do", "Subagent", or by its tool's name where it started several, and its
   * title is what the line says after that, with the result under the row's `result` control.
   * `main`'s older card names no call (`callId` null) and names its tool in its button, with no
   * title.
   */
  tools: {
    callId: string | null;
    name: string;
    title: string;
    args: string;
    output: string;
    form: FormQuestion[];
  }[];
};

/** Observe the socket used by the page, not an auxiliary replay subscription. */
export class ConversationPage {
  readonly frames: Wire[] = [];
  readonly replies: { session: string; responding: boolean }[] = [];
  readonly errors: string[] = [];
  /**
   * The address of each console error that came from the history support probe's own address
   * (`/stream/history?before=probe` for the session the page shows), also counted in `errors`.
   * The address says where an error came from, not what answered: `historyProbeResponses` holds
   * each HTTP status, and `historyProbeFailures` records failed probes. Only a reference
   * run of the merge base's own Dispatch and web may hold such errors and still record its rows,
   * and only where every one of them is a 409 and no probe failed: that web sends the probe that
   * answers 409 for a session with no history responder.
   */
  readonly historyProbeErrors: string[] = [];
  /** Each answer to the history support probe for the session the page shows, as it came. */
  readonly historyProbeResponses: HistoryProbeResponse[] = [];
  /**
   * The address of each history probe Playwright reports as failed, even if response headers
   * arrived before the transfer failed. No other request data is kept.
   */
  readonly historyProbeFailures: string[] = [];
  /** Each history probe this document sent with no answer and no failure yet. */
  private readonly probesInFlight = new Set<Request>();
  /**
   * What this document recorded of the history probes it sent: the answer to each, and each
   * console error at a probe's address. A probe an earlier document sent owes this one nothing
   * (`historyProbesOwed`), though its answer still joins `historyProbeResponses`.
   */
  readonly documentProbes = {
    historyProbeErrors: [] as string[],
    historyProbeResponses: [] as HistoryProbeResponse[],
  };
  /** The history pages this document's thread read for its session, in the order they came. */
  readonly pages: HistoryRead[] = [];
  readonly page: Page;
  readonly url: string;
  session = "";
  /** The Dispatch and web under test are older than the head's (`--older-dispatch`): a web that
   *  draws no picture in place of its `[image]` part, no question form and `main`'s older tool card,
   *  and keeps its own place for a Send. */
  olderDispatch = false;
  /** The web under test predates event rows, which came with f048df29, so it draws an event frame
   *  or an Oh My Pi Envoy card as a person's row, its source heading first. */
  predatesEventRows = false;
  /** This view's reports are `main`'s drawing for the head's view to be judged against
   *  (`--main-web`, main's view): each phase's report keeps every row its page drew, and each
   *  compaction case's own row is found by its frame (`frameCompactions`). */
  recordsReference = false;
  /** `main`'s view of the same sessions, beside this one (`--main-web`): it opens each session
   *  once this page has opened it, and `clearCapture` clears its capture with this page's; a
   *  navigation of either page clears that page's own capture alone. */
  beside: ConversationPage | undefined;
  /** On `main`'s view, each report its phases recorded: the drawing the head's view is judged
   *  against, which the run writes for a person to read. */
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
    // The support probe reads no frames: its answer's status, and whether its request sent the
    // probe header, join `historyProbeResponses`, and none of the request's other headers is kept.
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

  /** The address of each history probe this document sent that has no answer and no failure yet. */
  historyProbesInFlight(): string[] {
    return [...this.probesInFlight].map((request) => request.url());
  }

  /** Whether `address` is this page's history support probe for the session it shows: the web
   *  app's own `before=probe` read of `/stream/history`, the one that answers 409 for a session
   *  with no history responder. */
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

  /**
   * Answers each history page the thread reads (`/stream/history?before=<cursor>`, not the probe)
   * from the driver's own fetch of it, and captures the page from those bytes before the thread
   * gets them: its frames join the capture, so a row drawn from a page is checked against the
   * frame that drew it. Chromium can report a fetch the thread read to its end as aborted and then
   * keep no body for the page's `Response`, so a capture read from that response can lose a page
   * the thread drew.
   */
  async routeHistoryPages(): Promise<void> {
    await this.page.route(
      (url) => historyPageSession(url, this.url) !== undefined,
      (route) => this.answerHistoryPage(route)
    );
  }

  /** Captures the history page `route` reads (`capturePage`) and answers the thread with it. The
   *  thread may have dropped its read meanwhile (a reload, or its own abort), which leaves the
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

  /** Records a history page of `session` that `document` read, as a viewer reads its body
   *  (`readAgentStreamHistoryPage`), or undefined where the body is no history page of that
   *  session. */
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

  /** Wait for this document's first replay with at least one frame. */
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

  /**
   * Press the thread's own "Load earlier turns" once the thread enables it, then wait for the
   * history page that press read and for the thread to draw more rows. Answers whether the page
   * names an older one, or `undefined` where the thread shows no enabled control within 15 s.
   */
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
      // A page whose turns the thread already holds draws no new row: the wait then just ends.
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

  /**
   * Send `message` from the composer, in Dispatch's Send mode or as an Aside (`mode`), and watch
   * the rows drawn while it is pending. The watch puts the reader in older history by default, or
   * inside the pending Send itself (`inside-send`). With `held`, the page is given no answer
   * (`holdSendAnswer`), and Dispatch's answer is the one the driver read. With `picture`, the
   * composer attaches it after the words, and the Send's body is what the composer writes then
   * (`attachPicture`).
   */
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
    await this.page.getByRole("combobox", { name: "Delivery mode" }).selectOption(mode);
    const box = composer.locator("textarea");
    await box.fill(message);
    const written =
      picture === undefined ? message : await this.attachPicture(composer, box, message, picture);
    const url = `${this.url}/api/v1/agents/${encodeURIComponent(this.session)}/messages`;
    await this.page.getByTestId("agent-thread").evaluate(
      (viewport, { url, reader }) => {
        const host = window as SendWatchWindow;
        host.__liveConversationSendWatch?.stop();
        // Earlier Sends keep their local keys after the session takes them.
        const existing = new Set(
          Array.from(viewport.querySelectorAll('[data-message-id^="send:"]'), (row) =>
            row.getAttribute("data-message-id")
          )
        );
        // The key a row names its message by: a Send's stored message once known, else its own id.
        const keyOf = (row: Element) =>
          row.getAttribute("data-dispatch-turn") ?? row.getAttribute("data-message-id") ?? "";
        // The observer's records numbered as it is handed them (`SendOrder`), after the rows the
        // thread drew before the press.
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
        // The viewport reserves old scroll range outside the transcript's content wrapper.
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
            // The Send's top in the scroller's own coordinates, and how far below it the reader
            // can stand before the Send's bottom or the live end. Stand halfway there.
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
            // A short tail can clamp a near-Send target to the live end rather than scroll up.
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
          // Read the place a frame later, after the page has handled the scroll.
          requestAnimationFrame(() => {
            // A window that ended before this frame gets no baseline.
            if (stopped || windowNow() !== at) return;
            const fromEnd = end() - viewport.scrollTop;
            // A reader within 1px of the live end is not scrolled up.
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
        // The reader's place in the current window, or nulls before its baseline is set.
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
        // A frame callback runs before that frame's layout and resize observers. A task posted from
        // the second frame's callback runs once that frame's rendering update has finished.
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
        // The rows one batch added, each with the number of the record that first added it.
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
          // Checked only against a place the reader had settled into before these rows came. This
          // callback runs before the page's resize observer can hold the reader's place, so read
          // the place after the second frame's layout, and only in the window the rows came in.
          if (rows.length > 0 && anchors[at] !== null) {
            const sample = afterLayout().then(() => {
              if (windowNow() !== at) return;
              const settled = place();
              for (const insertion of rows) Object.assign(insertion, settled);
            });
            samples.add(sample);
            void sample.then(() => samples.delete(sample));
          }
          // The rows drawn with the Send were recorded before the reader moved.
          if (drawn) placeReader("before-land");
        };
        // Once the batch's rows were handled as above: the batch that first drew the Send, and the
        // first record that set its `data-dispatch-turn` to a stored message (`SendOrder`). It
        // reads the DOM and moves nothing.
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
            // A record holds the replaced value alone: the value it set is the one the row's next
            // record in this batch replaced, or, for its last, the row's value now.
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
        // Every record gets its number before the rows' handling, which ends at once for a batch
        // that adds no row, such as one of `data-dispatch-turn` changes alone.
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
        // After the land the page takes the reader to the live end by design; place them again.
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
          samples,
          afterLayout,
          place,
          binding: (id, held) => {
            if (record.sendId === null) return null;
            const shown = viewport.querySelector(
              `[data-message-id="${CSS.escape(record.sendId)}"]`
            );
            if (shown?.getAttribute("data-dispatch-turn") !== `dispatch:${id}`) return null;
            // A write still out keeps the row's controls (`data-send-held`): no binding yet.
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
            // Rows drawn before the stop whose callback has not run yet are recorded too.
            onRows(observer.takeRecords());
            observer.disconnect();
            viewport.removeEventListener("scroll", onScroll);
            window.fetch = pageFetch;
          },
        };
        host.__liveConversationSendWatch = state;
        // `data-dispatch-turn` changes, with the value each replaced, feed only `SendOrder`.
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
        // An earlier Send's POST to this session, retried, must not stand for this one.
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
      // The scenario ends only a stored Send's watch. A failed cleanup must not hide this error.
      await this.endSendWatch().catch(() => {});
      throw error;
    }
  }

  /**
   * Attaches `picture` through the composer's file input after `words`, and answers the draft once
   * the upload has landed in it: `words`, a space, and the picture's line the composer appends,
   * `![<caption>](dispatch://agent/<session>/artifact/<slug>@v<n>)` (`uploadedFileText`,
   * packages/dispatch/web/src/features/artifacts/ArtifactUpload.tsx).
   */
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

  /** Send `message` as `send` does by default, and end its watch once Dispatch stored it, for a
   *  Send whose watch no check reads. */
  async sendAndEndWatch(message: string): Promise<StoredSend> {
    const stored = await this.send(message);
    await this.endSendWatch();
    return stored;
  }

  /**
   * Holds the page's next POST of a Send whose body is `body`: the driver makes the request to
   * Dispatch itself and keeps the answer from the page, and any retry of it under its key is held
   * unsent, so the write stays out while the session takes the message.
   */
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

  /**
   * Waits for the running Send watch's Send to bind to stored message `id` (`SendBinding`): its
   * row names the message, and, unless `held`, no write of it is still out. The watch keeps
   * running.
   */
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

  /** The keys of the takes this page keeps for session `session` (`sendTakes` in the web app):
   *  the stored messages it saw the session take, by their Dispatch ids. */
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
          } catch {
            // Not a record of takes.
          }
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
      // Record no more rows, then let every recorded row's place be read.
      state.stop();
      await Promise.all(state.samples);
      // A resize or frame callback queued after the last insertion can still move the reader.
      await state.afterLayout();
      const finalPlace = state.place();
      // Where each recorded row's record stands against `SendOrder.turn`.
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

  /**
   * The running Send watch: how many rows it has recorded, whether the reader settled into a place
   * after Dispatch accepted the Send, and whether a row recorded from index `from` on was drawn
   * above the Send and checked against the reader's place. The watch keeps running.
   */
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

  /**
   * Watch the thread's rows from now until this document ends: at each change of them (a row
   * added, removed or renamed, or its words changed), the page reads every drawn row's id and
   * words in the same task and hands them over, and the watch records which rows held each of
   * `markers` then (`noteWatchedRows`). `endRowWatch` answers what the watch saw.
   */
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

  /** The watch `watchRows` started, which it ends here, or undefined where none ran. */
  endRowWatch(): RowWatch | undefined {
    const watch = this.rowWatch;
    this.rowWatch = undefined;
    return watch;
  }

  /**
   * Press the live view's own Stop on the running turn, the turn frame of the highest `seq` the
   * page's socket carried, and wait for the page to say that turn stopped.
   */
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

  /**
   * Pick another model in the live view's own model picker, a Haiku where it offers one, and wait
   * for Dispatch to store the `/model` line the pick sends. False where the page shows no picker,
   * or one with no other model, within 15 s.
   */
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

  /**
   * The thread's rows in its order, each with its folds open: each reasoning part's, each event's,
   * a notice's among them, whose words the view draws only while its fold is open, and where the
   * read reads calls (`expandTools`) each call's. What an event's closed fold drew of its body,
   * none for a notice, is kept as its row's `foldedBody`, from the first read that found it
   * closed. A member of a folded run keeps its turn's element and id while hidden, so it is read in
   * its place, by its id, with its run left folded and none of its folds waited on, unless the read
   * reads calls or a case's event (`eventIds`), which a run can hide: it opens the runs first.
   * Once "Load earlier turns" has added pages to more than a replay of turns, the thread draws
   * only the turns around the reader and holds every other one in its place undrawn; each such
   * turn is scrolled into view, read once it has drawn there, and never read as a row while held.
   * A held turn that does not draw, or that draws away from its placeholder's place among the
   * thread's turns, fails the read with its id. Its folds open with a click in the page, and so do
   * those of a drawn turn whose fold the read opens is still closed, as a turn the window drew
   * after the browser's clicks looked, and every event's: before each click the read makes the
   * checks Playwright waits on before its own click, that the fold is visible, is enabled and
   * takes the pointer, and a fold that still fails one at the read's bound fails the read with its
   * turn's id and that check. Such a turn is read once each picture it draws has loaded or failed,
   * and one still loading at the read's bound fails the read with its id.
   */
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
                  // A to-do update's row and a subagent start's rows (packages/dispatch/web/src/
                  // features/agent-view/parts/activity-rows.tsx) have no header: their line names
                  // the call in the first span of its lead and says what it did after that, and the
                  // call's result opens under the row's own `result` control.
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
                  // What the call is and its title: the header's first two spans, after the kind's
                  // glyph.
                  const [name, title] = Array.from(header.querySelectorAll(":scope > span"));
                  return {
                    callId: card.getAttribute("data-tool-call-id"),
                    args: visibleText(card.querySelector('[data-slot="tool-fallback-args"] pre')),
                    name: visibleText(name ?? null),
                    title: visibleText(title ?? null),
                    output: visibleText(
                      card.querySelector('[data-testid="agent-tool-result"]') ??
                        card.querySelector('[data-testid="agent-terminal"] pre')
                    ),
                    // An answered question's form, as `FormWords` in packages/dispatch/web/src/
                    // features/agent-view/parts/tool-parts.tsx draws it in the opened card: each
                    // question a paragraph, its choices the list after it. The answer is a `pre`.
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
          // A turn the window holds undrawn (`ThreadWindow`, packages/dispatch/web/src/features/
          // agent-view/thread-window.tsx): an empty element under the turn's key, at the height
          // the turn takes, hidden from assistive technology.
          const held = (node: Element) =>
            node.getAttribute("aria-hidden") === "true" && node.childElementCount === 0;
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
          // Each fold of drawn turn `node` that the read opens and that is still closed, and its
          // event's (`event`) among them.
          const closedFolds = (node: Element) => {
            const all = Array.from(node.querySelectorAll(folds)).filter(
              (fold) => openRuns || fold.closest(inFoldedRun) === null
            );
            return { event: all.find((fold) => fold.matches(eventFold)) ?? null, all };
          };
          // Whether drawn turn `node` holds a member of a run still folded where the read opens
          // runs: it is read once its run, whose fold can stand in an earlier turn, has opened.
          const runFolded = (node: Element) => openRuns && node.querySelector(inFoldedRun) !== null;
          const opening = turns().filter(
            ({ node }) => held(node) || node.getClientRects().length > 0
          );
          const order = opening.map(({ key }) => key);
          const places = new Map(order.map((key, index) => [key, index]));
          const rows = new Map<string, Row>();
          const pending = new Set<string>();
          for (const { key, node } of opening) {
            if (held(node) || runFolded(node) || closedFolds(node).all.length > 0) {
              pending.add(key);
            } else {
              rows.set(key, rowOf(node));
            }
          }
          const previews: [string, string][] = [];
          if (pending.size === 0) {
            return { kind: "read" as const, order, rows: [...rows], previews };
          }
          // A fold's state is its turn's own and goes when the window lets the turn go, so each
          // read opens every held turn's folds again, and those of a turn the window drew after
          // `#openFolds` looked. They open here, in the page, the folds `#openFolds` opens with
          // the browser's clicks, which on every held turn of a long thread would outlast an
          // observation's bound. So before each click it makes the checks Playwright waits on
          // before its own: the fold has a box, is enabled, and is what the pointer finds at its
          // centre once scrolled into view, first as little as that takes and then centred, as
          // Playwright scrolls again where something covers the fold. Answers the check it fails,
          // and a later pass clicks the fold once it passes them.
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
          // Whether turn `node` draws a picture that still loads: its `img` neither loaded nor
          // failed, or its bytes still on their way, where `ImageGenerating` (packages/dispatch/
          // web/src/features/agent-view/parts/image.tsx) says so to a screen reader alone; its
          // failed state shows words of its own instead and loads no further.
          const picturesLoading = (node: Element) =>
            node.querySelector('[data-slot="image-preview-loading"]') !== null ||
            Array.from(node.querySelectorAll('[data-slot="image-generating"]')).some(
              (slot) => slot.querySelector(".sr-only") !== null
            );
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
                // A turn this pass found still loading a picture.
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
                  // A turn the window let go as a fold's check scrolled: the next pass reads it.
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
                    // The window draws a picture again from its cached bytes each time it draws
                    // the turn, and the picture loads a moment later: a reader sees it then. Each
                    // pass looks at the element the window draws the turn as now, so a turn it
                    // let go and drew again waits on its new element's pictures.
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
          drawMs: WINDOWED_TURN_DRAW_MS,
          ms: budget.remaining(),
          openRuns: expandTools || eventIds.size > 0,
          openTools: expandTools,
        },
        { timeout: budget.remaining() }
      );
      // The thread lost a turn under the read: read it again as it stands now.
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
          `The thread's turn ${read.id} did not draw within ${WINDOWED_TURN_DRAW_MS} ms of being scrolled into view`
        );
      }
      if (read.kind === "misplaced") {
        throw new Error(
          `The thread's turn ${read.id} drew away from the place its placeholder held among the thread's turns`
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

  /** Open with the browser's clicks, all on one deadline, the folded runs where the read reads a
   *  call or a case's event, either of which a run can hide, then each collapsed fold of a call
   *  where it reads calls. Every event's fold opens in the page instead (`rows`), once the read
   *  has taken what that fold draws while closed. */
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
    // A finished reasoning part draws its words only while its toggle is open. A web that never
    // folds one draws no toggle, so there is none to open.
    const foldedReasoning = thread
      .getByTestId("agent-reasoning-toggle")
      .and(thread.locator('[aria-expanded="false"]'));
    await openEach(foldedReasoning, budget);
  }
}

/** How long one click of a fold's toggle may wait for its target before the fold is counted again. */
const FOLD_CLICK_MS = 1_000;

/**
 * Clicks the first of `folded` while any is on the page, on `budget`'s deadline. A toggle can leave
 * the page between the count and the click, as the thread draws a row again or windows it out, and
 * a click whose target never comes would wait out the whole budget: so each click waits a second at
 * most, and a click that times out counts the folds again.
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
 * A page of a context of its own in `browser`, signed in as `person`, which reaches only `url`'s
 * origin (the test sessions talk to their model separately), its DOM traced until `finish` writes
 * the trace. Closing the page when `signal` aborts also cancels an in-flight Playwright wait.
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

/**
 * Runs `run` on a page of this proof's Dispatch at `url`, tracing it to `trace`, and, with
 * `beside`, on `main`'s view of the same sessions at `beside.url` beside it, traced to
 * `beside.trace` (`ConversationPage.beside`).
 */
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
