import type { ProxyEntry } from "./entry.ts";
import type { DailyEdit, SpecText } from "./learning-daily-documents.ts";
import { blockId, plainLine } from "./learning-daily-find-check-input.ts";
import { uuid } from "./learning-daily-store-identity.ts";
import type { DraftEditHistory } from "./learning-draft-history.ts";
import { replaySpecEdit } from "./learning-version-replay.ts";

interface WrittenEdit {
  version: number;
  block: string;
}

export interface LandedDraftEdit {
  artifact: string;
  version: number;
  block: string;
  old: string | null;
  text: string;
  base_version: number;
}

export function landedDraftEditFields(
  edit: DailyEdit,
  receipt: WrittenEdit,
  baseVersion: number,
  history: DraftEditHistory
) {
  if (history.approvalVersion === undefined) {
    throw new Error("A draft edit that followed approval needs its native approval event");
  }
  return {
    ...receipt,
    artifact: edit.artifact,
    base_version: baseVersion,
    old_block: edit.block,
    old: edit.old,
    text: edit.text,
    edit_event_id: history.editEventId,
    edit_seq: history.editSeq,
    edit_session: history.editSession,
    approval_version: history.approvalVersion,
    approval_event_id: history.approvalEventId,
    approval_seq: history.approvalSeq,
  };
}

function positiveInteger(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value > 0;
}

export function readLandedDraftEdit(row: ProxyEntry | undefined): LandedDraftEdit | undefined {
  if (row?.type !== "learning_edit" || row.state !== "landed_after_approval") return;
  const { artifact, version, block, old_block, old, text, base_version } = row;
  const {
    edit_event_id,
    edit_seq,
    edit_session,
    approval_version,
    approval_event_id,
    approval_seq,
  } = row;
  if (
    typeof artifact !== "string" ||
    !uuid.test(artifact) ||
    !positiveInteger(version) ||
    !positiveInteger(base_version) ||
    base_version >= version ||
    typeof block !== "string" ||
    !blockId.test(block) ||
    !plainLine(text) ||
    (old !== null && (typeof old !== "string" || !old.trim())) ||
    (old === null ? old_block !== null : old_block !== block) ||
    old === text ||
    !positiveInteger(edit_event_id) ||
    !positiveInteger(edit_seq) ||
    typeof edit_session !== "string" ||
    !edit_session ||
    !positiveInteger(approval_version) ||
    approval_version >= version ||
    !positiveInteger(approval_event_id) ||
    !positiveInteger(approval_seq) ||
    approval_seq >= edit_seq
  )
    return;
  return { artifact, version, block, old, text, base_version };
}

export function draftEditKeepChoice(index: number, description: string) {
  return {
    label: `Edit ${index + 1}`,
    description: `Select to keep this edit. Leave it clear to revert it if the paragraph still matches.\n\n${description}`,
  };
}

export function guardedDraftReversal(race: LandedDraftEdit, current: SpecText) {
  if (
    current.version === null ||
    current.version < race.version ||
    current.paragraphs.get(race.block) !== race.text
  )
    return;
  if (race.old !== null && replaySpecEdit(current.markdown, race.text, race.old) === undefined)
    return;
  const op =
    race.old === null
      ? { op: "delete", block: race.block }
      : { op: "replace", find: race.text, with: race.old };
  return {
    precondition: { document: current.token },
    delete_count: current.deleteCount,
    ops: [op],
  };
}

export function keptDraftEditMatchesBaseline(
  race: LandedDraftEdit,
  base: { version: number; markdown: string },
  candidate: { version: number; markdown: string }
) {
  return (
    candidate.version === race.version &&
    base.version < candidate.version &&
    replaySpecEdit(base.markdown, race.old, race.text) === candidate.markdown
  );
}
