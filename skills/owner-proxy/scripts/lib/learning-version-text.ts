import { requireDispatchCut } from "./dispatch-ask.ts";
import { asObject, stringField } from "./json.ts";
import { timestampMicros } from "./timestamp.ts";

type Read = (path: string) => Promise<unknown>;

export class VersionTextMismatch extends Error {}

export async function readVisibleVersionBlocks(
  read: Read,
  artifact: string,
  number: number,
  immutable?: unknown
) {
  const root = `/api/v2/artifacts/${artifact}`;
  const metadata = asObject(await read(root));
  const createdAt = stringField(metadata, "created_at");
  const createdTime = timestampMicros(createdAt);
  if (metadata?.id !== artifact || createdTime === undefined) {
    throw new VersionTextMismatch(`Dispatch did not identify when ${artifact} became visible`);
  }
  const version = asObject(immutable ?? (await read(`${root}/versions/${number}`)));
  const versionAt = stringField(version, "created_at");
  const versionTime = timestampMicros(versionAt);
  if (
    version?.number !== number ||
    versionTime === undefined ||
    typeof version.markdown !== "string"
  ) {
    throw new VersionTextMismatch(
      `Dispatch did not return immutable version ${number} of ${artifact}`
    );
  }
  const cut = number === 1 && createdTime > versionTime ? createdAt : versionAt;
  const path = `${root}?include=text,blocks&as_of=${encodeURIComponent(cut)}`;
  const answer = await read(path);
  requireDispatchCut(answer, cut, path);
  const text = asObject(answer);
  if (
    text?.id !== artifact ||
    text.version !== number ||
    text.markdown !== version.markdown ||
    !Array.isArray(text.blocks)
  ) {
    throw new VersionTextMismatch(
      `Dispatch did not return the exact blocks of version ${number} of ${artifact}`
    );
  }
  if (text.unsettled !== false)
    throw new Error(`Dispatch has not settled the blocks of version ${number} of ${artifact}`);
  return { text, cut };
}
