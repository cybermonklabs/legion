import { readdir, readFile } from "node:fs/promises";
import * as path from "node:path";
import { endsWhole, type Writer, writtenLines } from "@legion/test-fixtures/transcript-lines";
import { until } from "@legion/test-fixtures/wait";

async function soleTranscript(sessions: string): Promise<string | undefined> {
  const files = (await readdir(sessions, { recursive: true })).filter((file) =>
    file.endsWith(".jsonl")
  );
  return files.length === 1 ? path.join(sessions, files[0] ?? "") : undefined;
}

export async function transcriptEntries(
  sessions: string,
  customType: string,
  writer: Writer
): Promise<Record<string, unknown>[]> {
  const file = await soleTranscript(sessions);
  if (file === undefined) return [];
  return writtenLines(await readFile(file, "utf8"), writer)
    .map((line): unknown => JSON.parse(line))
    .flatMap((entry) =>
      typeof entry === "object" &&
      entry !== null &&
      "customType" in entry &&
      entry.customType === customType
        ? [entry as Record<string, unknown>]
        : []
    );
}

export async function transcriptSettled(sessions: string): Promise<boolean> {
  const file = await soleTranscript(sessions);
  if (file === undefined) return true;
  return endsWhole(await readFile(file, "utf8"));
}

export async function awaitSettled(sessions: string): Promise<void> {
  await until(`the transcript under ${sessions} to end on a whole line`, () =>
    transcriptSettled(sessions)
  );
}
