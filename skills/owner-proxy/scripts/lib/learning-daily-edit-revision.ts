import { dispatchCreateKey } from "./commands.ts";
import { asObject } from "./json.ts";
import { UnreadableJudgeFact } from "./judge-read-failures.ts";
import { type DailyEdit, projectSpec, readSpecText } from "./learning-daily-documents.ts";
import { ownerHasRecentSpecEdit } from "./learning-daily-edit-receipt.ts";
import {
  type DailyFactRead,
  type DailyReadConfig,
  dailyFactReader,
} from "./learning-daily-history-read.ts";
import { hasOwnerSpecApproval } from "./learning-draft-history.ts";
import { guardedDraftReversal, type LandedDraftEdit } from "./learning-draft-history-resolution.ts";
import { removeParagraph, replaySpecEdit } from "./learning-version-replay.ts";
import { VersionTextMismatch } from "./learning-version-text.ts";

export async function readDailySpecApproval(
  config: DailyReadConfig,
  edit: DailyEdit,
  owner: string,
  revision: string | number
) {
  const read = dailyFactReader(config, {
    kind: "proxy",
    item: `dispatch://${edit.project}/artifact/${edit.artifact}`,
    project: edit.project,
    revision,
    arrived: null,
  });
  const path = `/api/v1/artifacts/${edit.artifact}/reviews`;
  return read(path, async (body) => {
    try {
      return await hasOwnerSpecApproval(edit.artifact, owner, async () => body);
    } catch (error) {
      throw new UnreadableJudgeFact(String(error), { cause: error });
    }
  });
}

export async function prepareDailyEditRevision(
  edit: DailyEdit,
  owner: string,
  revert: LandedDraftEdit | undefined,
  read: DailyFactRead
): Promise<Record<string, unknown> | "stale" | undefined> {
  const root = `/api/v1/artifacts/${edit.artifact}`;
  const metadata = await read(root, (body) => {
    const value = asObject(body);
    if (
      value?.id !== edit.artifact ||
      value.project !== edit.project ||
      !Array.isArray(value.versions)
    )
      throw new UnreadableJudgeFact(`Dispatch did not identify the Spec and revisions at ${root}`);
    return value;
  });
  if (!projectSpec(metadata, edit.project)) return "stale";
  const current = await read(`${root}/text?blocks=true`, async (body) => {
    const text = await readSpecText(edit.artifact, undefined, undefined, async () => body);
    if (
      !("token" in text) ||
      typeof text.token !== "string" ||
      !("deleteCount" in text) ||
      typeof text.deleteCount !== "number"
    )
      throw new VersionTextMismatch(`Dispatch did not return a write precondition for ${root}`);
    return { ...text, token: text.token, deleteCount: text.deleteCount };
  });
  if (
    (revert && !guardedDraftReversal(revert, current)) ||
    current.version === null ||
    [...current.paragraphs.values()].includes(edit.text)
  )
    return "stale";
  if (
    edit.block !== null &&
    (current.paragraphs.get(edit.block) !== edit.old ||
      !edit.old ||
      current.markdown.indexOf(edit.old) !== current.markdown.lastIndexOf(edit.old))
  )
    return "stale";
  const baseVersion = revert?.version ?? edit.baseVersion;
  if (edit.block !== null && baseVersion !== undefined) {
    if (current.version < baseVersion) return "stale";
    for (let version = baseVersion + 1; version < current.version; version++) {
      const immutable = await read(`${root}/versions/${version}`, (body) => {
        const point = asObject(body);
        if (
          point?.number !== version ||
          typeof point.created_at !== "string" ||
          !Number.isFinite(Date.parse(point.created_at)) ||
          typeof point.markdown !== "string"
        )
          throw new VersionTextMismatch(
            `Dispatch did not return immutable version ${version} at ${root}`
          );
        return { ...point, created_at: point.created_at };
      });
      const path = `${root}/text?blocks=true&as_of=${encodeURIComponent(immutable.created_at)}`;
      const snapshot = await read(path, (body) =>
        readSpecText(edit.artifact, version, immutable, async () => body)
      );
      if (snapshot.paragraphs.get(edit.block) !== edit.old) return "stale";
    }
  }
  if (ownerHasRecentSpecEdit(metadata?.versions, current.version, owner)) return;
  const markdown =
    (revert || edit.revert !== undefined) && edit.text === "" && edit.old
      ? removeParagraph(current.markdown, edit.old)
      : replaySpecEdit(current.markdown, edit.old, edit.text);
  if (markdown === undefined) return "stale";
  return {
    token: current.token,
    delete_count: current.deleteCount,
    version: current.version,
    ...(edit.block === null && { block_ids: [...current.paragraphs.keys()] }),
    expected: dispatchCreateKey("learning-markdown", markdown.trimEnd()),
  };
}
