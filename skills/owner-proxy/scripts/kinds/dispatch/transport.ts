import { asOfNotice, dispatchApiHttpFailure } from "../../lib/command-answers.ts";
import { captureCommand } from "../../lib/commands.ts";
import { credentialFor, type ProxyConfig } from "../../lib/config.ts";
import { recordDispatchCut, requireHistoricalAskFields } from "../../lib/dispatch-ask.ts";
import { JudgeReadHttpAnswer, requireDispatchReadAnswer } from "../../lib/judge-read-failures.ts";
import { timestampMicros } from "../../lib/timestamp.ts";

export type DispatchRead = (
  config: ProxyConfig,
  path: string,
  asOf?: string,
  onObservedAt?: (time: string) => void
) => Promise<unknown>;

export const REQUEST_TIMEOUT_MS = 60_000;

function submillisecondMicros(value: string): number {
  const digits = /[.,](\d+)(?:Z|[+-]\d\d:\d\d)$/.exec(value)?.[1] ?? "";
  return Number(digits.padEnd(6, "0").slice(3, 6));
}

export function precedingDispatchCut(value: string): string {
  const micros = submillisecondMicros(value);
  const milliseconds = Date.parse(value) - (micros === 0 ? 1 : 0);
  const fraction = String(micros === 0 ? 999 : micros - 1).padStart(3, "0");
  return `${new Date(milliseconds).toISOString().slice(0, -1)}${fraction}Z`;
}

export const readAsDispatchOwner: DispatchRead = async (config, path, asOf, onObservedAt) => {
  const secret = credentialFor(config, "dispatch", "read");
  if (!secret) throw new Error("The proxy config has no Dispatch read credential");
  const url = process.env.DISPATCH_URL?.trim();
  if (!url) throw new Error("DISPATCH_URL is required for owner proxy reads");

  // The broker releases the owner's bearer to dispatch. Ignore ambient
  // routing settings that would make dispatch select a different credential.
  const env: NodeJS.ProcessEnv = { ...process.env, DISPATCH_URL: url };
  delete env.DISPATCH_TOKEN_BROKER;
  delete env.DISPATCH_TOKEN_BROKER_READ;
  delete env.DISPATCH_TOKEN_BROKER_AS_OF;
  delete env.DISPATCH_TOKEN_FILE;
  delete env.DISPATCH_BROKER_TOKEN_FILE;
  delete env.DISPATCH_BROKER_DPOP_KEY_FILE;
  if (onObservedAt) env.DISPATCH_API_RESPONSE_TIME = "1";

  const result = await captureCommand(
    [
      "agent-secrets",
      `${secret}=DISPATCH_TOKEN`,
      "--reason",
      "Read the owner proxy's Dispatch sources.",
      "--ttl",
      `${config.credentials.grant_ttl / 1000}s`,
      "--wait",
      "0s",
      "--",
      "dispatch",
      "api",
      "--expect-owner",
      config.owner.email,
      "--path",
      path,
    ],
    { timeoutMs: REQUEST_TIMEOUT_MS, env }
  );
  if (result.timedOut) throw new Error("Dispatch owner read timed out");
  if (result.code !== 0) {
    const answer = dispatchApiHttpFailure(result.code, result.stdout, result.stderr);
    const detail = result.stdout.trim();
    if (!answer) {
      throw new Error(
        `Dispatch owner read failed (exit ${result.code}): ${detail || result.stderr.trim()}`
      );
    }
    try {
      return requireDispatchReadAnswer(path, answer);
    } catch (error) {
      if (
        error instanceof JudgeReadHttpAnswer &&
        error.status === 404 &&
        path.startsWith("/api/v2/events/") &&
        detail === "NOT_FOUND: event not found"
      ) {
        return undefined;
      }
      throw error;
    }
  }
  let body: unknown;
  try {
    body = JSON.parse(result.stdout);
  } catch {
    throw new Error("Dispatch owner read did not return JSON");
  }
  const notice = asOfNotice(result.stderr);
  if (asOf !== undefined) {
    const expected = timestampMicros(asOf);
    const receipts = result.stderr.match(/^Left out at /gm);
    if (
      !notice ||
      receipts?.length !== 1 ||
      expected === undefined ||
      timestampMicros(notice.at) !== expected
    )
      return undefined;
    recordDispatchCut(body, notice.at, notice.absent);
  }
  requireHistoricalAskFields(path, result.stderr);
  const receipt = /^Dispatch response time: (\S+)\r?$/m.exec(result.stderr)?.[1] ?? notice?.at;
  if (onObservedAt && receipt && Number.isFinite(Date.parse(receipt))) onObservedAt(receipt);
  return body;
};
