import { type CommandResult, dispatchCreateKey } from "./commands.ts";
import { DispatchCreateRefused, decodeDispatchCreateOutcome } from "./dispatch-create-outcome.ts";

export const DAILY_REQUEST_KEY_TTL_MS = 86_400_000;
export const DAILY_ISSUE_DESTINATION = /^dispatch:\/\/([A-Z][A-Z0-9]*-\d+)$/;

export function dailyAskIdentity(
  origin: string | undefined,
  destination: string,
  owner: string,
  key: string
) {
  return JSON.stringify([origin, destination, owner.toLowerCase(), key]);
}

export function dailyKeyExpired(firstAttemptAt: number | null | undefined, now: number) {
  return firstAttemptAt != null
    ? !Number.isFinite(firstAttemptAt) || now - firstAttemptAt >= DAILY_REQUEST_KEY_TTL_MS
    : firstAttemptAt === null;
}

type PublicationState = "absent" | "unknown" | "committed_unattributed";
export type PublicationRead<T> = { state: "sent"; receipt: T } | { state: PublicationState };

export class DailyPublicationReceiptError extends Error {}

export class DispatchPublicationUnconfirmed extends Error {
  override name = "DispatchPublicationUnconfirmed";

  constructor(
    readonly state: "committed_unattributed" | "unknown",
    readonly requestKey: string
  ) {
    super("Dispatch could not confirm a publication receipt");
  }
}

export async function readDailyPublication<T>(
  read: () => Promise<T | undefined>,
  {
    committed = false,
    unknown = false,
    absenceProven = true,
    onReadFailure,
  }: {
    committed?: boolean;
    unknown?: boolean;
    absenceProven?: boolean;
    onReadFailure?: (error: unknown) => void;
  } = {}
): Promise<PublicationRead<T>> {
  try {
    const receipt = await read();
    if (receipt !== undefined) return { state: "sent", receipt };
  } catch (error) {
    onReadFailure?.(error);
    if (error instanceof DailyPublicationReceiptError) return { state: "unknown" };
    absenceProven = false;
  }
  if (committed) return { state: "committed_unattributed" };
  return { state: unknown || !absenceProven ? "unknown" : "absent" };
}

export async function readDailyCreate(
  result: CommandResult,
  record: {
    unsent(): Promise<void>;
    refused(code: string): Promise<void>;
    committed(receipt: unknown): Promise<void>;
  }
): Promise<unknown> {
  if (result.dispatchRefusal) {
    await record.unsent();
    throw new Error(result.dispatchRefusal.reason);
  }
  const outcome = decodeDispatchCreateOutcome(result);
  if (outcome.status === "refused") {
    await record.refused(outcome.code);
    throw new DispatchCreateRefused(outcome.code);
  }
  if (outcome.status === "in_flight" || outcome.status === "uncertain") return;
  const receipt =
    outcome.status === "created" || outcome.status === "replayed" ? outcome.receipt : undefined;
  await record.committed(receipt);
  return receipt;
}

export function dailyReportKey(destination: string, owner: string, marker: string) {
  return dispatchCreateKey(
    "daily-report",
    destination.slice("dispatch://".length),
    owner.toLowerCase(),
    marker
  );
}
