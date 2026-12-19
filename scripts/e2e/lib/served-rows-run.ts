// What a served row runs with: the stack, the pin, the Messages stand-in, the store proxy,
// Dispatch's records and the browser, and the sessions, live views and other pages it opens, which
// the run ends and keeps the evidence of once the row is over.
import { copyFileSync, cpSync, existsSync, mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import type {
  BrowserContext,
  Page,
} from "../../../packages/dispatch/node_modules/@playwright/test";
import type { Provider } from "./served-rows-provider";
import { Session, type SessionOptions } from "./served-rows-session";
import { type RunRecord, type Stack, token, waitFor } from "./served-rows-stack";
import type { StoreProxy } from "./served-rows-store";
import { type Dispatch, LiveView, type ViewOptions } from "./served-rows-view";

export class RowContext {
  /** The values the row was judged on, which the report keeps beside its verdict. */
  readonly facts: Record<string, unknown> = {};
  private readonly sessions: Session[] = [];
  private readonly views: LiveView[] = [];
  private readonly pages: Page[] = [];

  constructor(
    readonly stack: Stack,
    readonly pin: string,
    readonly row: string,
    readonly dir: string,
    readonly record: RunRecord,
    readonly provider: Provider,
    readonly store: StoreProxy,
    readonly dispatch: Dispatch,
    private readonly browser: BrowserContext,
    // Whether each session reaches Dispatch through a Dispatch proxy of its own (the default), or
    // directly (--no-dispatch-proxy).
    readonly viaDispatchProxy = true
  ) {}

  /** A fresh session on the row's pin, launched, live at the listener and listed by Dispatch. */
  async session(options: Omit<SessionOptions, "pin"> = {}): Promise<Session> {
    const session = new Session(
      this.stack,
      this.store,
      this.record,
      { pin: this.pin, ...options },
      this.dir,
      this.viaDispatchProxy
    );
    this.sessions.push(session);
    await session.dispatchProxy?.start();
    session.prepare(this.provider.url);
    session.launch();
    await session.registered();
    await waitFor(
      `Dispatch to list session ${session.id}`,
      () => this.dispatch.lists(session.id),
      120_000,
      500
    );
    this.record.emit({
      kind: "session-ready",
      row: this.row,
      pin: this.pin,
      session: session.id,
      claude: session.claude(),
      plugin: session.plugin(),
    });
    return session;
  }

  /** The live view of `session`, open in a page of its own. */
  async view(session: Session, options: ViewOptions = {}): Promise<LiveView> {
    const view = new LiveView(this.browser, this.stack, this.record, this.dir);
    this.views.push(view);
    await view.open(session.id, options);
    return view;
  }

  /** A page of its own as the person, beside the live views: Dispatch's other surfaces read a
   *  Send there (served-rows-held-kit.ts, the card and the Inbox thread). */
  async page(): Promise<Page> {
    const page = await this.browser.newPage();
    this.pages.push(page);
    return page;
  }

  /** A fresh session and its live view, with an anchor Send answered, drawn and written, so its
   *  transcript exists and its turn is over. Main's Dispatch keeps no write receipts, so on main's
   *  stack the anchor's draw and its turn's end say so alone. */
  async anchored(
    options: Omit<SessionOptions, "pin"> = {},
    viewOptions: ViewOptions = {}
  ): Promise<{ session: Session; view: LiveView }> {
    const session = await this.session(options);
    const view = await this.view(session, viewOptions);
    const anchor = token("anchor");
    const sent = await view.send(`Served rows anchor: reply with ${anchor}.`);
    await this.answeredAndDrawn(view, anchor);
    if (!this.stack.mainStack)
      await waitFor(
        "the anchor to read written",
        async () => (await this.dispatch.latest(sent.id))?.write_receipt === "written",
        60_000,
        250
      );
    // Claude Code ends a turn only after its Stop hooks, seconds after the answer is written; a
    // row that freezes it before then holds the bridge in that turn, and nothing is handed over.
    await waitFor("the anchor's turn to end", () => session.turnsEnded() >= 1, 60_000, 100);
    return { session, view };
  }

  /** Waits until the stand-in has answered the conversation request carrying `token` and the
   *  view has drawn that answer, and gives both times. */
  async answeredAndDrawn(
    view: LiveView,
    token: string,
    capMs = 90_000
  ): Promise<{ answeredAt: number; drawnAt: number }> {
    return waitFor(
      `the answer to ${token} to be drawn`,
      async () => {
        const answeredAt = this.provider
          .carrying(token)
          .find((request) => request.answeredAt !== undefined)?.answeredAt;
        const drawnAt = await view.drawn(token);
        return answeredAt !== undefined && drawnAt !== undefined
          ? { answeredAt, drawnAt }
          : undefined;
      },
      capMs,
      100
    );
  }

  /** Ends every view and session of the row and keeps their records: each session's journal (file
   *  and store row), transcript, plugin data and the facts. */
  async finish(): Promise<void> {
    for (const view of this.views) await view.close().catch(() => {});
    for (const page of this.pages) await page.close().catch(() => {});
    this.store.set("pass");
    for (const session of this.sessions) {
      await session.close().catch(() => {});
      session.dispatchProxy?.stop();
      const keep = join(this.dir, `session-${session.id}`);
      mkdirSync(keep, { recursive: true });
      if (existsSync(session.journalPath)) {
        cpSync(join(session.config, "legion-bridge"), join(keep, "journal"), { recursive: true });
      }
      writeFileSync(
        join(keep, "journal-store.jsonl"),
        (await session.journalStore()).map((row) => JSON.stringify(row)).join("\n"),
        { flag: "w" }
      );
      const transcript = session.transcriptPath;
      if (transcript) copyFileSync(transcript, join(keep, "transcript.jsonl"));
      if (existsSync(session.pluginData))
        cpSync(session.pluginData, join(keep, "plugin-data"), { recursive: true });
      const seams = join(session.seamDir, "seams.jsonl");
      if (existsSync(seams)) copyFileSync(seams, join(keep, "seams.jsonl"));
      // Claude Code keeps each MCP server's stderr, the claude-envoy plugin's among them, here.
      const mcpLogs = join(session.home, ".cache", "claude-cli-nodejs");
      if (existsSync(mcpLogs)) cpSync(mcpLogs, join(keep, "claude-cli-logs"), { recursive: true });
    }
    writeFileSync(join(this.dir, "facts.json"), `${JSON.stringify(this.facts, null, 2)}\n`);
  }
}
