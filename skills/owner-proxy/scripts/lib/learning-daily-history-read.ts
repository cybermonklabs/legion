import type { ProxyConfig } from "./config.ts";
import {
  PersistentJudgeReadFailure,
  requireDispatchReadAnswer,
  UnreadableDispatchFact,
  withJudgeRead,
} from "./judge-read-failures.ts";
import { readSpecText, type SpecSnapshot } from "./learning-daily-documents.ts";
import { learningDispatchGet } from "./learning-dispatch-create.ts";
import { VersionTextMismatch } from "./learning-version-text.ts";
import type { RequestBinding } from "./request-binding.ts";
import { WakeDeadlineExceeded } from "./wake-deadline.ts";

export type DailyReadConfig = Pick<ProxyConfig, "path" | "owner">;

export class DailyReadFailure extends Error {
  readonly terminal: boolean;

  constructor(
    readonly item: string,
    readonly project: string,
    readonly revision: string | number,
    readonly read: string,
    cause: unknown
  ) {
    super(cause instanceof Error ? cause.message : String(cause), { cause });
    this.terminal =
      cause instanceof PersistentJudgeReadFailure || cause instanceof UnreadableDispatchFact;
  }
}

export async function getDailyFact(path: string) {
  return requireDispatchReadAnswer(path, await learningDispatchGet(path));
}

export async function readDailyFact<T>(
  config: DailyReadConfig,
  scope: RequestBinding & { revision: string | number },
  read: string,
  operation: () => Promise<T>
) {
  try {
    return await withJudgeRead(
      config,
      scope,
      read,
      operation,
      undefined,
      (error) => !(error instanceof WakeDeadlineExceeded)
    );
  } catch (error) {
    if (error instanceof WakeDeadlineExceeded) throw error;
    throw new DailyReadFailure(scope.item, scope.project, scope.revision, read, error);
  }
}

export function dailyHistoryReader(config: ProxyConfig) {
  const reads = new Map<string, Promise<SpecSnapshot>>();
  return (artifact: string, project: string, version: number, immutable: unknown) => {
    const item = `dispatch://${project}/artifact/${artifact}`;
    const read = `/api/v1/artifacts/${artifact}/versions/${version} historical blocks`;
    const key = `${item}@v${version}`;
    const existing = reads.get(key);
    if (existing) return existing;
    const result = readDailyFact(
      config,
      { kind: "proxy", item, project, revision: version, arrived: null },
      read,
      async () => {
        try {
          return await readSpecText(artifact, version, immutable, getDailyFact);
        } catch (error) {
          if (error instanceof VersionTextMismatch)
            throw new UnreadableDispatchFact(error.message, { cause: error });
          throw error;
        }
      }
    );
    reads.set(key, result);
    return result;
  };
}
