import type { Dirent } from "node:fs";
import { readdir, readFile } from "node:fs/promises";
import { Agent, request } from "node:http";
import { join } from "node:path";

export const ARCHIVE_ENV = "SESSION_ARCHIVE";
const ARCHIVE_KEEP_DAYS = 14;
const DAY_MS = 86_400_000;
const STORAGE_HOST = "storage.googleapis.com";
const METADATA_HOST = "metadata.google.internal";
const METADATA_TOKEN_PATH = "/computeMetadata/v1/instance/service-accounts/default/token";
const METADATA_HOST_VAR = "GCE_METADATA_HOST";
const STORAGE_HOST_VAR = "STORAGE_EMULATOR_HOST";
const LOOPBACK_HOST = /^(?:127(?:\.\d{1,3}){3}|\[::1\]|localhost):\d{1,5}$/;
export const ARCHIVE_TIMEOUT_ENV = "SESSION_ARCHIVE_TIMEOUT_MS";
const DEFAULT_ARCHIVE_TIMEOUT_MS = 120_000;
const TIMEOUT_MS = /^[1-9]\d{0,8}$/;

export function archiveTimeoutMs(value: string): number | null {
  if (value === "") return DEFAULT_ARCHIVE_TIMEOUT_MS;
  return TIMEOUT_MS.test(value) ? Number(value) : null;
}

const ARCHIVE_READERS = 16;
const MANIFEST_NAME = /^(\d+)-[0-9a-f]+-[0-9a-f]+\.json$/;
const SESSION_STEM = /^\d{4}-\d{2}-\d{2}T\d{2}-\d{2}-\d{2}-\d{3}Z_([^./\\]+)(?:\.[^/\\]*)?$/;
const ARTIFACT_KIND = "artifact";

export class ArchiveError extends Error {}

interface ArchivedRow {
  readonly key: string;
  readonly kind: string;
  readonly mtimeMs: number;
  readonly object: string;
  readonly generation: number | null;
  readonly size: number;
  readonly sha256: string;
  readonly contentLen: number;
}

interface Manifest {
  readonly database?: unknown;
  readonly session_id?: unknown;
  readonly finished_at_us?: unknown;
  readonly rows?: unknown;
}

interface ManifestRow {
  readonly key?: unknown;
  readonly kind?: unknown;
  readonly mtime_ms?: unknown;
  readonly object?: unknown;
  readonly generation?: unknown;
  readonly size?: unknown;
  readonly sha256?: unknown;
  readonly content_len?: unknown;
}

interface TokenAnswer {
  readonly access_token?: unknown;
  readonly expires_in?: unknown;
}

interface ObjectPage {
  readonly items?: unknown;
  readonly nextPageToken?: unknown;
}

interface NamedObject {
  readonly name?: unknown;
}

interface ObjectStore {
  names(prefix: string): Promise<readonly string[]>;
  get(name: string, generation: number | null): Promise<Uint8Array>;
}

interface Answer {
  readonly status: number;
  readonly body: Uint8Array;
}

const unproxied = new Agent({ keepAlive: false });

function plainGet(
  url: string,
  headers: Record<string, string>,
  timeoutMs: number
): Promise<Answer> {
  const { promise, resolve, reject } = Promise.withResolvers<Answer>();
  const call = request(url, { agent: unproxied, method: "GET", headers }, (answer) => {
    const chunks: Buffer[] = [];
    answer.on("data", (chunk: Buffer) => chunks.push(chunk));
    answer.on("end", () => {
      clearTimeout(deadline);
      resolve({ status: answer.statusCode ?? 0, body: Buffer.concat(chunks) });
    });
    answer.on("error", failed);
  });
  const failed = (error: unknown): void => {
    clearTimeout(deadline);
    reject(error);
  };
  const deadline = setTimeout(() => {
    reject(new Error(`no whole answer within ${timeoutMs} ms`));
    call.destroy();
  }, timeoutMs);
  call.on("error", failed);
  call.end();
  return promise;
}

async function tlsGet(
  url: string,
  headers: Record<string, string>,
  timeoutMs: number
): Promise<Answer> {
  const answer = await fetch(url, { headers, signal: AbortSignal.timeout(timeoutMs) });
  return { status: answer.status, body: new Uint8Array(await answer.arrayBuffer()) };
}

function bucketStore(bucket: string, timeoutMs: number): ObjectStore {
  const metadataHost = (process.env[METADATA_HOST_VAR] ?? "").trim() || METADATA_HOST;
  const tokenUrl = `http://${metadataHost}${METADATA_TOKEN_PATH}`;
  const storageHost = (process.env[STORAGE_HOST_VAR] ?? "").trim();
  if (storageHost !== "" && !LOOPBACK_HOST.test(storageHost)) {
    throw new ArchiveError(
      `${STORAGE_HOST_VAR} names no loopback host and port, so the archive was not read`
    );
  }
  const [storageUrl, storageGet] =
    storageHost === ""
      ? [`https://${STORAGE_HOST}/storage/v1`, tlsGet]
      : [`http://${storageHost}/storage/v1`, plainGet];
  let held: { readonly token: string; readonly until: number } | null = null;
  const accessToken = async (): Promise<string> => {
    if (held !== null && held.until > Date.now()) return held.token;
    let answer: Answer;
    try {
      answer = await plainGet(tokenUrl, { "Metadata-Flavor": "Google" }, timeoutMs);
    } catch {
      throw new ArchiveError("the session archive: the metadata server could not be reached");
    }
    if (answer.status !== 200) {
      throw new ArchiveError(
        `the session archive: the metadata server answered HTTP ${answer.status} for a token`
      );
    }
    let body: TokenAnswer;
    try {
      body = JSON.parse(new TextDecoder().decode(answer.body)) ?? {};
    } catch {
      throw new ArchiveError("the session archive: the metadata server gave no access token");
    }
    const token = body.access_token;
    if (typeof token !== "string" || token === "" || /[\r\n]/.test(token)) {
      throw new ArchiveError("the session archive: the metadata server's answer holds no token");
    }
    const seconds = body.expires_in;
    const lasts = typeof seconds === "number" ? Math.max(0, seconds - 60) : 0;
    held = { token, until: Date.now() + lasts * 1_000 };
    return token;
  };
  const ask = async (
    path: string,
    query: Record<string, string>,
    what: string
  ): Promise<Uint8Array> => {
    const token = await accessToken();
    const url = `${storageUrl}/b/${encodeURIComponent(bucket)}/o${path}?${new URLSearchParams(query)}`;
    let answer: Answer;
    try {
      answer = await storageGet(url, { Authorization: `Bearer ${token}` }, timeoutMs);
    } catch {
      throw new ArchiveError(`the session archive: ${what}: the bucket could not be reached`);
    }
    if (answer.status !== 200) {
      throw new ArchiveError(`the session archive: ${what}: HTTP ${answer.status}`);
    }
    return answer.body;
  };
  return {
    async names(prefix) {
      const found: string[] = [];
      let page: string | undefined;
      do {
        const query: Record<string, string> = {
          prefix,
          maxResults: "1000",
          fields: "items(name),nextPageToken",
          ...(page === undefined ? {} : { pageToken: page }),
        };
        const what = `list ${prefix}`;
        let listing: unknown;
        try {
          listing = JSON.parse(new TextDecoder().decode(await ask("", query, what)));
        } catch (error) {
          if (error instanceof ArchiveError) throw error;
          throw new ArchiveError(`the session archive: ${what}: no listing came back`);
        }
        if (typeof listing !== "object" || listing === null || Array.isArray(listing)) {
          throw new ArchiveError(`the session archive: ${what}: the page is no listing`);
        }
        const { items, nextPageToken }: ObjectPage = listing;
        if (items !== undefined && !Array.isArray(items)) {
          throw new ArchiveError(`the session archive: ${what}: the page's items are no list`);
        }
        if (
          nextPageToken !== undefined &&
          (typeof nextPageToken !== "string" || nextPageToken === "")
        ) {
          throw new ArchiveError(`the session archive: ${what}: the page's next token is no token`);
        }
        for (const item of items ?? []) {
          const named: NamedObject = item ?? {};
          if (typeof named.name !== "string") {
            throw new ArchiveError(`the session archive: ${what}: an object with no name`);
          }
          found.push(named.name);
        }
        page = nextPageToken;
      } while (page !== undefined);
      return found.sort();
    },
    async get(name, generation) {
      const query: Record<string, string> = {
        alt: "media",
        ...(generation === null ? {} : { generation: String(generation) }),
      };
      return await ask(`/${encodeURIComponent(name)}`, query, `read ${name}`);
    },
  };
}

function directoryStore(root: string): ObjectStore {
  let rootListed: Promise<void> | null = null;
  const rootReadable = (): Promise<void> => {
    rootListed ??= readdir(root).then(
      () => undefined,
      () => {
        throw new ArchiveError("the session archive: its directory is missing or cannot be listed");
      }
    );
    return rootListed;
  };
  return {
    async names(prefix) {
      await rootReadable();
      const base = prefix.slice(0, prefix.lastIndexOf("/") + 1);
      const found: string[] = [];
      const walk = async (under: string): Promise<void> => {
        let entries: Dirent[];
        try {
          entries = await readdir(join(root, ...under.split("/")), { withFileTypes: true });
        } catch (error) {
          const missing = typeof error === "object" && error !== null && "code" in error;
          if (under === base && missing && error.code === "ENOENT") return;
          throw new ArchiveError("the session archive: its directory could not be listed");
        }
        for (const entry of entries) {
          const name = `${under}${entry.name}`;
          if (!name.startsWith(prefix) || name === ".meta") continue;
          if (entry.isDirectory()) await walk(`${name}/`);
          else if (entry.isFile() && !name.endsWith(".part")) found.push(name);
        }
      };
      await walk(base);
      return found.sort();
    },
    async get(name) {
      const parts = name.split("/");
      if (name === "" || parts[0] === ".meta" || parts.some((part) => /^\.{0,2}$/.test(part))) {
        throw new ArchiveError(`the session archive: ${name} can be no object of a directory`);
      }
      try {
        return await readFile(join(root, ...parts));
      } catch {
        throw new ArchiveError(`the session archive: ${name} could not be read`);
      }
    },
  };
}

function leaseRoot(key: string): string | null {
  for (const part of key.split("/")) {
    const match = SESSION_STEM.exec(part);
    if (match !== null) return match[1] as string;
  }
  return null;
}

function archivedRow(name: string, row: ManifestRow): ArchivedRow {
  const { key, kind, object, sha256 } = row;
  const { mtime_ms: mtimeMs, generation, size, content_len: contentLen } = row;
  if (
    typeof key !== "string" ||
    key === "" ||
    typeof kind !== "string" ||
    typeof object !== "string" ||
    object === "" ||
    typeof sha256 !== "string" ||
    typeof mtimeMs !== "number" ||
    typeof size !== "number" ||
    typeof contentLen !== "number" ||
    contentLen < 0 ||
    contentLen > size
  ) {
    throw new ArchiveError(`the session archive: ${name} holds a row this reader cannot read`);
  }
  return {
    key,
    kind,
    mtimeMs,
    object,
    generation: typeof generation === "number" ? generation : null,
    size,
    sha256,
    contentLen,
  };
}

async function mapped<T, R>(
  items: readonly T[],
  atOnce: number,
  work: (item: T) => Promise<R>
): Promise<R[]> {
  const done: R[] = new Array<R>(items.length);
  let next = 0;
  const reader = async (): Promise<void> => {
    for (let mine = next++; mine < items.length; mine = next++) {
      done[mine] = await work(items[mine] as T);
    }
  };
  await Promise.all(Array.from({ length: Math.min(atOnce, items.length) }, reader));
  return done;
}

export interface Archive {
  rows(sinceMs: number): Promise<readonly ArchivedRow[]>;
  row(key: string): Promise<ArchivedRow | null>;
  text(row: ArchivedRow): Promise<string>;
}

function archiveOf(store: ObjectStore, database: string): Archive {
  let listed: Map<string, [number, string][]> | null = null;
  const held = new Map<string, readonly ArchivedRow[] | null>();

  const listing = async (prefix: string): Promise<Map<string, [number, string][]>> => {
    const by = new Map<string, [number, string][]>();
    for (const name of await store.names(prefix)) {
      const parts = name.split("/");
      const match = parts.length === 4 ? MANIFEST_NAME.exec(parts[3] as string) : null;
      if (match === null) continue;
      const sessionId = parts[2] as string;
      const at = Number(match[1]);
      const names = by.get(sessionId);
      if (names === undefined) by.set(sessionId, [[at, name]]);
      else names.push([at, name]);
    }
    return by;
  };

  const read = async (
    name: string,
    sessionId: string
  ): Promise<{ finished: number; rows: readonly ArchivedRow[] }> => {
    let manifest: Manifest;
    try {
      manifest = JSON.parse(new TextDecoder().decode(await store.get(name, null))) ?? {};
    } catch (error) {
      if (error instanceof ArchiveError) throw error;
      throw new ArchiveError(`the session archive: ${name} is no JSON`);
    }
    if (manifest.database !== database || manifest.session_id !== sessionId) {
      throw new ArchiveError(`the session archive: ${name} is no manifest of that session`);
    }
    const rows = manifest.rows;
    if (!Array.isArray(rows)) {
      throw new ArchiveError(`the session archive: ${name} names no rows`);
    }
    const finished = manifest.finished_at_us;
    return {
      finished: typeof finished === "number" ? finished : 0,
      rows: rows.map((row) => archivedRow(name, row ?? {})),
    };
  };

  const newest = async (
    sessionId: string,
    names: readonly (readonly [number, string])[]
  ): Promise<readonly ArchivedRow[]> => {
    const top = Math.max(...names.map(([at]) => at));
    const found: { name: string; finished: number; rows: readonly ArchivedRow[] }[] = [];
    for (const [, name] of names.filter(([at]) => at === top).sort()) {
      found.push({ name, ...(await read(name, sessionId)) });
    }
    const last = Math.max(...found.map(({ finished }) => finished));
    const ties = found.filter(({ finished }) => finished === last);
    const [chosen] = ties;
    if (ties.length !== 1 || chosen === undefined) {
      throw new ArchiveError(
        `the session archive: no one newest manifest of ${sessionId}: ` +
          found.map(({ name }) => name).join(", ")
      );
    }
    return chosen.rows;
  };

  const manifestRows = async (sessionId: string): Promise<readonly ArchivedRow[] | null> => {
    const known = held.get(sessionId);
    if (known !== undefined) return known;
    const names = (listed ?? (await listing(`manifests/${database}/${sessionId}/`))).get(sessionId);
    const rows = names === undefined || names.length === 0 ? null : await newest(sessionId, names);
    held.set(sessionId, rows);
    return rows;
  };

  return {
    async rows(sinceMs) {
      if (listed === null) listed = await listing(`manifests/${database}/`);
      const ids = [...listed]
        .filter(([, names]) => names.some(([at]) => at >= sinceMs))
        .map(([sessionId]) => sessionId)
        .sort();
      return (await mapped(ids, ARCHIVE_READERS, manifestRows)).flatMap((rows) => rows ?? []);
    },
    async row(key) {
      const sessionId = leaseRoot(key);
      const rows = sessionId === null ? null : await manifestRows(sessionId);
      return rows?.find((row) => row.key === key) ?? null;
    },
    async text(row) {
      const data = await store.get(row.object, row.generation);
      const sha256 = new Bun.CryptoHasher("sha256").update(data).digest("hex");
      if (data.length !== row.size || sha256 !== row.sha256) {
        throw new ArchiveError(
          `the session archive: ${row.object} does not read back as its manifest has it`
        );
      }
      return new TextDecoder().decode(
        row.kind === ARTIFACT_KIND ? data.subarray(0, row.contentLen) : data
      );
    },
  };
}

export function openArchive(spec: string, database: string, timeoutMs: number): Archive {
  const bucket = spec.startsWith("gs://") ? spec.slice(5).replace(/^\/+|\/+$/g, "") : "";
  if (bucket !== "") return archiveOf(bucketStore(bucket, timeoutMs), database);
  const root = spec.startsWith("dir:") ? spec.slice(4) : "";
  if (root !== "") return archiveOf(directoryStore(root), database);
  throw new ArchiveError(
    `the session archive is gs://BUCKET or dir:PATH, and ${ARCHIVE_ENV} holds neither`
  );
}

export function reaches(sinceMs: number, nowMs: number): boolean {
  return sinceMs < nowMs - (ARCHIVE_KEEP_DAYS - 1) * DAY_MS;
}
