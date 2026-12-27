export type ScanResult = "clean" | "refused";
export type CredentialScan = { result: ScanResult; rules: readonly string[] };

function* scanLines(value: unknown): Generator<string> {
  if (typeof value === "string") {
    yield* scanString(value);
  } else if (Array.isArray(value)) {
    for (const item of value) yield* scanLines(item);
  } else if (value !== null && typeof value === "object") {
    for (const [key, item] of Object.entries(value)) {
      yield `${key}\n`;
      yield* scanLines(item);
      if (key === "bodyBase64" && typeof item === "string") {
        yield* scanLines(Buffer.from(item, "base64").toString("utf8"));
      }
    }
  }
}

export interface JsonString {
  start: number;
  end: number;
  decoded: string;
}

/** Each JSON string that stands in `text`, whether or not all of `text` is JSON, including the text between two quotes when that text parses as a JSON string, as quoted prose does. `text.slice(start, end)` is what stands between its quotes. */
export function* jsonStrings(text: string): Generator<JsonString> {
  let start = -1;
  for (let end = 0; end < text.length; end++) {
    const char = text[end];
    if (char === "\\" && text.charCodeAt(end + 1) >= 32) {
      end++;
      continue;
    }
    if (text.charCodeAt(end) < 32) start = -1;
    if (char !== '"') continue;
    const previous = start;
    start = end;
    if (previous === -1) continue;
    let decoded: string;
    try {
      decoded = JSON.parse(text.slice(previous, end + 1));
    } catch {
      continue;
    }
    yield { start: previous + 1, end, decoded };
  }
}

function* scanString(text: string): Generator<string> {
  yield `${text}\n`;
  let base64At = -1;
  for (const { start, end, decoded } of jsonStrings(text)) {
    const after = skipJsonSpace(text, end + 1);
    if (text[after] === ":") {
      yield `${decoded}\n`;
      if (decoded === "bodyBase64") base64At = skipJsonSpace(text, after + 1);
    } else {
      yield* scanString(decoded);
      if (start - 1 === base64At)
        yield* scanString(Buffer.from(decoded, "base64").toString("utf8"));
    }
  }
}

function skipJsonSpace(text: string, start: number): number {
  let at = start;
  while (at < text.length && " \t\n\r".includes(text.charAt(at))) at++;
  return at;
}

function scanInput(bundle: unknown): ReadableStream<Uint8Array> {
  const lines = scanLines(bundle);
  const encoder = new TextEncoder();
  return new ReadableStream({
    pull(controller) {
      const line = lines.next();
      if (line.done) controller.close();
      else controller.enqueue(encoder.encode(line.value));
    },
  });
}

export async function scanWithLeakGuard(file: string, legion = "legion"): Promise<ScanResult> {
  const proc = Bun.spawn([legion, "leak-check", "text", "rebuilt case"], {
    stdin: scanInput(await Bun.file(file).json()),
    stdout: "ignore",
    stderr: "ignore",
  });
  switch (await proc.exited) {
    case 0:
      return "clean";
    case 3:
      return "refused";
    default:
      throw new Error("legion leak-check text could not scan the rebuilt case");
  }
}

const CREDENTIAL_RULES = /^ {2}rules: ([a-z0-9][a-z0-9._-]*(?:,[a-z0-9][a-z0-9._-]*)*)$/m;

export async function scanForCredentials(file: string, legion: string): Promise<CredentialScan> {
  const proc = Bun.spawn([legion, "leak-check", "credentials", "rebuilt case"], {
    stdin: scanInput(await Bun.file(file).json()),
    stdout: "ignore",
    stderr: "pipe",
  });
  const [code, report] = await Promise.all([proc.exited, new Response(proc.stderr).text()]);
  const rules = code === 3 ? CREDENTIAL_RULES.exec(report)?.[1]?.split(",") : [];
  if ((code === 0 || code === 3) && rules !== undefined) {
    return { result: code === 0 ? "clean" : "refused", rules };
  }
  throw new Error(
    `legion leak-check credentials could not scan the rebuilt case (exit ${code}${code === 3 ? ", and no line of the rules that matched" : ""}); a legion without the credentials form exits 2, so point SKILL_REBUILD_LEGION at one built from this checkout`
  );
}
