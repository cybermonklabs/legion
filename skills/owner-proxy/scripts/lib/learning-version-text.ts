import { asObject, stringField } from "./json.ts";
import { timestampMicros } from "./timestamp.ts";

type Read = (path: string) => Promise<unknown>;

export async function readVisibleVersionBlocks(
  read: Read,
  artifact: string,
  number: number,
  immutable?: unknown
) {
  const root = `/api/v1/artifacts/${artifact}`;
  const version = asObject(immutable ?? (await read(`${root}/versions/${number}`)));
  const versionAt = stringField(version, "created_at");
  const versionTime = timestampMicros(versionAt);
  if (
    version?.number !== number ||
    versionTime === undefined ||
    typeof version.markdown !== "string"
  ) {
    throw new Error(`Dispatch did not return immutable version ${number} of ${artifact}`);
  }
  let cut = versionAt;
  if (number === 1) {
    const metadata = asObject(await read(root));
    const createdAt = stringField(metadata, "created_at");
    const createdTime = timestampMicros(createdAt);
    if (metadata?.id !== artifact || createdTime === undefined) {
      throw new Error(`Dispatch did not identify when ${artifact} became visible`);
    }
    if (createdTime > versionTime) cut = createdAt;
  }
  const path = `${root}/text?blocks=true&as_of=${encodeURIComponent(cut)}`;
  const text = asObject(await read(path));
  if (text?.version !== number || text.markdown !== version.markdown || text.unsettled === true) {
    throw new Error(`Dispatch did not return the exact blocks of version ${number} of ${artifact}`);
  }
  return { text, cut };
}
