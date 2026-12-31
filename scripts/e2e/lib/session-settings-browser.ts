import { createRequire } from "node:module";
import { LIVE_SOCKET_WEB_BUILD_PARAM } from "../../../packages/contracts/src/dispatch-api-limits";
import { readAgentReplay } from "./agent-replay";
import { currentNumber, PERSON, type Rig, until } from "./session-settings-common";

interface Locator {
  selectOption(value: string): Promise<unknown>;
  fill(value: string): Promise<void>;
  click(options?: { timeout?: number }): Promise<void>;
  press(key: string): Promise<void>;
  waitFor(options?: { state?: string; timeout?: number }): Promise<void>;
  allTextContents(): Promise<string[]>;
  getByRole(role: string, options?: { exact?: boolean; name?: string }): Locator;
  locator(selector: string): Locator;
}
interface Page {
  goto(url: string, options?: { waitUntil?: string }): Promise<unknown>;
  reload(options?: { waitUntil?: string }): Promise<unknown>;
  screenshot(options: { path: string; fullPage?: boolean }): Promise<unknown>;
  getByRole(role: string, options: { exact?: boolean; name: string }): Locator;
  getByTestId(id: string): Locator;
  evaluate<T, A>(fn: (arg: A) => T | Promise<T>, arg: A): Promise<T>;
  url(): string;
}

type PickerName = "Model" | "Thinking level";

export interface Header {
  readonly model: string | null;
  readonly modelPicker: boolean;
  readonly thinking: string | null;
  readonly thinkingPicker: boolean;
  readonly pickersDisabled: boolean;
  readonly status: string | null;
  readonly notice: string | null;
}

export function headerText(header: Header): string {
  return JSON.stringify({
    model: header.model,
    modelPicker: header.modelPicker,
    notice: header.notice,
    status: header.status,
    thinking: header.thinking,
    thinkingPicker: header.thinkingPicker,
  });
}

export class Browser {
  readonly #rig: Rig;
  readonly page: Page;
  readonly #close: () => Promise<void>;
  #session = "";

  private constructor(rig: Rig, page: Page, close: () => Promise<void>) {
    this.#rig = rig;
    this.page = page;
    this.#close = close;
  }

  static async open(rig: Rig): Promise<Browser> {
    const require = createRequire(
      new URL("../../../packages/dispatch/package.json", import.meta.url)
    );
    const { chromium } = require("@playwright/test");
    const browser = await chromium.launch({ executablePath: rig.chromium });
    const context = await browser.newContext({
      extraHTTPHeaders: { "X-Dispatch-User": PERSON },
      viewport: { height: 1000, width: 1280 },
    });
    const page: Page = await context.newPage();
    return new Browser(rig, page, () => browser.close());
  }

  close(): Promise<void> {
    return this.#close();
  }

  get session(): string {
    return this.#session;
  }

  async live(session: string): Promise<void> {
    this.#session = session;
    await this.page.goto(`${this.#rig.dispatchUrl}/agents/${encodeURIComponent(session)}/live`, {
      waitUntil: "domcontentloaded",
    });
    await this.page.getByTestId("agent-thread").waitFor({ timeout: 60_000 });
  }

  async reload(): Promise<void> {
    await this.page.reload({ waitUntil: "domcontentloaded" });
    await this.page.getByTestId("agent-thread").waitFor({ timeout: 60_000 });
  }

  async header(): Promise<Header> {
    return this.page.evaluate(() => {
      const find = (id: string) => document.querySelector(`[data-testid="${id}"]`);
      const words = (id: string) => find(id)?.textContent?.trim() ?? null;
      const modelPicker = find("agent-model-picker");
      const thinkingPicker = find("agent-thinking-picker");
      const held = (picker: Element | null) => picker?.getAttribute("aria-disabled") === "true";
      return {
        model: words("agent-session-model"),
        modelPicker: modelPicker !== null,
        notice: words("agent-settings-notice"),
        pickersDisabled: held(modelPicker) || held(thinkingPicker),
        status: words("agent-switch-status"),
        thinking: words("agent-session-thinking"),
        thinkingPicker: thinkingPicker !== null,
      };
    }, undefined);
  }

  async headerUntil(
    what: string,
    limitMs: number,
    wanted: (header: Header) => boolean
  ): Promise<{ header: Header; tookMs: number }> {
    const from = Date.now();
    let last: Header | undefined;
    const header = await until(
      `the header to show ${what}`,
      limitMs,
      async () => {
        last = await this.header();
        return wanted(last) ? last : undefined;
      },
      () => (last === undefined ? "nothing" : headerText(last))
    );
    return { header, tookMs: Date.now() - from };
  }

  async #open(name: PickerName): Promise<Locator> {
    await this.page.getByRole("combobox", { exact: true, name }).click();
    const list = this.page.getByRole("listbox", { exact: true, name });
    await list.waitFor({ timeout: 15_000 });
    return list;
  }

  async rows(name: PickerName): Promise<string[]> {
    const list = await this.#open(name);
    const rows = await list.getByRole("option").allTextContents();
    await list.press("Escape");
    await list.waitFor({ state: "hidden", timeout: 15_000 });
    return rows;
  }

  async modelsUntil(
    what: string,
    limitMs: number,
    wanted: (models: readonly string[], header: Header) => boolean
  ): Promise<string[]> {
    let last = "nothing";
    return until(
      `the Model list to offer ${what}`,
      limitMs,
      async () => {
        const header = await this.header();
        last = headerText(header);
        if (!header.modelPicker) return undefined;
        const models = await this.rows("Model");
        last = `${last} over [${models.join(", ")}]`;
        return wanted(models, header) ? models : undefined;
      },
      () => last
    );
  }

  async #pick(name: PickerName, value: string): Promise<void> {
    const list = await this.#open(name);
    await list.getByRole("option", { exact: true, name: value }).click();
  }

  async pickModel(model: string): Promise<void> {
    await this.#pick("Model", model);
  }

  async pickThinking(level: string): Promise<void> {
    await this.#pick("Thinking level", level);
  }

  async send(body: string): Promise<void> {
    await this.page.getByRole("combobox", { name: "Delivery mode" }).click();
    await this.page.getByRole("option", { exact: true, name: "Send" }).click();
    const composer = this.page.getByTestId("agent-composer");
    await composer.locator("textarea").fill(body);
    await composer.getByRole("button", { name: "Send" }).click({ timeout: 60_000 });
  }

  async sendRows(body: string): Promise<{ turns: number; held: number; cards: number }> {
    return this.page.evaluate((text) => {
      const count = (testId: string) =>
        Array.from(document.querySelectorAll(`[data-testid="${testId}"]`)).filter((row) =>
          row.textContent?.includes(text)
        ).length;
      return {
        turns: count("agent-message-user"),
        held: count("agent-send-held"),
        cards: count("agent-message-event"),
      };
    }, body);
  }

  async thread(): Promise<{
    mine: string[];
    others: { author: string; text: string }[];
    replies: string[];
    turnModels: string[];
  }> {
    return this.page.evaluate(() => {
      const all = (id: string) => Array.from(document.querySelectorAll(`[data-testid="${id}"]`));
      return {
        mine: all("agent-message-user").map((node) => node.textContent?.trim() ?? ""),
        others: all("agent-message-other").map((node) => ({
          author: node.querySelector("p")?.textContent?.trim() ?? "",
          text: node.textContent?.trim() ?? "",
        })),
        replies: all("agent-dispatch-reply").map((node) => node.textContent?.trim() ?? ""),
        turnModels: all("agent-message-model").map((node) => node.textContent?.trim() ?? ""),
      };
    }, undefined);
  }

  async replay(session: string): Promise<{ kind: string; seq: number; [key: string]: unknown }[]> {
    const socket = new URL("/ws/live", this.#rig.dispatchUrl);
    socket.protocol = socket.protocol === "https:" ? "wss:" : "ws:";
    socket.searchParams.set(LIVE_SOCKET_WEB_BUILD_PARAM, "dev");
    const replay = await this.page.evaluate(readAgentReplay, {
      emptyAfterMs: 5_000,
      sessionId: session,
      timeoutMs: 30_000,
      url: socket.href,
    });
    if (
      typeof replay !== "object" ||
      replay === null ||
      !("frames" in replay) ||
      !Array.isArray(replay.frames)
    ) {
      throw new Error(`the replay of ${session} holds no frames: ${JSON.stringify(replay)}`);
    }
    return replay.frames;
  }

  async shot(name: string): Promise<void> {
    const file = `${this.#rig.evidence}/checks/${String(currentNumber()).padStart(2, "0")}-${name}.png`;
    await this.page.screenshot({ fullPage: true, path: file }).catch(() => undefined);
  }
}
