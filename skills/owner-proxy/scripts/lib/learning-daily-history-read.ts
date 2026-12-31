import { dispatchCreateKey } from "./commands.ts";
import type { ProxyConfig } from "./config.ts";
import {
  PersistentJudgeReadFailure,
  requireDispatchReadAnswer,
  UnreadableDispatchFact,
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

export type DailyReadConfig = Pick<ProxyConfig, "path" | "owner">;
type DailyReadScope = RequestBinding & { revision: string | number };

export type DailyFactRead = <T>(
  path: string,
  decode: (body: unknown) => T | Promise<T>
) => Promise<T>;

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
  scope: DailyReadScope,
  read: string,
  operation: () => Promise<T>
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
            throw new UnreadableDispatchFact(error.message, { cause: error });
          throw error;
        }
      },
      undefined,
      (error) => !(error instanceof WakeDeadlineExceeded)
    );
  } catch (error) {
    if (error instanceof WakeDeadlineExceeded) throw error;
    throw new DailyReadFailure(scope.item, scope.project, scope.revision, read, error);
  }
}

export function dailyFactReader(config: DailyReadConfig, scope: DailyReadScope): DailyFactRead {
  return (path, decode) =>
    readDailyFact(config, scope, path, async () => decode(await getDailyFact(path)));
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
        throw new UnreadableDispatchFact(`Dispatch did not return Spec metadata for ${artifact}`);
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
