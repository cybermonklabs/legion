import { field, stringField, stringsField } from "../../lib/json.ts";
import { CTX_READ_TIMEOUT_MS, type RunCtx } from "./ctx.ts";
import { sha256Hex } from "./frontmatter.ts";
import { editRecord, type RecordChange, RecordEditError } from "./record-edit.ts";

const PUT_TIMEOUT_MS = 120_000;

export type WriteOutcome =
  | "written"
  | "unchanged"
  | "planned"
  | "stale"
  | "refused"
  | "not_written"
  | "unknown";

export interface WriteResult {
  result: WriteOutcome;
  sha_before: string | null;
  sha_after: string | null;
  sha_expected: string | null;
  reverse: string | null;
  findings: string[];
}

export interface ShownRecord {
  ok: boolean;
  path: string;
  sha256: string;
  text: string;
}

export async function showRecord(run: RunCtx, path: string): Promise<ShownRecord> {
  const answer = await run(["--json", "record", "show", path], {
    timeoutMs: CTX_READ_TIMEOUT_MS,
  });
  const missing = { ok: false, path, sha256: "", text: "" };
  if (answer.code !== 0) return missing;
  let data: unknown;
  try {
    data = field(JSON.parse(answer.stdout), "data");
  } catch {
    return missing;
  }
  if (typeof field(data, "text") !== "string") return missing;
  const text = stringField(data, "text");
  return { ok: true, path, sha256: sha256Hex(text), text };
}

export interface WriteRequest {
  path: string;
  expect: string;
  entry: string;
  change: RecordChange;
  reverseOf?: (before: ShownRecord, shaAfter: string) => string;
  // Edit and answer as a write would, with sha_expected and the reverse, and put nothing.
  dryRun?: boolean;
}

function failure(result: WriteOutcome, over: Partial<WriteResult> = {}): WriteResult {
  return {
    result,
    sha_before: null,
    sha_after: null,
    sha_expected: null,
    reverse: null,
    findings: [],
    ...over,
  };
}

function findingsOf(stdout: string): { message: string; findings: string[] } {
  let error: unknown;
  try {
    error = field(JSON.parse(stdout), "error");
  } catch {
    return { message: "", findings: [] };
  }
  const findings = [...stringsField(error, "findings"), ...stringsField(error, "details")];
  return { message: stringField(error, "message"), findings };
}

export async function runWrite(run: RunCtx, request: WriteRequest): Promise<WriteResult> {
  const { path, expect, entry } = request;
  const before = await showRecord(run, path);
  if (!before.ok) return failure("not_written");
  if (before.sha256 !== expect) return failure("stale", { sha_before: before.sha256 });

  let text: string;
  try {
    text = editRecord(before.text, request.change);
  } catch (error) {
    if (!(error instanceof RecordEditError)) throw error;
    return failure("refused", { sha_before: before.sha256, findings: [error.message] });
  }
  const shaExpected = sha256Hex(text);
  const landed = (sha: string): WriteResult => ({
    result: "written",
    sha_before: before.sha256,
    sha_after: sha,
    sha_expected: shaExpected,
    reverse: request.reverseOf?.(before, sha) ?? null,
    findings: [],
  });
  if (text === before.text) {
    return { ...landed(expect), result: "unchanged", reverse: null };
  }
  if (request.dryRun) return { ...landed(shaExpected), result: "planned", sha_after: null };

  const put = await run(["--json", "record", "put", path, "-", "--expect-sha256", expect], {
    timeoutMs: PUT_TIMEOUT_MS,
    session: `owner-proxy.graph_items.${entry}`,
    stdin: text,
  });
  const readBack = async (lost: boolean): Promise<WriteResult> => {
    const after = await showRecord(run, path);
    if (after.ok && after.sha256 === shaExpected) return landed(shaExpected);
    const over = { sha_before: before.sha256, sha_expected: shaExpected };
    if (lost && after.ok && after.sha256 === expect) return failure("not_written", over);
    return failure("unknown", {
      ...over,
      sha_after: after.ok ? after.sha256 : null,
      reverse: request.reverseOf?.(before, shaExpected) ?? null,
    });
  };
  if (put.timedOut || put.code === null) return readBack(true);
  if (put.code === 0) return readBack(false);
  const { message, findings } = findingsOf(put.stdout);
  if (message.startsWith("stale_record")) {
    return failure("stale", { sha_before: before.sha256, sha_expected: shaExpected });
  }
  if (findings.length > 0) {
    return failure("refused", { sha_before: before.sha256, sha_expected: shaExpected, findings });
  }
  return readBack(true);
}
