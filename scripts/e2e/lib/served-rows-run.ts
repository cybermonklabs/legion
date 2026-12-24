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
  readonly facts: Record<string, unknown> = {};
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
    readonly viaDispatchProxy = true
  ) {}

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

  async view(session: Session, options: ViewOptions = {}): Promise<LiveView> {
    const view = new LiveView(this.browser, this.stack, this.record, this.dir);
    this.views.push(view);
    await view.open(session.id, options);
    return view;
  }

  async page(): Promise<Page> {
    const page = await this.browser.newPage();
    this.pages.push(page);
    return page;
  }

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
    await waitFor("the anchor's turn to end", () => session.turnsEnded() >= 1, 60_000, 100);
    return { session, view };
  }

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
      const mcpLogs = join(session.home, ".cache", "claude-cli-nodejs");
      if (existsSync(mcpLogs)) cpSync(mcpLogs, join(keep, "claude-cli-logs"), { recursive: true });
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

export function keepTranscript(path: string, to: string): void {
  chmodSync(path, statSync(path).mode | 0o400);
  copyFileSync(path, to);
}
