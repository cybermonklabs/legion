import assert from "node:assert/strict";
import { isDeepStrictEqual } from "node:util";
import { connect } from "nats";
import type { ConversationPage } from "./live-conversation-browser";
import { type Fields, fields, render, text, waitFor } from "./live-conversation-runtime";
import { type Call, type Choice, type Control, denialReason, historyTurns, person } from "./live-requests-fixtures";
import type { HostSession, NativeRequest, Run } from "./live-requests-host";

export type Target = { request_id: string; turn_id: string };
export type Finding =
  | "native verdict" | "own decision" | "unconsumed input" | "shown input" | "decider"
  | "history decider" | "scope refusal" | "fresh request" | "replacement unchanged" | "no controls" | "bridge refusal";
export const detects: Record<Control, Finding[]> = {
  withheld: ["native verdict"], "family-skipped": ["native verdict"],
  "stdin-reused": ["own decision", "unconsumed input"], "input-mismatch": ["shown input"],
  "codex-credit-last-attempt": ["decider"], "history-without-attribution": ["history decider"],
  "forbidden-without-send-check": ["scope refusal"], "repeat-reused": ["fresh request"],
  "pane-guard-removed": ["replacement unchanged"], "compat-controls-shown": ["no controls"],
  "compat-bridge-waits": ["bridge refusal"],
};

async function post(url: string, body: Fields, token?: string) {
  const response = await fetch(url, {
    method: "POST", redirect: "error", signal: AbortSignal.timeout(15_000),
    headers: {
      "Content-Type": "application/json", "Idempotency-Key": crypto.randomUUID(),
      ...(token ? { Authorization: `Bearer ${token}` } : { "X-Dispatch-User": person }),
    },
    body: JSON.stringify(body),
  });
  return { status: response.status, body: fields(await response.json()), challenge: response.headers.get("www-authenticate") };
}

export async function callers(origin: string) {
  const issue = async (scopes: string[]) => {
    const issued = await post(`${origin}/api/v1/me/agent-tokens`, { name: `approval-${crypto.randomUUID()}`, scopes });
    assert.equal(issued.status, 201, "Cannot mint local test credential");
    assert.deepEqual(issued.body.scopes, scopes);
    const token = text(issued.body.token);
    assert(token, "Dispatch did not return a personal token");
    return token;
  };
  return { read: await issue(["read"]), empty: await issue([]) };
}

export class BrowserProof {
  readonly failures: Finding[] = [];
  readonly traffic: Fields[] = [];
  readonly seen: string[] = [];
  private readonly endpoint: string;
  private readonly buttonPath: string;

  constructor(readonly run: Run, readonly view: ConversationPage, readonly session: HostSession) {
    this.endpoint = `${view.url}/api/v2/agents/${session.session}/tool-approvals`;
    this.buttonPath = `${view.url}/api/v1/agents/${session.session}/tool-approvals`;
  }

  check(finding: Finding, condition: boolean, evidence: unknown) {
    this.run.record({ assertion: finding, ok: condition, evidence });
    if (condition) return;
    const control = this.run.fixture.test.control;
    assert(control && detects[control].includes(finding), `${finding}: ${render(evidence)}`);
    this.failures.push(finding);
  }

  async watch() {
    const bus = await connect({ servers: this.run.rig.stack.nats, reconnect: false });
    bus.subscribe(`agentstream.${this.session.session}.control`, {
      callback: (error, message) => {
        if (error) throw error;
        const data = fields(message.json());
        if (data.type === "tool-approval") {
          this.traffic.push(data);
          this.run.record({ control: data });
        }
      },
    });
    await bus.flush();
    return bus;
  }

  async open() {
    const { fixture } = this.run;
    const page = this.view.page;
    await page.addInitScript(() => {
      const counts = { prompts: 0 };
      Object.assign(window, { liveRequestStats: counts });
      new MutationObserver(() => {
        if (document.querySelector('[data-approval-id] button')) counts.prompts++;
      }).observe(document, { childList: true, subtree: true });
    });
    if (fixture.test.control === "compat-controls-shown") {
      // Add the new protocol's pending field to the old tool part. Let the real
      // web build render the controls, rather than inserting buttons into the DOM.
      const call = fixture.calls[0];
      assert(call);
      await page.addInitScript(({ id, input }) => {
        // Keep Playwright's original socket and raw frame recorder intact.
        const original = WebSocket;
        window.WebSocket = class extends original {
          constructor(url: string | URL, protocols?: string | string[]) {
            super(url, protocols);
            if (new URL(this.url).pathname !== "/ws/live") return;
            this.addEventListener("message", (message) => {
              const data = JSON.parse(message.data, (_key, value) => {
                if (value?.toolCallId === id && value.toolName) {
                  value.approvals = [{ id: "old-control", turnId: "old-turn", toolCallId: id,
                    toolName: value.toolName, input, state: "pending" }];
                }
                return value;
              });
              Object.defineProperty(message, "data", { value: JSON.stringify(data) });
            });
          }
        };
      }, { id: call.id, input: call.input });
    }
    await this.view.open(this.session.session);
    await this.view.replayed();
  }

  async noControls(call: Call) {
    const page = this.view.page;
    await waitFor("old or automatic tool in the real conversation", async () =>
      this.view.frames.find(({ frame }) => render(frame).includes(call.id)));
    if (this.run.fixture.test.control === "compat-controls-shown") {
      await page.locator('[data-approval-id="old-control"]').getByRole("button", { name: "Approve" }).waitFor();
    }
    const prompts = await page.evaluate(() =>
      (window as Window & { liveRequestStats?: { prompts: number } }).liveRequestStats?.prompts);
    assert.notEqual(prompts, undefined);
    const buttons = await page.getByTestId("agent-thread").getByRole("button", { name: /^(Approve|Deny)$/u }).count();
    this.check("no controls", buttons === 0 && prompts === 0, { buttons, prompts });
  }

  row(target: Target) {
    return this.view.page.locator(`[data-approval-id=${JSON.stringify(target.request_id)}]`);
  }

  async target(call: Call, native: NativeRequest): Promise<Target> {
    const page = this.view.page;
    const section = page.locator(`[data-approval-id][data-tool-call-id=${JSON.stringify(native.toolCallId)}]`)
      .filter({ has: page.getByRole("button", { name: "Approve", exact: true }) });
    await section.waitFor();
    const request_id = await section.getAttribute("data-approval-id");
    const turn_id = await section.getAttribute("data-turn-id");
    assert(request_id && turn_id);
    if (native.approvalId) assert.equal(request_id, native.approvalId);
    if (native.turnId) assert.equal(turn_id, native.turnId);
    assert(!this.seen.includes(request_id), "Browser reused a settled request");
    this.seen.push(request_id);
    const name = await section.getByTestId("agent-approval-tool").innerText();
    assert.equal(name, native.tool);
    assert.equal(name, call.name);
    const input = section.getByTestId("agent-approval-input");
    if (this.run.fixture.test.control === "input-mismatch") {
      await input.evaluate((pre) => { pre.textContent = JSON.stringify({ path: "other-request" }); });
    }
    const shown = JSON.parse(await input.innerText());
    this.check("shown input", isDeepStrictEqual(shown, native.input), { request_id, turn_id, native, shown });
    for (const name of ["Approve", "Deny"]) {
      const button = section.getByRole("button", { name, exact: true });
      assert((await button.isVisible()) && (await button.isEnabled()), `${name} not actionable`);
    }
    assert.equal(await section.getByRole("textbox").count(), Number(this.run.fixture.test.host === "bridge"));
    return { request_id, turn_id };
  }

  async click(target: Target, choice: Choice) {
    const { page } = this.view;
    const row = this.row(target);
    const reason = choice === "deny" && this.run.fixture.test.host === "bridge" ? denialReason : undefined;
    if (reason) await row.getByLabel(/Reason for denial/u).fill(reason);
    const [response] = await Promise.all([
      page.waitForResponse((result) => result.url() === this.buttonPath && result.request().method() === "POST"),
      row.getByRole("button", { name: choice === "approve" ? "Approve" : "Deny", exact: true }).click(),
    ]);
    const body = response.request().postDataJSON();
    assert.deepEqual(body, { ...target, decision: choice, ...(reason && { reason }) });
    const receipt = fields(await response.json());
    this.run.record({ body, http: response.status(), receipt });
    assert.equal(response.status(), 200);
    return receipt.outcome;
  }

  async forbidden(target: Target, token: string, readOnly: boolean) {
    const result = await post(this.endpoint, { ...target, decision: "approve" }, token);
    this.run.record({ target, result, readOnly });
    const code = readOnly ? "READ_ONLY_TOKEN" : "OAUTH_SCOPE_REQUIRED";
    if (result.status === 403) {
      assert.equal(result.body.code, code);
      if (!readOnly) assert.match(result.challenge ?? "", /person/u);
      return true;
    }
    assert(!readOnly && result.status === 200 && result.body.outcome === "submitted");
    return false;
  }

  async late(target: Target, choice: Choice) {
    const result = await post(this.endpoint, { ...target, decision: choice });
    this.run.record({ late: target, choice, result });
    assert.equal(result.status, 200);
    assert(result.body.outcome === "refused" || result.body.outcome === "unavailable");
  }

  async settled(call: Call, target: Target, where: "live" | "reload" | "history") {
    const row = this.row(target);
    const result = row.getByTestId("agent-approval-outcome");
    await result.waitFor();
    // Codex resolves the wire request before emitting the native outcome.
    // Neither that notification nor a submitted HTTP write is a final verdict.
    await waitFor(`${where} native outcome`, async () =>
      /^(Approved|Denied|Cancelled)/u.test(await result.innerText()) || undefined, 15_000);
    const prefix = call.expected === "cancelled" ? "Cancelled" : call.expected === "approved" ? "Approved" : "Denied";
    const control = this.run.fixture.test.control;
    if (where === "history" && control === "history-without-attribution") {
      await result.evaluate((element, value) => { element.textContent = value; }, prefix);
    }
    if (where === "live" && control === "codex-credit-last-attempt") {
      assert((await result.innerText()).includes(person), "Mutant did not credit the held browser attempt");
    }
    const actual = (await result.innerText()).trim();
    const who = call.decider === "terminal" ? "in the terminal" :
      call.decider === "unrecorded" ? "(who decided: not recorded)" : `by ${person}`;
    const expected = call.expected === "cancelled" ? prefix : `${prefix} ${who}`;
    assert(actual.startsWith(prefix), `${where}: wrong result ${actual}`);
    this.check(where === "history" ? "history decider" : "decider", actual.split("\n")[0] === expected,
      { target, expected, actual, where });
    assert.equal(await row.getByRole("button").count(), 0);
    assert.equal(await row.getAttribute("data-turn-id"), target.turn_id);
  }

  async history(call: Call, target: Target) {
    await this.view.reload();
    await this.settled(call, target, "reload");
    for (let number = 1; number <= historyTurns; number++) {
      const from = this.view.frames.length;
      await this.session.send(`Earlier-turn proof ${number}`);
      await waitFor(`padding turn ${number}`, async () => {
        const frames = this.view.frames.slice(from);
        const reply = frames.findIndex(({ frame }) => render(frame).includes(`Page ${number}:`));
        return reply >= 0 && frames.slice(reply).some(({ frame }) => frame.kind === "turn" && frame.running === false) || undefined;
      });
    }
    await this.view.reload();
    const replay = this.view.frames.filter(({ mode }) => mode === "replay");
    assert(replay.length && replay.some(({ frame }) => render(frame).includes(`Page ${historyTurns}:`)));
    assert(!replay.some(({ frame }) => render(frame).includes(target.request_id)), "Target still present in initial replay");
    assert.equal(await this.row(target).count(), 0);
    for (let page = 1; page <= 5; page++) {
      const before = this.view.frames.length;
      const more = await this.view.loadEarlier();
      const rows = this.view.frames.slice(before).filter(({ mode }) => mode === "page");
      assert(rows.length, "Empty history page");
      const callRow = rows.find(({ frame }) =>
        frame.kind === "message" && render(frame.message).includes(target.request_id)
      );
      if (callRow) {
        const messageId = text(fields(callRow.frame.message).id);
        assert(messageId, "No native assistant message on the requested page");
        // A distant turn shows only a summary until the reader scrolls to it.
        await this.view.page.locator(`[data-message-id=${JSON.stringify(messageId)}]`).scrollIntoViewIfNeeded();
        this.run.record({ target, requestedPage: page, replayFrames: replay.length, historyFrames: rows.length });
        await this.settled(call, target, "history");
        return;
      }
      assert(more, "History ended before the target call");
    }
    throw new Error("Did not find the original approval in the requested history");
  }
}
