import { dispatchCreateKey } from "./commands.ts";
import { asObject } from "./json.ts";
import { type DailyEdit, projectSpec, readSpecText } from "./learning-daily-documents.ts";
import { ownerHasRecentSpecEdit } from "./learning-daily-edit-receipt.ts";
import { getLearning } from "./learning-daily-events.ts";
import { guardedDraftReversal, type LandedDraftEdit } from "./learning-draft-history-resolution.ts";
import { removeParagraph, replaySpecEdit } from "./learning-version-replay.ts";

export async function prepareDailyEditRevision(
  edit: DailyEdit,
  owner: string,
  revert: LandedDraftEdit | undefined
): Promise<Record<string, unknown> | "stale" | undefined> {
  const metadata = asObject(await getLearning(`/api/v1/artifacts/${edit.artifact}`));
  if (!projectSpec(metadata, edit.project)) return "stale";
  const current = await readSpecText(edit.artifact);
  if (ownerHasRecentSpecEdit(metadata?.versions, current.version, owner)) return;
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
