// jsonl.ts - reading and writing the run's JSONL files one line at a time.
import { closeSync, openSync, readSync, writeSync } from "node:fs";
import { StringDecoder } from "node:string_decoder";

/** The lines of a file, holding one at a time: a production input set can pass the largest
 *  string a runtime makes. A last line with no line feed after it is a line too. */
export function* lines(path: string): Generator<string> {
  const handle = openSync(path, "r");
  try {
    const chunk = Buffer.allocUnsafe(1 << 20);
    const decoder = new StringDecoder("utf8");
    let rest = "";
    while (true) {
      const read = readSync(handle, chunk, 0, chunk.length, null);
      if (read === 0) break;
      rest += decoder.write(chunk.subarray(0, read));
      let start = 0;
      let newline = rest.indexOf("\n", start);
      while (newline !== -1) {
        yield rest.slice(start, newline);
        start = newline + 1;
        newline = rest.indexOf("\n", start);
      }
      rest = rest.slice(start);
    }
    rest += decoder.end();
    if (rest !== "") yield rest;
  } finally {
    closeSync(handle);
  }
}

/** Each non-blank line of a file, parsed. A line that is no JSON is named by its number alone:
 *  the parser's own message can quote it, and a production input is a stored text. */
export function* records<T>(path: string): Generator<T> {
  let number = 0;
  for (const line of lines(path)) {
    number++;
    if (line.trim() === "") continue;
    let value: T;
    try {
      value = JSON.parse(line) as T;
    } catch {
      throw new Error(`${path}: line ${number} is no JSON`);
    }
    yield value;
  }
}

export function jsonlWriter(path: string) {
  const handle = openSync(path, "w");
  return {
    write(value: unknown) {
      const text = `${JSON.stringify(value)}\n`;
      // On a full disk writeSync writes what fits and returns the short count instead of throwing.
      if (writeSync(handle, text) !== Buffer.byteLength(text)) {
        throw new Error(`short write to ${path}`);
      }
    },
    close: () => closeSync(handle),
  };
}
