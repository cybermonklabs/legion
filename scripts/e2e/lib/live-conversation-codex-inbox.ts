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

/** Where a delivery stands in a Codex session's inbox directory, `<PLUGIN_DATA>/codex-inbox/
 *  <thread>`, as `codex-inbox.ts` in packages/claude-envoy/src/codex lays it out: waiting for the
 *  running turn's PostToolUse hook, taken by a hook, or handed to `codex queue` at a turn's end. */
type InboxState = "waiting" | "taken" | "queued";

/** Each delivery file in `state` of inbox directory `directory`, by its file name; none where the
 *  plugin has made no such directory yet. */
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
        // Taken by the hook or a sweep meanwhile.
        if (error.code === "ENOENT") return undefined;
        throw error;
      }
    );
    if (raw !== undefined) files.push({ name: basename(path), item: fields(JSON.parse(raw)) });
  }
  return files;
}

/** The deliveries in `state` of the Codex session's inbox directory `directory`. */
export async function inboxItems(directory: string, state: InboxState): Promise<Fields[]> {
  return (await inboxFiles(directory, state)).map(({ item }) => item);
}

/** The parts of rollout row `row` that Codex marks as a hook's `additionalContext`. */
export function hookContextParts(row: Fields): Fields[] {
  const payload = fields(row.payload);
  if (row.type !== "response_item" || payload.role !== "developer") return [];
  const kinds = fields(payload.internal_chat_message_metadata_passthrough).content_item_kinds;
  if (!Array.isArray(kinds)) return [];
  return blocks(payload.content).filter((_, index) => kinds[index] === "hooks.additional_context");
}

/**
 * Moves out of the inbox's `taken/` into `destination` each file of the two deliveries `ids`
 * names, the card by its listener event id and the person's message by its Dispatch message id,
 * and answers the files' names. Step 6 removes those of one pair this way, so every other pair's
 * files, whatever their words, stay.
 */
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

/** A record the plugin kept of what it handed Codex, its words left out: the messages of a hook
 *  context (`contextRecord`), or whose message one line it queued was (`sent/<client id>.json`). */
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

/**
 * What the plugin kept of the hook context of text `context` on row `line` of the rollout
 * `journal` reads, from the session's inbox directory `inbox`; none where that row holds no such
 * context. Each hook writes its record under the digest of the text and the byte the rollout ended
 * at then (`contexts/<sha256>/<byte>-<random>.json`), and the plugin's reader (`recorded` in
 * `inboxDeliveries`, packages/claude-envoy/src/codex/codex-inbox.ts) asks of each context of the
 * text in rollout order, each taking the earliest record at or before the byte its row starts at
 * that no earlier one took. A hook handed no `transcript_path` writes none.
 */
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
