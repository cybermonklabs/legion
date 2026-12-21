// What a served row runs with: the stack, the pin, the Messages stand-in, the store proxy,
// Dispatch's records and the browser, and the sessions, live views and other pages it opens, which
// the run ends and keeps the evidence of once the row is over.
import {
  chmodSync,
  copyFileSync,
  cpSync,
  existsSync,
  mkdirSync,
  readFileSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { hostname } from "node:os";
import { basename, join } from "node:path";
import type {
  BrowserContext,
  Page,
} from "../../../packages/dispatch/node_modules/@playwright/test";
import type { Provider } from "./served-rows-provider";
import { Session, type SessionOptions } from "./served-rows-session";
import {
  type Hidden,
  pgUrl,
  privateIn,
  type RunRecord,
  type Screenshots,
  type ShownState,
  type Stack,
  token,
  waitFor,
  withoutPrivate,
} from "./served-rows-stack";
import type { StoreProxy } from "./served-rows-store";
import { type Dispatch, LiveView, type Showing, type ViewOptions } from "./served-rows-view";

export class RowContext {
  /** The values the row was judged on, which the report keeps beside its verdict. */
  readonly facts: Record<string, unknown> = {};
  /** The screenshot of each state the row took, or why it has none (`capture`). */
  readonly screenshots: Screenshots = {};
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

  /** Keeps a screenshot of `state` as `view` shows it, beside the row's facts. A capture that fails
   *  keeps why and throws nothing: the run fails a row that kept no screenshot of a state it names
   *  only once the row has run, so a row's own failed assertion stays its verdict. */
  async capture(view: LiveView, state: ShownState, showing: Showing): Promise<void> {
    try {
      const path = await view.capture(state, showing, this.hidden());
      this.screenshots[state] = { at: Date.now(), file: basename(path) };
    } catch (error) {
      const why = (error instanceof Error ? error.message : String(error)).split("\n")[0] ?? "";
      this.screenshots[state] = { at: Date.now(), error: why };
      this.record.emit({
        kind: "state-screenshot-failed",
        row: this.row,
        pin: this.pin,
        state,
        error: why,
      });
    }
    this.facts.screenshots = this.screenshots;
  }

  /** The values no screenshot may show, each named by what it is: the run's tokens, the session
   *  store's password, this machine's name and the run's own directory. */
  private hidden(): Hidden[] {
    return [
      {
        name: "the Dispatch agent token",
        value: readFileSync(this.stack.agentTokenFile, "utf8").trim(),
      },
      {
        name: "the Envoy listener token",
        value: readFileSync(this.stack.envoyTokenFile, "utf8").trim(),
      },
      {
        name: "the session store's password",
        value: decodeURIComponent(pgUrl(this.stack.storeDsn).password),
        password: true,
      },
      { name: "this machine's host name", value: hostname() },
      { name: "the run's work directory", value: this.stack.work },
    ];
  }

  /** Ends every view and session of the row and keeps their records: each session's journal (file
   *  and store row), transcript, plugin data, Claude Code's stdout where the session copies it, and
   *  the facts. */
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
      if (transcript) keepTranscript(transcript, join(keep, "transcript.jsonl"));
      if (existsSync(session.pluginData))
        cpSync(session.pluginData, join(keep, "plugin-data"), { recursive: true });
      const seams = join(session.seamDir, "seams.jsonl");
      if (existsSync(seams)) copyFileSync(seams, join(keep, "seams.jsonl"));
      // Claude Code keeps each MCP server's stderr, the claude-envoy plugin's among them, here.
      const mcpLogs = join(session.home, ".cache", "claude-cli-nodejs");
      if (existsSync(mcpLogs)) cpSync(mcpLogs, join(keep, "claude-cli-logs"), { recursive: true });
      // Claude Code's stdout names the session's directories, which lie in the run's work
      // directory, so it is kept only as the screenshots are: with what the run hides put out of
      // it, and checked to hold none of it (privateIn).
      if (existsSync(session.claudeStdoutPath)) {
        const hidden = this.hidden();
        const kept = withoutPrivate(readFileSync(session.claudeStdoutPath, "utf8"), hidden);
        const shown = privateIn(kept, hidden);
        if (shown.length === 0) writeFileSync(join(keep, "claude-stdout.jsonl"), kept);
        else
          this.record.emit({
            kind: "evidence-refused",
            row: this.row,
            pin: this.pin,
            file: "claude-stdout.jsonl",
            holds: shown,
          });
      }
    }
    writeFileSync(join(this.dir, "facts.json"), `${JSON.stringify(this.facts, null, 2)}\n`);
  }
}

/** Copies the session's transcript at `path` to the row's evidence at `to`. A row that kills a
 *  session nothing resumes may leave its transcript unreadable (`Session.unreadableTranscript`),
 *  so the copy gives its owner, this run, the read back first. */
export function keepTranscript(path: string, to: string): void {
  chmodSync(path, statSync(path).mode | 0o400);
  copyFileSync(path, to);
}
