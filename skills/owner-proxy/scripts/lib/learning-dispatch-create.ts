import {
  captureCommand,
  captureKeyedDispatchCreate,
  type DispatchGet,
  dispatchApiAnswer,
} from "./commands.ts";
import { DispatchDestinationRefused, DispatchPostOmitted } from "./dispatch-visible-write.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import { appendRunReportOnce } from "./run-report-file.ts";

const failureType = "dispatch_committed_unattributed";

export const learningDispatchGet: DispatchGet = async (path) => {
  const result = await captureCommand(["dispatch", "api", "--path", path], { timeoutMs: 30_000 });
  return dispatchApiAnswer(result.code, result.stdout, result.stderr);
};

export function learningWriter(value: unknown, session: string): boolean {
  const actor = asObject(value);
  if (actor?.kind !== "session" || actor.id !== session || actor.proven !== true) return false;
  if (actor.act === undefined) return true;
  const act = asObject(actor.act);
  return (
    act?.session === session &&
    act.session_proven === true &&
    (act.token_id === undefined || act.token_id === "")
  );
}

type LearningCreateOutcome =
  | { status: "receipt"; receipt: unknown }
  | { status: "committed_no_receipt" }
  | { status: "uncertain" }
  | { status: "in_flight" };

export interface LearningDispatchCreate {
  key: string;
  ref: string;
  operation:
    | "learning_daily_ask"
    | "learning_daily_edit"
    | "learning_daily_proposal"
    | "learning_daily_approval"
    | "learning_daily_notice"
    | "review_repair";
}

export class LearningWriteRefused extends Error {
  constructor(
    readonly code: string,
    ref: string
  ) {
    super(`Dispatch refused the write to ${ref} (${code})`);
  }
}

export class LearningUnattributedError extends Error {}

export async function postLearningCreate(
  parent: string,
  { key, ref }: LearningDispatchCreate,
  body: Record<string, unknown>
): Promise<LearningCreateOutcome> {
  const options = { timeoutMs: 30_000, keyedOutcome: true } as const;
  const result = await captureKeyedDispatchCreate(parent, key, body, options);
  if (result.dispatchRefusal) throw new DispatchDestinationRefused(result.dispatchRefusal);
  if (result.dispatchPostOmitted) throw new DispatchPostOmitted(result.stderr);

  let outcome: Record<string, unknown> | null;
  try {
    outcome = asObject(JSON.parse(result.stdout));
  } catch {
    return { status: "uncertain" };
  }
  if (outcome?.status === "refused") {
    throw new LearningWriteRefused(
      typeof outcome.code === "string" ? outcome.code : "REFUSED",
      ref
    );
  }
  if (outcome?.status === "in_flight") return { status: "in_flight" };
  if (result.timedOut || result.code !== 0) return { status: "uncertain" };
  if (outcome?.status === "committed_no_receipt") return { status: outcome.status };
  if (outcome?.status === "created" || outcome?.status === "replayed")
    return { status: "receipt", receipt: outcome.receipt };
  return { status: "uncertain" };
}

export function savedLearningCommit(
  records: readonly ProxyEntry[],
  { key }: LearningDispatchCreate
) {
  return records.find(
    (row) =>
      row.type === "report" &&
      row.state === "committed_unattributed" &&
      row.failure_type === failureType &&
      row.failure_key === key
  );
}

export async function reportCommittedLearningCreate(
  { key, ref, operation }: LearningDispatchCreate,
  record: ProxyEntry
) {
  try {
    await appendRunReportOnce({
      ...record,
      type: "report",
      kind: "proxy",
      state: "committed_unattributed",
      failure_type: failureType,
      failure_key: key,
      failure_item: ref,
      write_operation: operation,
    });
  } catch (error) {
    throw new Error(
      `Dispatch committed the write to ${ref}. Could not record its private attribution report: ${String(error)}`,
      { cause: error }
    );
  }
}

export async function attributeCommittedLearningCreate<T>(
  write: LearningDispatchCreate,
  previous: ProxyEntry | undefined,
  readback: () => Promise<T | undefined>,
  append: (fields: Record<string, unknown>) => Promise<ProxyEntry>
): Promise<T> {
  const { key, ref, operation } = write;
  let receipt: T | undefined;
  let readError: unknown;
  try {
    receipt = await readback();
  } catch (error) {
    readError = error;
  }
  if (receipt !== undefined && !previous) return receipt;

  const committed = `Dispatch committed the write to ${ref}.`;
  const unattributed = `${committed} Could not attribute it by reading Dispatch.`;
  let record = previous;
  if (!record) {
    try {
      record = await append({
        type: "report",
        state: "committed_unattributed",
        failure_type: failureType,
        failure_key: key,
        failure_item: ref,
        write_operation: operation,
      });
    } catch (error) {
      throw new Error(`${unattributed} Could not record the ledger entry: ${String(error)}`, {
        cause: error,
      });
    }
  }
  await reportCommittedLearningCreate(write, record);
  if (receipt === undefined) {
    const detail = readError instanceof Error ? ` ${readError.message}` : "";
    throw new LearningUnattributedError(`${unattributed}${detail}`, { cause: readError });
  }
  return receipt;
}
