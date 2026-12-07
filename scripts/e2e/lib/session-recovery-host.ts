import { closeSync, openSync, readdirSync, readFileSync, writeSync } from "node:fs";
import { join } from "node:path";
import type { Page } from "../../../packages/dispatch/node_modules/@playwright/test";
import { span, until as waitFor } from "../../../packages/test-fixtures/src/wait";

export interface OwnedProcess {
  pid: number;
  start: string;
}

export interface SessionProcess extends OwnedProcess {
  argv: string[];
  env: Record<string, string>;
  cwd: string;
}

export interface Attempt {
  attempt: number;
  state: string;
  accepted_as?: string | null;
  accepted_at?: string | null;
  write_receipt?: string | null;
  written_at?: string | null;
  // When Dispatch itself expired the attempt unconfirmed; cleared by a later host failure, stored
  // reply or native write.
  write_receipt_expired_at?: string | null;
  reply_id?: string | null;
  error?: string | null;
}

export interface Stored {
  id: string;
  author: { kind: string; id: string };
  in_reply_to: string | null;
  body: string;
  deliveries?: Attempt[];
}

// Bun supplies withResolvers; this program targets ES2022, whose lib has no named result type.
export interface Release {
  promise: Promise<void>;
  resolve: () => void;
}

export interface Gate {
  kind: "accept" | "reply";
  // A dropped request is answered 503 at its release and never reaches Dispatch.
  drop: boolean;
  id?: string;
  release: Release;
}

// The live view's row of the person's Send with Dispatch message id `id`. A stored row names the
// message in `data-message-id`; a Send this page sent keeps its local row key there and names the
// message in `data-dispatch-turn` (AgentThread's UserMessage), until the page is opened again.
export function sendRowSelector(id: string): string {
  return `[data-message-id="dispatch:${id}"], [data-dispatch-turn="dispatch:${id}"]`;
}

export interface HttpObservation {
  at: number;
  kind: "accept" | "recover" | "written" | "reply";
  // A dropped request was held, then answered 503 by the proxy and never forwarded.
  phase: "request" | "response" | "dropped";
  id: string;
  receipt: string | null;
  status?: number;
  // The code of Dispatch's refusal, on a response that is not 2xx.
  code?: string;
}

export interface RecoverySurface {
  evidence: string;
  dispatch: string;
  page: Page;
  emit: (record: object) => void;
  latest: (id: string) => Promise<Attempt>;
  getThread: (id: string) => Promise<{ message: Stored; replies: Stored[] }>;
  alive: (owned: OwnedProcess) => boolean;
  drained: (session: string) => Promise<boolean>;
}

export function requireCondition(condition: boolean, reason: string): void {
  if (!condition) throw new Error(reason);
}

export interface HostSetup extends RecoverySurface {
  host: "pi" | "cc";
  stack: string;
  initial: SessionProcess;
  session: string;
  listener: string;
  // `drop` defaults to true for a reply and to false for an accept.
  arm: (kind: Gate["kind"], drop?: boolean) => Gate;
  stopGroup: (owned: OwnedProcess, signal: "SIGTERM" | "SIGKILL") => Promise<void>;
  capture: (owned: OwnedProcess, host: "pi" | "cc") => SessionProcess;
  // The driver owns every long-lived descriptor and process, including replacements.
  launch: (
    initial: SessionProcess,
    argv: string[],
    host: "pi" | "cc"
  ) => { owned: OwnedProcess; input: string; output: string };
}

export interface NativeCounts {
  users: number;
  cards: number;
  kinds: Record<string, number>;
}

export interface HostProof extends HostSetup {
  readonly current: SessionProcess;
  transcriptFiles: () => string[];
  lastSeen: () => Promise<number>;
  gone: () => Promise<boolean>;
  start: (resume: boolean) => Promise<void>;
  open: () => Promise<void>;
  send: (body: string) => Promise<string>;
  counts: (token: string) => NativeCounts;
  requireUnwrittenRefusal: (
    id: string,
    token: string
  ) => Promise<NativeCounts & { receipt: Attempt }>;
  once: (id: string, token: string) => Promise<void>;
  expire: (id: string) => Promise<void>;
  stop: (signal: "SIGTERM" | "SIGKILL") => Promise<void>;
}

export function hostProof(setup: HostSetup): HostProof {
  const { host, stack, initial, evidence, dispatch, page, emit, latest, drained } = setup;
  let current = initial;
  const home = join(stack, "sessions", host);
  let input = join(home, "stdin");
  let session = setup.session;
  requireCondition(typeof session === "string" && session.length > 0, "missing real session ID");
  const transcriptFiles = (): string[] =>
    host === "pi"
      ? readdirSync(join(home, "sessions"))
          .filter((file) => file.endsWith(".jsonl"))
          .map((file) => join(home, "sessions", file))
      : readdirSync(join(home, "config/projects")).flatMap((directory) =>
          readdirSync(join(home, "config/projects", directory))
            .filter((file) => file.endsWith(".jsonl"))
            .map((file) => join(home, "config/projects", directory, file))
        );
  const rpc = (frame: object) => {
    const descriptor = openSync(input, "w");
    try {
      writeSync(descriptor, `${JSON.stringify(frame)}\n`);
    } finally {
      closeSync(descriptor);
    }
  };
  const registry = async () => {
    const answer = await fetch(`${setup.listener}/v1/registry/${session}`);
    return answer.ok && (await answer.json()).state === "live";
  };
  const lastSeen = async (): Promise<number> => {
    const answer = await fetch(`${setup.listener}/v1/registry/${session}`);
    requireCondition(answer.ok, "the heartbeat registry read failed");
    const row = await answer.json();
    requireCondition(
      row.state === "live" && Number.isFinite(row.last_seen),
      "the heartbeat registry read has no live registration time"
    );
    return row.last_seen;
  };
  const gone = async () => {
    const answer = await fetch(`${setup.listener}/v1/registry/${session}?include=unresponsive`);
    return answer.status === 404 && (await answer.json()).state === "gone";
  };
  const start = async (resume: boolean) => {
    const argv = [...initial.argv];
    const oldResume = argv.indexOf("--resume");
    if (oldResume >= 0) argv.splice(oldResume, 2);
    if (host === "cc") {
      const flag = argv.indexOf("--session-id");
      argv[flag] = resume ? "--resume" : "--session-id";
      if (!resume) session = crypto.randomUUID();
      argv[flag + 1] = session;
    } else if (resume) {
      const file = transcriptFiles().find((file) => file.endsWith(`_${session}.jsonl`));
      if (!file) throw new Error("missing the actual Oh My Pi resume file");
      argv.push("--resume", file);
    }
    const launched = setup.launch(initial, argv, host);
    input = launched.input;
    const { owned, output } = launched;
    const frames = () =>
      readFileSync(output, "utf8")
        .split("\n")
        .flatMap((line) => {
          try {
            return [JSON.parse(line)];
          } catch {
            return [];
          }
        });
    if (host === "pi") {
      rpc({ type: "get_state", id: "recovery-state" });
      await waitFor("the resumed Oh My Pi RPC state", () => {
        const answer = frames().find(
          (row) => row.type === "response" && row.id === "recovery-state"
        );
        if (!answer) return false;
        requireCondition(answer.success, "Oh My Pi refused the recovery state request");
        requireCondition(
          typeof answer.data?.sessionId === "string" &&
            (!resume || answer.data.sessionId === session),
          "Oh My Pi did not return the expected session ID"
        );
        session = answer.data.sessionId;
        return true;
      });
      if (!resume) {
        // Pi persists no empty session. Finish a distinct native turn before any tested Send.
        const bootstrap = `recovery-bootstrap-${crypto.randomUUID()}`;
        rpc({ type: "prompt", id: bootstrap, message: `${bootstrap}. Reply ok.` });
        await waitFor("the fresh Oh My Pi bootstrap to finish and persist", () => {
          if (!setup.alive(owned))
            throw new Error("Oh My Pi exited during the fresh-session bootstrap");
          const rows = frames();
          const answer = rows.find((row) => row.type === "response" && row.id === bootstrap);
          if (!answer) return false;
          requireCondition(answer.success, "Oh My Pi refused the fresh-session bootstrap");
          if (!rows.some((row) => row.type === "agent_end" && row.isTerminal !== false))
            return false;
          const file = transcriptFiles().find((file) => file.endsWith(`_${session}.jsonl`));
          if (!file) return false;
          const entries = readFileSync(file, "utf8")
            .split("\n")
            .slice(0, -1)
            .map((line) => JSON.parse(line));
          const user = entries.findIndex(
            (row) =>
              row.type === "message" &&
              row.message?.role === "user" &&
              JSON.stringify(row.message.content).includes(bootstrap)
          );
          return (
            user >= 0 &&
            entries
              .slice(user + 1)
              .some(
                (row) =>
                  row.type === "message" &&
                  row.message?.role === "assistant" &&
                  row.message.stopReason === "stop"
              )
          );
        });
        emit({ kind: "bootstrap-persisted", host, session, pid: owned.pid });
      }
    } else if (!resume) {
      rpc({ type: "prompt", id: `recovery-start-${owned.pid}`, message: "Reply ok." });
    }
    await waitFor("the actual session to register live", registry);
    current = setup.capture(owned, host);
    requireCondition(setup.alive(current), "resumed process exited before registration");
    emit({ kind: "process-started", host, session, pid: current.pid, resume });
  };
  const open = async () => {
    await page.goto(`${dispatch}/agents/${session}/live`);
    await page.getByRole("combobox", { name: "Delivery mode" }).selectOption("steer");
    await page.getByTestId("agent-composer").waitFor();
  };
  const send = (body: string) => sendFromBrowser(setup, host, session, body);
  const counts = (token: string) => {
    const kinds: Record<string, number> = {};
    for (const file of transcriptFiles()) {
      for (const line of readFileSync(file, "utf8").split("\n").slice(0, -1)) {
        if (!line.includes(token)) continue;
        const row = JSON.parse(line);
        const isUser =
          host === "pi"
            ? row.type === "message" && row.message?.role === "user"
            : row.type === "user" && !row.isMeta && row.message?.role === "user";
        const isCard =
          host === "pi"
            ? row.type === "custom_message" && row.customType === "envoy-message"
            : row.type === "user" &&
              row.message?.role === "user" &&
              /envoy:|<channel\b/.test(JSON.stringify(row.message.content));
        const queuedCard =
          host === "cc" &&
          row.type === "attachment" &&
          row.attachment?.type === "queued_command" &&
          /envoy:|<channel\b/.test(JSON.stringify(row.attachment.prompt));
        if (!isUser && !isCard && !queuedCard) continue;
        const kind = isCard || queuedCard ? "card" : "user";
        kinds[kind] = (kinds[kind] ?? 0) + 1;
      }
    }
    return { users: kinds.user ?? 0, cards: kinds.card ?? 0, kinds };
  };
  const requireUnwrittenRefusal = async (id: string, token: string) => {
    const receipt = await latest(id);
    const native = counts(token);
    requireCondition(
      native.users === 0 && receipt.write_receipt !== "written" && !receipt.written_at,
      `invalid ${host} slash-refusal premise: a native user row or written receipt exists for ${id}`
    );
    requireCondition(!receipt.reply_id, "the held slash refusal already has a stored reply");
    return { ...native, receipt };
  };
  const once = async (id: string, token: string) => {
    await waitFor("exactly one actual native user row", () => counts(token).users === 1);
    await waitFor(
      "the stored native receipt",
      async () => (await latest(id)).write_receipt === "written"
    );
    await waitFor("the real session consumer to acknowledge every pending frame", () =>
      drained(session)
    );
    await requireDelivered(
      page,
      token,
      "one visible native Send that the live view shows as delivered"
    );
    requireCondition(counts(token).users === 1, "the Send acquired a second native user row");
    requireCondition(counts(token).cards === 0, "the native Send also became a card");
    await page.screenshot({ path: join(evidence, "screenshots", `${host}-${id}-written.png`) });
    emit({ kind: "native-once", host, id, ...counts(token), receipt: await latest(id) });
  };
  const expire = async (id: string) => {
    const accepted = await latest(id);
    requireCondition(accepted.accepted_as === "user_turn", "the real accept did not commit");
    requireCondition(
      accepted.write_receipt !== "written" && !accepted.written_at,
      "a written native Send cannot enter the unconfirmed-expiry proof"
    );
    await waitFor(
      "Dispatch's persisted unconfirmed outcome",
      async () => (await latest(id)).write_receipt === "unconfirmed"
    );
    await page
      .locator(sendRowSelector(id))
      .getByTestId("agent-delivery-notice")
      .filter({ hasText: /Not delivered:.*may still arrive if the session resumes/s })
      .waitFor();
    requireCondition(
      await page.getByTestId("agent-composer").locator("textarea").isEditable(),
      "expiry suppressed the new-message composer"
    );
    await page.screenshot({ path: join(evidence, "screenshots", `${host}-${id}-deadline.png`) });
    emit({ kind: "deadline-outcome", host, id, receipt: await latest(id) });
  };
  return {
    ...setup,
    get current() {
      return current;
    },
    get session() {
      return session;
    },
    transcriptFiles,
    lastSeen,
    gone,
    start,
    open,
    send,
    counts,
    requireUnwrittenRefusal,
    once,
    expire,
    stop: (signal: "SIGTERM" | "SIGKILL") => setup.stopGroup(current, signal),
  };
}

export async function sendFromBrowser(
  surface: RecoverySurface,
  host: string,
  session: string,
  body: string
): Promise<string> {
  const composer = surface.page.getByTestId("agent-composer");
  await composer.locator("textarea").fill(body);
  const [response] = await Promise.all([
    surface.page.waitForResponse(
      (answer) =>
        answer.request().method() === "POST" &&
        new URL(answer.url()).pathname === `/api/v1/agents/${session}/messages`
    ),
    composer.getByRole("button", { name: "Send", exact: true }).click(),
  ]);
  requireCondition(response.ok(), `browser Send returned ${response.status()}`);
  const { id } = await response.json();
  surface.emit({ kind: "send", host, session, id });
  return id;
}

/**
 * Waits, as `what`, until the live view shows the person the Send with `token` once, as
 * delivered. It draws a Send its session's own stream carries as that conversation row, with no
 * notice, and a Send the stream does not carry as the stored message with its receipt's notice
 * ("Delivered to the session's conversation."). Either way, no Waiting, Not delivered or Failed
 * notice may remain.
 */
export async function requireDelivered(page: Page, token: string, what: string): Promise<void> {
  await waitFor(what, async () => {
    const row = page.getByTestId("agent-message-user").filter({ hasText: token });
    return (
      (await row.count()) === 1 &&
      (await row.getByText(/Not delivered:|Failed:|Waiting for the session to confirm/).count()) ===
        0
    );
  });
}

export async function recoveryWindows(
  proof: HostProof,
  wire: readonly HttpObservation[],
  heartbeatMs: number
): Promise<void> {
  const { host, page, emit, latest } = proof;
  for (const scenario of [
    "accept-never",
    "accept-dropped",
    "slash-never",
    "before-bound",
    "after-bound",
  ] as const) {
    if (!proof.alive(proof.current)) await proof.start(false);
    await proof.open();
    const token = `recovery-${crypto.randomUUID()}`;
    // Unknown Pi slash text is a prompt; /record has only a terminal handler at the host pin.
    let body = `${token}. Reply ok.`;
    if (scenario === "slash-never") body = host === "pi" ? "/record" : `/unknown-${token}`;
    const held =
      scenario === "slash-never"
        ? proof.arm("reply")
        : proof.arm("accept", scenario === "accept-dropped");
    const id = await proof.send(body);
    const sentAt = Date.now();
    await waitFor("the actual accept or refusal HTTP request", () => held.id === id);
    const refusedToken = host === "pi" ? id : token;
    if (scenario === "slash-never") await proof.requireUnwrittenRefusal(id, refusedToken);
    await proof.stop(scenario === "slash-never" ? "SIGKILL" : "SIGTERM");
    held.release.resolve();
    if (scenario !== "accept-dropped")
      await waitFor(
        "the held acceptance to commit after process death",
        async () => (await latest(id)).accepted_as === "user_turn"
      );
    if (scenario === "slash-never")
      emit({
        kind: "slash-refusal-unwritten",
        host,
        id,
        ...(await proof.requireUnwrittenRefusal(id, refusedToken)),
      });
    // The fields this scenario adds to its scenario-complete record.
    let outcome: Record<string, unknown> = {};
    if (scenario === "accept-dropped") {
      const dropped = await waitFor("the proxy to answer the held accept unforwarded", () =>
        wire.find((row) => row.id === id && row.kind === "accept" && row.phase === "dropped")
      );
      const unaccepted = await latest(id);
      requireCondition(
        !unaccepted.accepted_as && !unaccepted.accepted_at,
        "the dropped accept reached Dispatch: the attempt holds an acceptance"
      );
      // The stopped process had ended before the proxy dropped its accept, so each row after the
      // drop is the resumed process's.
      const dropIndex = wire.indexOf(dropped);
      const isRecover = (row: HttpObservation) =>
        row.id === id && row.kind === "recover" && row.phase === "request";
      await proof.start(true);
      const first = await waitFor("the resumed process's first accept and its answer", () => {
        const accepts = wire
          .slice(dropIndex + 1)
          .filter((row) => row.id === id && row.kind === "accept");
        const request = accepts.find((row) => row.phase === "request");
        const answer = accepts.find((row) => row.phase === "response");
        return request && answer && { request, answer };
      });
      const acceptDelayMs = first.request.at - sentAt;
      requireCondition(
        first.answer.code !== "ACCEPT_STALE",
        `Dispatch refused the first accept after the resume ACCEPT_STALE, ${acceptDelayMs} ms ` +
          "after the Send: an attempt more than a minute old takes no accept, and this proof " +
          "needs a prompt resume, so the run is at fault and proves nothing"
      );
      await proof.once(id, token);
      const settled = wire.slice(dropIndex + 1).filter(isRecover).length;
      await span(
        5 * heartbeatMs,
        "a heartbeat's recovery pass that asks Dispatch nothing leaves no event to wait for"
      );
      const total = wire.slice(dropIndex + 1).filter(isRecover).length;
      requireCondition(
        total === settled,
        `the resumed process asked /recover about its written Send again: ${settled} calls ` +
          `before five heartbeats, ${total} after`
      );
      requireCondition(
        total <= 2,
        `the resumed process asked /recover ${total} times, more than once from its recovery ` +
          "pass and once from the redelivered frame"
      );
      outcome = {
        recovers: total,
        stoppedProcessRecovers: wire.slice(0, dropIndex).filter(isRecover).length,
        accepts: wire.filter((row) => row.id === id && row.kind === "accept"),
        acceptDelayMs,
      };
    } else if (scenario === "before-bound") {
      await page.evaluate((selector) => {
        const state = window as Window & {
          recoveryExpired?: boolean;
          recoveryObserver?: MutationObserver;
        };
        state.recoveryExpired = false;
        state.recoveryObserver = new MutationObserver(() => {
          const row = document.querySelector(selector);
          if (row?.textContent?.includes("Not delivered:")) state.recoveryExpired = true;
        });
        state.recoveryObserver.observe(document.body, {
          childList: true,
          subtree: true,
          characterData: true,
        });
      }, sendRowSelector(id));
      const failures: unknown[] = [];
      try {
        await proof.start(true);
        await proof.once(id, token);
        const sawExpired = await page.evaluate(
          () => (window as Window & { recoveryExpired?: boolean }).recoveryExpired
        );
        requireCondition(!sawExpired, "resume before the bound showed not-delivered");
      } catch (error) {
        failures.push(error);
      }
      try {
        await page.evaluate(() =>
          (
            window as Window & { recoveryObserver?: MutationObserver }
          ).recoveryObserver?.disconnect()
        );
      } catch (error) {
        failures.push(error);
      }
      if (failures.length === 1) throw failures[0];
      if (failures.length > 1)
        throw new AggregateError(failures, "Resume proof and observer cleanup failed", {
          cause: failures[0],
        });
    } else {
      await proof.expire(id);
      if (scenario === "after-bound") {
        await proof.start(true);
        await proof.once(id, token);
        await waitFor(
          "the late native write to replace the live-view warning",
          async () =>
            (await page
              .locator(sendRowSelector(id))
              .getByText(/Not delivered:/)
              .count()) === 0
        );
      } else if (scenario === "accept-never") {
        const old = proof.session;
        await proof.start(false);
        requireCondition(proof.session !== old, "resend must target a genuinely new session");
        await proof.open();
        const resent = await proof.send(body);
        requireCondition(resent !== id, "a new Send must create a new stored message");
        await proof.once(resent, token);
      }
    }
    emit({ kind: "scenario-complete", host, scenario, id, ...outcome });
    // A never-resumed session stays stopped; later cases start a different session.
    if (proof.alive(proof.current)) await proof.stop("SIGTERM");
  }
}
