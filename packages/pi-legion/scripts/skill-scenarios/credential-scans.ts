/**
 * The scans the stage (rebuild.ts `rebuild`) runs over a case's bundle before it stages it: the
 * public leak check (`scanWithLeakGuard`, `legion leak-check text`), or, for a case whose
 * `world.scan` is `credentials`, the credentials form (`scanForCredentials`, `legion leak-check
 * credentials`), each fed the bundle's keys and strings as written and as decoded (`scanLines`).
 * Neither lets what matched reach a record.
 */

export type ScanResult = "clean" | "refused";
/** The credentials form's answer (`scanForCredentials`): on a refusal, the ids of the rules that
 * matched, and never the text they matched. */
export type CredentialScan = { result: ScanResult; rules: readonly string[] };

/** Scan the bundle's keys and strings as written, plus the decoded strings of any JSON text.
 * Like the leak guard's rawAndJSON, use tokens so duplicate keys do not discard values. Also
 * read JSON embedded in other text, and scan base64 bodies as UTF-8 text. */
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

function* scanString(text: string): Generator<string> {
  yield `${text}\n`;
  let base64At = -1;
  let start = -1;
  // Each unescaped quote ends one candidate and starts the next. The slices we parse only
  // overlap at that quote, so a failed parse cannot cause a rescan of the rest of the line.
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
    const after = skipJsonSpace(text, end + 1);
    if (text[after] === ":") {
      yield `${decoded}\n`;
      if (decoded === "bodyBase64") base64At = skipJsonSpace(text, after + 1);
    } else {
      yield* scanString(decoded);
      if (previous === base64At) yield* scanString(Buffer.from(decoded, "base64").toString("utf8"));
    }
  }
}

function skipJsonSpace(text: string, start: number): number {
  let at = start;
  while (at < text.length && " \t\n\r".includes(text.charAt(at))) at++;
  return at;
}

/** The bundle's scan lines (`scanLines`) as a stream for a scanner's stdin, read as it reads. */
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
  // The guard's stderr can include what matched. It must not reach a record or the Job log.
  switch (await proc.exited) {
    case 0:
      return "clean";
    case 3:
      return "refused";
    default:
      throw new Error("legion leak-check text could not scan the rebuilt case");
  }
}

/** The last line of the credentials form's refusal: the id of every rule that matched, each once,
 * joined by commas, however many findings the lines above it show. */
const CREDENTIAL_RULES = /^ {2}rules: ([a-z0-9][a-z0-9._-]*(?:,[a-z0-9][a-z0-9._-]*)*)$/m;

/**
 * The scan of a case whose `world.scan` is `credentials`: `<legion> leak-check credentials
 * "rebuilt case"` over the lines `scanWithLeakGuard` feeds the public check. The form runs
 * gitleaks' default rule set and two rules of its own, for Dispatch's agent token and for a secret
 * assigned to an upper-case name, with the allowlists of a Dispatch document token, a personal
 * token's id and an SSH key's fingerprint
 * (packages/daemon/internal/leakguard's CheckCredentials), so
 * it refuses credentials and private keys and passes a customer's name or a private name, which
 * may stay in the build bucket; it exits as the text form does. Its refusal prints the line and
 * the id of each rule that matched, to 40 lines, and a last line that names every rule that
 * matched (CREDENTIAL_RULES), never the text. Its stderr is read for that line alone, so nothing
 * else of it reaches the record; a refusal without it is a form this stage cannot read.
 */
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
