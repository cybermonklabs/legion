// A row's evidence keeps each session's transcript, also one the row left unreadable to every
// reader (`Session.unreadableTranscript`) for a session nothing resumes after its kill.
import { afterAll, expect, test } from "bun:test";
import { chmodSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { keepTranscript } from "./served-rows-run";

const directory = mkdtempSync(join(tmpdir(), "served-rows-run-"));

afterAll(() => {
  rmSync(directory, { recursive: true, force: true });
});

test("the evidence keeps a transcript the row left with no reader", () => {
  const transcript = join(directory, "session.jsonl");
  const kept = join(directory, "transcript.jsonl");
  writeFileSync(transcript, '{"type":"user"}\n', { mode: 0o600 });
  chmodSync(transcript, 0);
  keepTranscript(transcript, kept);
  expect(readFileSync(kept, "utf8")).toBe('{"type":"user"}\n');
});
