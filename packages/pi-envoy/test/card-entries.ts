import { readFile } from "node:fs/promises";
import { endsWhole, type Writer, writtenLines } from "@legion/test-fixtures/transcript-lines";
import { until } from "@legion/test-fixtures/wait";

function cardLines(text: string, writer: Writer): string[] {
  return writtenLines(text, writer).filter(
    (line) => line.includes('"custom_message"') && line.includes('"envoy-message"')
  );
}

export async function readCardLines(file: string, writer: Writer): Promise<string[]> {
  const text = await until(`the session file ${file} to end on a finished line`, async () => {
    const read = await readFile(file, "utf8");
    return writer === "gone" || endsWhole(read) ? { read } : undefined;
  });
  return cardLines(text.read, writer);
}
