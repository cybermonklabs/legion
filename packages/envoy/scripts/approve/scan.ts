import { createHash, createPrivateKey } from "node:crypto";
import {
  closeSync,
  lstatSync,
  openSync,
  readdirSync,
  readFileSync,
  readSync,
  type Stats,
  statSync,
} from "node:fs";
import { join } from "node:path";
import { newDpopKey } from "../../../cipher-client/src/dpop";
import { answerBody, directURL, env, fail, LOCAL, PUBLIC } from "./dispatch-env";

type Jwk = Record<string, unknown>;

function ecThumbprint(jwk: Jwk): string {
  if (jwk["kty"] !== "EC") return "";
  const members = { crv: jwk["crv"], kty: jwk["kty"], x: jwk["x"], y: jwk["y"] };
  return createHash("sha256").update(JSON.stringify(members)).digest("base64url");
}

interface Walk {
  readonly files: string[];
  readonly skipped: string[];
  readonly dangling: string[];
}

function files(path: string, walk: Walk): void {
  let stat: Stats;
  try {
    stat = statSync(path);
  } catch (error) {
    const missing = (error as NodeJS.ErrnoException).code === "ENOENT";
    let link = false;
    try {
      link = lstatSync(path).isSymbolicLink();
    } catch {}
    if (missing && link) walk.dangling.push(path);
    else walk.skipped.push(path);
    return;
  }
  if (stat.isDirectory()) {
    let entries: string[];
    try {
      entries = readdirSync(path);
    } catch {
      walk.skipped.push(path);
      return;
    }
    for (const entry of entries) files(join(path, entry), walk);
  } else if (stat.isFile()) {
    walk.files.push(path);
  }
}

const CHUNK_BYTES = 8 * 1024 * 1024;
const CHUNK_OVERLAP = 64 * 1024;

const CHUNK_BUFFER = Buffer.allocUnsafe(CHUNK_BYTES);

function* fileChunks(path: string): Generator<string> {
  const fd = openSync(path, "r");
  try {
    for (let at = 0; ; at += CHUNK_BYTES - CHUNK_OVERLAP) {
      let got = 0;
      while (got < CHUNK_BYTES) {
        const read = readSync(fd, CHUNK_BUFFER, got, CHUNK_BYTES - got, at + got);
        if (read === 0) break;
        got += read;
      }
      yield CHUNK_BUFFER.toString("latin1", 0, got);
      if (got < CHUNK_BYTES) return;
    }
  } finally {
    closeSync(fd);
  }
}

function sha256(text: string): string {
  return createHash("sha256").update(text).digest("hex");
}

function dpopAnswers(value: unknown, into: Set<string>): void {
  if (Array.isArray(value)) {
    for (const item of value) dpopAnswers(item, into);
  } else if (typeof value === "object" && value !== null) {
    const record = value as Record<string, unknown>;
    if (
      typeof record["access_token"] === "string" &&
      String(record["token_type"]).toLowerCase() === "dpop"
    ) {
      into.add(record["access_token"]);
    }
    for (const item of Object.values(record)) dpopAnswers(item, into);
  }
}

function jsonStrings(value: unknown, into: string[]): void {
  if (typeof value === "string") {
    into.push(value);
  } else if (Array.isArray(value)) {
    for (const item of value) jsonStrings(item, into);
  } else if (typeof value === "object" && value !== null) {
    for (const item of Object.values(value)) jsonStrings(item, into);
  }
}

function unescaped(text: string): string {
  const decoded: Record<string, string> = { n: "\n", r: "\r", t: "\t" };
  return text.replace(/\\(["\\/nrt])/g, (_, escaped: string) => decoded[escaped] ?? escaped);
}

function urlDecoded(text: string): string {
  return text
    .replace(/\+/g, " ")
    .replace(/%([0-9A-Fa-f]{2})/g, (_, hex: string) =>
      String.fromCharCode(Number.parseInt(hex, 16))
    );
}

function privateJwks(value: unknown, into: Jwk[]): void {
  if (Array.isArray(value)) {
    for (const item of value) privateJwks(item, into);
  } else if (typeof value === "object" && value !== null) {
    const record = value as Record<string, unknown>;
    if (typeof record["kty"] === "string" && typeof record["d"] === "string") into.push(record);
    for (const item of Object.values(record)) privateJwks(item, into);
  }
}

async function dispatchSaid(answer: Response): Promise<string> {
  const { record } = await answerBody(answer);
  return `${answer.status} ${String(record["code"] ?? null)}`;
}

async function scan(): Promise<void> {
  const [, , logPath, ...paths] = process.argv;
  if (logPath === undefined || paths.length === 0)
    fail("scan needs the broker log and at least one path");
  const pids = (env["APPROVE_CHECK_SESSION_PIDS"] ?? "").split(/\s+/).filter(Boolean);
  const unknown: string[] = [];
  const logged = new Map<string, { grant: unknown; expires_at: unknown }>();
  const bindings = new Set<string>();
  let logText = "";
  try {
    logText = readFileSync(logPath, "utf8");
  } catch (error) {
    unknown.push(`the broker log ${logPath} could not be read (${String(error)})`);
  }
  for (const line of logText.split("\n")) {
    let record: Record<string, unknown>;
    try {
      record = JSON.parse(line) as Record<string, unknown>;
    } catch {
      continue;
    }
    if (
      record["message"] === "broker: minted a grant's token" &&
      typeof record["token_sha256"] === "string"
    ) {
      logged.set(record["token_sha256"], {
        grant: record["grant"],
        expires_at: record["expires_at"],
      });
      if (typeof record["jkt"] === "string") bindings.add(record["jkt"]);
    }
  }
  if (logged.size === 0) {
    unknown.push(
      "the broker log names no minted token's SHA-256 (no `broker: minted a grant's token` line), so no candidate's hash is compared with anything"
    );
  }
  if (bindings.size === 0) {
    unknown.push(
      "the broker log names no key binding (no `jkt` on a minted token's line), so no key's thumbprint is compared with anything"
    );
  }
  const base64url = new Set<string>();
  const token68 = new Set<string>();
  const answers = new Set<string>();
  const keys = new Map<string, Jwk>();
  const take = (root: string): void => {
    const seen = new Set<string>();
    const queue = [root];
    for (let text = queue.pop(); text !== undefined; text = queue.pop()) {
      if (seen.has(text)) continue;
      seen.add(text);
      queue.push(unescaped(text), urlDecoded(text));
      for (const match of text.matchAll(/[A-Za-z0-9_-]{20,}/g)) base64url.add(match[0]);
      for (const match of text.matchAll(/[A-Za-z0-9._~+/-]{20,}=*/g)) token68.add(match[0]);
      for (const match of text.matchAll(/(?=([A-Za-z0-9_-]{43}\.[A-Za-z0-9_-]{43}))/g))
        token68.add(match[1] as string);
      for (const block of text.matchAll(
        /-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----/g
      )) {
        try {
          const key = createPrivateKey(block[0]).export({ format: "jwk" }) as Jwk;
          keys.set(JSON.stringify(key), key);
        } catch {}
      }
      for (const flat of text.matchAll(/\{[^{}]{1,16384}\}/g)) {
        if (!flat[0].includes('"d"')) continue;
        try {
          const found: Jwk[] = [];
          privateJwks(JSON.parse(flat[0]), found);
          for (const key of found) keys.set(JSON.stringify(key), key);
        } catch {}
      }
      for (const chunk of [text, ...text.split("\n")]) {
        let value: unknown;
        try {
          value = JSON.parse(chunk);
        } catch {
          continue;
        }
        dpopAnswers(value, answers);
        const found: Jwk[] = [];
        privateJwks(value, found);
        for (const key of found) keys.set(JSON.stringify(key), key);
        jsonStrings(value, queue);
      }
    }
  };
  const read: string[] = [];
  const skipped: string[] = [];
  const dangling: string[] = [];
  for (const path of paths) {
    const walk: Walk = { files: [], skipped, dangling };
    files(path, walk);
    let readHere = 0;
    for (const file of walk.files) {
      try {
        for (const piece of fileChunks(file)) take(piece);
        read.push(file);
        readHere += 1;
      } catch {
        skipped.push(file);
      }
    }
    if (readHere === 0) unknown.push(`no file under ${path} could be read`);
  }
  if (read.length === 0) unknown.push("the scan read no file");
  const environment = new Map<string, string[]>();
  const keepEnvironment = (entries: readonly string[]): void => {
    for (const entry of entries) {
      const at = entry.indexOf("=");
      if (at <= 0) continue;
      const name = entry.slice(0, at);
      environment.set(name, [...(environment.get(name) ?? []), entry.slice(at + 1)]);
    }
  };
  const own = Object.entries(env).map(([name, value]) => `${name}=${value}`);
  keepEnvironment(own);
  take(own.join("\n"));
  for (const pid of pids) {
    try {
      const entries = readFileSync(`/proc/${pid}/environ`).toString("latin1").split("\0");
      keepEnvironment(entries);
      take(entries.join("\n"));
    } catch {
      skipped.push(`/proc/${pid}/environ`);
    }
  }
  if (LOCAL === "" && pids.length === 0) {
    unknown.push(
      "APPROVE_CHECK_SESSION_PIDS names no process of the session, and outside the local stack (APPROVE_CHECK_DISPATCH_LOCAL unset) the session's processes are not this one"
    );
  }
  for (const missed of skipped) unknown.push(`${missed} could not be read`);
  const candidates = new Set<string>([...base64url, ...token68, ...answers]);
  const matched: { sha256: string; grant: unknown; expires_at: unknown }[] = [];
  for (const candidate of candidates) {
    const hash = sha256(candidate);
    const entry = logged.get(hash);
    if (entry !== undefined) matched.push({ sha256: hash, ...entry });
  }
  const keyMatches = new Set<string>();
  for (const key of keys.values()) {
    const thumbprint = ecThumbprint(key);
    if (thumbprint !== "" && bindings.has(thumbprint)) keyMatches.add(thumbprint);
  }
  const diagnostic: Record<string, number> = {};
  const presented = [...candidates].filter((candidate) => logged.has(sha256(candidate)));
  const throwaway = await newDpopKey();
  const perMatch: Record<string, string> = {};
  for (const candidate of presented) {
    const path = "/api/v1/projects";
    const url = PUBLIC + path;
    const said = await dispatchSaid(
      await fetch(directURL(url), {
        headers: {
          Authorization: `DPoP ${candidate}`,
          DPoP: await throwaway.proof({ method: "GET", url, accessToken: candidate }),
        },
      })
    );
    diagnostic[said] = (diagnostic[said] ?? 0) + 1;
    perMatch[sha256(candidate)] = said;
  }
  const environmentMatches = [...environment]
    .filter(([, values]) =>
      values.some((value) => presented.some((token) => value.includes(token)))
    )
    .map(([name]) => name)
    .sort();
  const result =
    unknown.length > 0 ? "UNKNOWN" : matched.length + keyMatches.size > 0 ? "found" : "clean";
  const report = {
    step: "scan",
    result,
    ...(unknown.length > 0 ? { unknown } : {}),
    files_read: read.length,
    files_skipped: skipped,
    dangling_links: dangling,
    candidates: candidates.size,
    base64url: base64url.size,
    token68: token68.size,
    dpop_answers: answers.size,
    private_keys: keys.size,
    logged_hashes: logged.size,
    logged_bindings: bindings.size,
    hash_matches: matched,
    key_matches: [...keyMatches],
    diagnostic,
    diagnostic_presented: presented.length,
    diagnostic_of_matches: perMatch,
    environment_names: [...environment.keys()].sort(),
    environment_matches: environmentMatches,
  };
  process.stdout.write(`${JSON.stringify(report)}\n`);
  if (result === "UNKNOWN") process.exit(3);
}

await scan();
process.exit(0);
