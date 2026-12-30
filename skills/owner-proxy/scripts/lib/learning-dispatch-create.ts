import { captureKeyedDispatchCreate } from "./commands.ts";
import { DispatchDestinationRefused, DispatchPostOmitted } from "./dispatch-visible-write.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import { appendRunReportOnce } from "./run-report-file.ts";

const failureType = "dispatch_committed_unattributed";

export interface LearningDispatchCreate {
  key: string;
  ref: string;
  operation: "learning_snapshot" | "learning_review_ask";
}

export async function postLearningCreate(
  parent: string,
  { key, ref }: LearningDispatchCreate,
  body: Record<string, unknown>
): Promise<"committed_no_receipt" | undefined> {
  const options = { timeoutMs: 30_000, keyedOutcome: true } as const;
  const result = await captureKeyedDispatchCreate(parent, key, body, options);
  if (result.dispatchRefusal) throw new DispatchDestinationRefused(result.dispatchRefusal);
  if (result.dispatchPostOmitted) throw new DispatchPostOmitted(result.stderr);

  let outcome: Record<string, unknown> | null;
  try {
    outcome = asObject(JSON.parse(result.stdout));
  } catch {
    return;
  }
  if (outcome?.status === "refused") {
    const code = typeof outcome.code === "string" ? ` (${outcome.code})` : "";
    throw new Error(`Dispatch refused the write to ${ref}${code}`);
  }
  if (result.timedOut || result.code !== 0) return;
  if (outcome?.status === "in_flight") throw new Error(`The Dispatch write to ${ref} is in flight`);
  if (outcome?.status === "committed_no_receipt") return outcome.status;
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
      type: failureType,
      at: record.at,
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
    throw new Error(`${unattributed}${detail}`, { cause: readError });
  }
  return receipt;
}
