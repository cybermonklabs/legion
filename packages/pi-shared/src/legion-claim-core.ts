import { execFile } from "node:child_process";
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { setTimeout as wait } from "node:timers/promises";
import { promisify } from "node:util";
import type { LegionRegistration } from "@legion/contracts/legion-api";
import { messageFor } from "@legion/envoy-client/errors";
import { jsonLineRecord } from "@legion/envoy-client/json-line-record";
import {
  callReadyWithRetry,
  LegionDaemonApiError,
  type LegionDaemonClient,
  LegionRegistrationNotSentError,
  type ReadyInput,
  type RegisterInput,
} from "./daemon-client";
import type { ClaimCapability } from "./legion-phase-ops";
import { REGISTER_RETRY_BUDGET_MS } from "./register-retry-budget";
import { ROLE_CLAIM_RETRY_FIRST_DELAY_MS } from "./role-claim-retry-delay";

export interface LegionClaimHost {
  readonly daemon: LegionDaemonClient;
  readonly registration: RegisterInput;
  readonly afterRegister?: (claim: LegionRegistration) => Promise<void>;
  readonly setCapability: (capability: ClaimCapability) => void;
  readonly claimRole: (role: string, replaces?: string) => Promise<void>;
  readonly onFirstTurn: (started: () => void) => void;
  readonly firstTurnBoundMs: number;
  readonly recordClaimStep?: ((step: ClaimStep) => void) | undefined;
  readonly roleClaimRetryFirstDelayMs?: number;
  readonly registerRetryBudgetMs?: number;
  readonly signal?: AbortSignal;
  readonly observeWorkspaceHead?: () => Promise<string | undefined>;
  readonly onRoleRegained: (listener: (role: string, reason: string) => Promise<void>) => void;
  readonly log: (line: string) => void;
  readonly stopping: string;
  readonly stop: (stage: "registering" | "registered") => void | Promise<void>;
}

export type ClaimStep =
  | { readonly armed: number; readonly boundMs: number }
  | { readonly claimedBy: "bound" | "first-turn"; readonly at: number };

const CLAIM_RECORD_FILE = "LEGION_CLAIM_RECORD_FILE";

export function claimStepRecord(
  env: Record<string, string | undefined>
): ((step: ClaimStep) => void) | undefined {
  return jsonLineRecord<ClaimStep>(env, CLAIM_RECORD_FILE);
}

export interface LegionClaimBoot {
  readonly claimed: Promise<void>;
}

const COMMIT_ID = /^(?:[0-9a-f]{40}|[0-9a-f]{64})$/;

const WORKSPACE = "LEGION_WORKSPACE";

export async function observedWorkspaceHead(
  env: Record<string, string | undefined>
): Promise<string | undefined> {
  const workspace = env[WORKSPACE];
  if (!workspace) return undefined;
  try {
    const { stdout } = await promisify(execFile)(
      "git",
      ["-C", workspace, "rev-parse", "--verify", "--quiet", "HEAD^{commit}"],
      { timeout: 10_000 }
    );
    const head = stdout.trim();
    return COMMIT_ID.test(head) ? head : undefined;
  } catch {
    return undefined;
  }
}

const OBSERVATION_NAME = /^[A-Za-z0-9][A-Za-z0-9_-]*$/;

const MAX_START_OBSERVATIONS = 64;

export interface StartObservation {
  readonly branch: string;
  readonly head: string;
  readonly observedAt: string;
}

const startObservations = new Map<string, Promise<readonly StartObservation[]>>();

export function startObservationFile(env: Record<string, string | undefined>): string | undefined {
  const state = env["LEGION_STATE_DIR"];
  const issue = env["LEGION_ISSUE"];
  const role = env["LEGION_ROLE"];
  if (!state || !issue || !role || !OBSERVATION_NAME.test(issue) || !OBSERVATION_NAME.test(role)) {
    return undefined;
  }
  return join(state, "start-observations", `${issue}.${role}.jsonl`);
}

function observationOf(line: string): StartObservation | undefined {
  let held: unknown;
  try {
    held = JSON.parse(line);
  } catch {
    return undefined;
  }
  if (typeof held !== "object" || held === null) return undefined;
  const { branch, head, observedAt } = held as Record<string, unknown>;
  return typeof branch === "string" &&
    branch !== "" &&
    typeof head === "string" &&
    COMMIT_ID.test(head) &&
    typeof observedAt === "string" &&
    !Number.isNaN(Date.parse(observedAt))
    ? { branch, head, observedAt }
    : undefined;
}

async function readStartObservations(file: string): Promise<readonly StartObservation[]> {
  try {
    const held = await readFile(file, "utf8");
    return held
      .split("\n")
      .map(observationOf)
      .filter((one): one is StartObservation => one !== undefined)
      .slice(-MAX_START_OBSERVATIONS);
  } catch {
    return [];
  }
}

export async function startObservationOf(
  env: Record<string, string | undefined>
): Promise<{ readonly startObservations?: StartObservation[] }> {
  const file = startObservationFile(env);
  if (file === undefined) return {};
  let read = startObservations.get(file);
  if (read === undefined) {
    read = readStartObservations(file);
    startObservations.set(file, read);
  }
  const kept = await read;
  return kept.length > 0 ? { startObservations: [...kept] } : {};
}

export async function registerWhileDaemonStarts(
  host: Pick<LegionClaimHost, "daemon" | "registration" | "log">,
  signal: AbortSignal
): Promise<LegionRegistration> {
  let waiting = false;
  for (;;) {
    signal.throwIfAborted();
    try {
      return await host.daemon.register(host.registration, signal);
    } catch (error) {
      if (signal.aborted || !(error instanceof LegionRegistrationNotSentError)) throw error;
      if (!waiting) {
        host.log("claims/register could not reach the daemon; waiting for it to answer");
        waiting = true;
      }
      await wait(1_000, undefined, { signal });
    }
  }
}

export async function bootLegionClaim(host: LegionClaimHost): Promise<LegionClaimBoot> {
  const { daemon } = host;
  let claim: LegionRegistration;
  const budgetMs = host.registerRetryBudgetMs ?? REGISTER_RETRY_BUDGET_MS;
  const deadline = AbortSignal.timeout(budgetMs);
  const signal = host.signal ? AbortSignal.any([host.signal, deadline]) : deadline;
  try {
    const workspaceHead = await host.observeWorkspaceHead?.();
    const registration = workspaceHead
      ? { ...host.registration, workspaceHead }
      : host.registration;
    claim = await registerWhileDaemonStarts({ daemon, registration, log: host.log }, signal);
  } catch (error) {
    if (!host.signal?.aborted) {
      if (deadline.aborted) {
        host.log(`claims/register did not answer within ${budgetMs} ms; ${host.stopping}`);
      } else if (error instanceof LegionDaemonApiError) {
        host.log(`claims/register registration failed (${error.status}): ${error.detail}`);
      } else {
        host.log(`claims/register registration failed: ${messageFor(error)}`);
      }
      await host.stop("registering");
    }
    return { claimed: Promise.resolve() };
  }
  const firstTurn = listenForFirstTurn(host);
  try {
    await host.afterRegister?.(claim);
    host.setCapability({
      sessionID: host.registration.sessionId,
      tree: claim.tree,
      issue: claim.issue,
      role: claim.role,
      secret: claim.secret,
      claimToken: claim.claimToken,
      generation: claim.generation,
      promptAgents: claim.promptAgents,
    });
    const ready: ReadyInput = {
      claimToken: claim.claimToken,
      sessionId: host.registration.sessionId,
      secret: claim.secret,
      generation: claim.generation,
    };
    await callReadyWithRetry("claims/ready", () => daemon.ready(ready), host);
    host.onRoleRegained(async (role, reason) => {
      if (role !== claim.claimToken) return;
      const stopped = (): boolean => host.signal?.aborted === true;
      if (stopped()) return;
      try {
        await callReadyWithRetry("claims/ready after role regain", () => daemon.ready(ready), host);
        if (stopped()) return;
        host.log(`re-ran claims/ready after role ${role} was ${reason}`);
      } catch (error) {
        if (stopped()) return;
        host.log(
          `claims/ready after role ${role} was ${reason} failed; the daemon's queued task stays undelivered until the next regain or boot: ${messageFor(error)}`
        );
      }
    });
  } catch (error) {
    if (host.signal?.aborted !== true) stopAfterRegistration(host, claim.claimToken, error);
    return { claimed: Promise.resolve() };
  }
  return { claimed: claimRoleAtFirstTurn(host, claim.claimToken, claim.replaces, firstTurn) };
}

function stopAfterRegistration(host: LegionClaimHost, role: string, error: unknown): void {
  host.log(
    `claim boot failed after claims/register registered ${role}; ${host.stopping}: ${messageFor(error)}`
  );
  void host.stop("registered");
}

function listenForFirstTurn(host: LegionClaimHost): (claim: () => void) => void {
  let started = false;
  let claim: (() => void) | undefined;
  host.onFirstTurn(() => {
    started = true;
    claim?.();
  });
  return (step) => {
    claim = step;
    if (started) step();
  };
}

function claimRoleAtFirstTurn(
  host: LegionClaimHost,
  role: string,
  replaces: string | undefined,
  firstTurn: (claim: () => void) => void
): Promise<void> {
  const done = Promise.withResolvers<void>();
  let ran = false;
  const stop = (): void => {
    if (ran) return;
    ran = true;
    clearTimeout(bound);
    done.resolve();
  };
  const claim = (by: "bound" | "first-turn"): void => {
    if (ran) return;
    ran = true;
    clearTimeout(bound);
    host.signal?.removeEventListener("abort", stop);
    host.recordClaimStep?.({ claimedBy: by, at: Date.now() });
    void (async () => {
      try {
        await claimRoleAgainOnBusy(() => host.claimRole(role, replaces), roleClaimWords(role), {
          log: host.log,
          firstDelayMs: host.roleClaimRetryFirstDelayMs,
          signal: host.signal,
        });
      } catch (error) {
        if (!host.signal?.aborted) stopAfterRegistration(host, role, error);
      }
      done.resolve();
    })();
  };
  host.recordClaimStep?.({ armed: Date.now(), boundMs: host.firstTurnBoundMs });
  const bound = setTimeout(() => claim("bound"), host.firstTurnBoundMs);
  bound.unref?.();
  if (host.signal?.aborted === true) stop();
  else host.signal?.addEventListener("abort", stop, { once: true });
  firstTurn(() => claim("first-turn"));
  return done.promise;
}

const ROLE_CLAIM_RETRY_MAX_DELAY_MS = 30_000;

export interface AgainOnBusyWords {
  readonly what: string;
  readonly again: string;
}

export function roleClaimWords(role: string): AgainOnBusyWords {
  return { what: `claim of Envoy role ${role}`, again: "claiming it again" };
}

export async function claimRoleAgainOnBusy(
  claim: () => Promise<void>,
  words: AgainOnBusyWords,
  options: {
    readonly log: (line: string, error: unknown) => void;
    readonly firstDelayMs?: number | undefined;
    readonly signal?: AbortSignal | undefined;
    readonly maxAttempts?: number | undefined;
  }
): Promise<void> {
  let wait = options.firstDelayMs ?? ROLE_CLAIM_RETRY_FIRST_DELAY_MS;
  for (let attempt = 1; ; attempt++) {
    try {
      await claim();
      return;
    } catch (error) {
      if (!listenerAskedToClaimAgain(error) || options.signal?.aborted) throw error;
      if (options.maxAttempts !== undefined && attempt >= options.maxAttempts) throw error;
      options.log(
        `${words.what} was answered 503 at attempt ${attempt}; ${words.again} in ${wait} ms: ${messageFor(error)}`,
        error
      );
      const waited = Promise.withResolvers<void>();
      const timer = setTimeout(waited.resolve, wait);
      timer.unref?.();
      const abort = (): void => {
        clearTimeout(timer);
        waited.resolve();
      };
      options.signal?.addEventListener("abort", abort, { once: true });
      await waited.promise;
      options.signal?.removeEventListener("abort", abort);
      if (options.signal?.aborted) throw error;
      wait = Math.min(wait * 2, ROLE_CLAIM_RETRY_MAX_DELAY_MS);
    }
  }
}

export function listenerAskedToClaimAgain(error: unknown): boolean {
  if (!(error instanceof Error) || error.name !== "EnvoyApiError" || !("details" in error)) {
    return false;
  }
  const { details } = error;
  return (
    typeof details === "object" && details !== null && "status" in details && details.status === 503
  );
}

const HANDOVER_UNRECORDED_CODE = "handover_unrecorded";

export function claimStandsWithoutHandover(error: unknown): boolean {
  if (!(error instanceof Error) || !listenerAskedToClaimAgain(error)) return false;
  const { code } = error as Error & { readonly code?: unknown };
  return code === HANDOVER_UNRECORDED_CODE;
}
