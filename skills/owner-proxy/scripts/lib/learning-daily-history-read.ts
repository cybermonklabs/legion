import { dispatchCreateKey } from "./commands.ts";
import type { ProxyConfig } from "./config.ts";
import {
  PersistentJudgeReadFailure,
  requireDispatchReadAnswer,
  UnreadableJudgeFact,
  withJudgeRead,
} from "./judge-read-failures.ts";
import {
  type ProjectSpec,
  projectSpec,
  readSpecText,
  type SpecSnapshot,
} from "./learning-daily-documents.ts";
import { learningDispatchGet } from "./learning-dispatch-read.ts";
import { VersionTextMismatch } from "./learning-version-text.ts";
import type { RequestBinding } from "./request-binding.ts";
import { WakeDeadlineExceeded } from "./wake-deadline.ts";

export type DailyReadConfig = Pick<ProxyConfig, "path" | "owner"> & {
  onTerminalRead?: (failure: DailyReadFailure) => Promise<void>;
};
type DailyReadScope = RequestBinding & { revision: string | number };

export type DailyFactRead = <T>(
  path: string,
  decode: (body: unknown) => T | Promise<T>,
  read?: string
) => Promise<T>;

export class DailyReadFailure extends Error {
  readonly terminal: boolean;

  constructor(
    readonly item: string,
    readonly project: string,
    readonly revision: string | number,
    readonly read: string,
    cause: unknown,
    path?: string
  ) {
    const message = cause instanceof Error ? cause.message : String(cause);
    super(path && !message.includes(path) ? `${message} GET ${path}` : message, { cause });
    this.terminal =
      cause instanceof PersistentJudgeReadFailure || cause instanceof UnreadableJudgeFact;
  }
}

export async function getDailyFact(path: string) {
  return requireDispatchReadAnswer(path, await learningDispatchGet(path));
}

export async function readDailyFact<T>(
  config: DailyReadConfig,
  scope: DailyReadScope,
  read: string,
  operation: () => Promise<T>,
  path?: string
) {
  try {
    return await withJudgeRead(
      config,
      scope,
      read,
      async () => {
        try {
          return await operation();
        } catch (error) {
          if (error instanceof VersionTextMismatch)
            throw new UnreadableJudgeFact(error.message, { cause: error });
          throw error;
        }
      },
      undefined,
      (error) => !(error instanceof WakeDeadlineExceeded)
    );
  } catch (error) {
    if (error instanceof WakeDeadlineExceeded) throw error;
    const failure = new DailyReadFailure(
      scope.item,
      scope.project,
      scope.revision,
      read,
      error,
      path
    );
    if (failure.terminal) await config.onTerminalRead?.(failure);
    throw failure;
  }
}

export function dailyFactReader(config: DailyReadConfig, scope: DailyReadScope): DailyFactRead {
  return (path, decode, read = path) =>
    readDailyFact(config, scope, read, async () => decode(await getDailyFact(path)), path);
}

export function dailyReadKey(owner: string, item: string, revision: string | number, read: string) {
  return dispatchCreateKey("learning-spec-read", owner, `${item}@${revision}:${read}`, read);
}

export function readDailySpecText(
  config: DailyReadConfig,
  { artifact, project }: Pick<ProjectSpec, "artifact" | "project">,
  at?: string
) {
  const item = `dispatch://${project}/artifact/${artifact}`;
  const path = `/api/v1/artifacts/${artifact}/text?blocks=true`;
  return readDailyFact(
    config,
    { kind: "proxy", item, project, revision: at ?? "current", arrived: null },
    at === undefined ? path : `${path}&as_of=${encodeURIComponent(at)}`,
    () => readSpecText(artifact, at, undefined, getDailyFact)
  );
}

export function readDailySpecMetadata(
  config: DailyReadConfig,
  { artifact, project }: Pick<ProjectSpec, "artifact" | "project">
) {
  const item = `dispatch://${project}/artifact/${artifact}`;
  const path = `/api/v1/artifacts/${artifact}`;
  return readDailyFact(
    config,
    { kind: "proxy", item, project, revision: "current", arrived: null },
    path,
    async () => {
      const spec = projectSpec(await getDailyFact(path), project);
      if (spec?.artifact !== artifact)
        throw new UnreadableJudgeFact(`Dispatch did not return Spec metadata for ${artifact}`);
      return spec;
    }
  );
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
      () => readSpecText(artifact, version, immutable, getDailyFact)
    );
    reads.set(key, result);
    return result;
  };
}
