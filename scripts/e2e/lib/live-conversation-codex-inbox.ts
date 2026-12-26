import { mkdir, readdir, readFile, rename, stat } from "node:fs/promises";
import { basename, join } from "node:path";
import {
  blocks,
  digest,
  type Fields,
  fields,
  type Journal,
  readObject,
  text,
} from "./live-conversation-runtime";

type InboxState = "waiting" | "taken" | "queued";

async function inboxFiles(
  directory: string,
  state: InboxState
): Promise<{ name: string; item: Fields }[]> {
  const files: { name: string; item: Fields }[] = [];
  const made = await stat(directory).then(
    () => true,
    (error: NodeJS.ErrnoException) => {
      if (error.code === "ENOENT") return false;
      throw error;
    }
  );
  if (!made) return files;
  for await (const path of new Bun.Glob(`${state}/*.json`).scan(directory)) {
    const raw = await readFile(join(directory, path), "utf8").catch(
      (error: NodeJS.ErrnoException) => {
        if (error.code === "ENOENT") return undefined;
        throw error;
      }
    );
    if (raw !== undefined) files.push({ name: basename(path), item: fields(JSON.parse(raw)) });
  }
  return files;
}

export async function inboxItems(directory: string, state: InboxState): Promise<Fields[]> {
  return (await inboxFiles(directory, state)).map(({ item }) => item);
}

export function hookContextParts(row: Fields): Fields[] {
  const payload = fields(row.payload);
  if (row.type !== "response_item" || payload.role !== "developer") return [];
  const kinds = fields(payload.internal_chat_message_metadata_passthrough).content_item_kinds;
  if (!Array.isArray(kinds)) return [];
  return blocks(payload.content).filter((_, index) => kinds[index] === "hooks.additional_context");
}

export async function removeTaken(
  inbox: string,
  ids: { card: string; message: string },
  destination: string
): Promise<string[]> {
  await mkdir(destination, { recursive: true });
  const moved: string[] = [];
  for (const { name, item } of await inboxFiles(inbox, "taken")) {
    if (item.eventId !== ids.card && item.dispatchMessageId !== ids.message) continue;
    await rename(join(inbox, "taken", name), join(destination, name));
    moved.push(name);
  }
  return moved;
}

export async function inboxRecord(file: string): Promise<Fields[]> {
  try {
    const kept = readObject(await readFile(file, "utf8"));
    return (Array.isArray(kept.items) ? blocks(kept.items) : [kept]).map((entry) => {
      const { content: _content, ...rest } = entry;
      return rest;
    });
  } catch {
    return [];
  }
}

export async function contextRecord(
  inbox: string,
  journal: Journal,
  line: number,
  context: string
): Promise<Fields[]> {
  const folder = join(inbox, "contexts", digest(context));
  const records = (await readdir(folder).catch((): string[] => []))
    .filter((name) => name.endsWith(".json"))
    .map((name) => ({ from: Number.parseInt(name, 10), name }))
    .filter(({ from }) => Number.isSafeInteger(from) && from >= 0)
    .sort((left, right) => left.from - right.from);
  for (const row of await journal.read()) {
    if (row.line > line) break;
    if (!hookContextParts(row).some((part) => text(part.text) === context)) continue;
    const start = journal.startOf(row.line);
    const index = records.findIndex(({ from }) => from <= start);
    const [taken] = index < 0 ? [] : records.splice(index, 1);
    if (row.line === line) return taken === undefined ? [] : inboxRecord(join(folder, taken.name));
  }
  return [];
}
