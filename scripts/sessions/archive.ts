import type { Dirent } from "node:fs";
import { readdir, readFile } from "node:fs/promises";
import { Agent, request } from "node:http";
import { join } from "node:path";

/**
 * The session archive, read for scripts/sessions/message-wait.ts. A session database keeps 14
 * days of sessions: an archive job copies each older session group to a bucket, and a later run
 * of it deletes the copied rows, so a session older than that is in the archive alone. Where the
 * environment names that archive, a window that reaches back far enough reads it as well and
 * merges what it holds with the rows the store still has, by path: a path the store holds is the
 * store's.
 *
 * The manifest `manifests/<database>/<session id>/<newest mtime_ms>-<version>-<content>.json`
 * names each row of one session group (`key`, the row's path, `kind` and `mtime_ms`) and the
 * object holding its bytes (`object`, `generation`, `size`, `sha256`): the row's own `content`,
 * `content_len` bytes, and then its parts in `start_offset` order, which is the very text the
 * script reads out of the store. A session's manifest is its newest: the newest `mtime_ms`, and
 * of two at that instant the copy that finished last (`finished_at_us`). The object's name is the
 * manifest's to say, so where the copy names its objects is nothing this reader knows.
 */

/** The variable that names the archive, `gs://BUCKET` or `dir:PATH`, which a pod carries. */
export const ARCHIVE_ENV = "SESSION_ARCHIVE";
/** The copy takes a session group once its newest write is this old by the store's own clock. */
const ARCHIVE_KEEP_DAYS = 14;
const DAY_MS = 86_400_000;
/** The Cloud Storage JSON API, and where a pod's own account reads an access token for it. */
const STORAGE_HOST = "storage.googleapis.com";
const METADATA_HOST = "metadata.google.internal";
const METADATA_TOKEN_PATH = "/computeMetadata/v1/instance/service-accounts/default/token";
/**
 * The two variables that put those hosts elsewhere, each the name Google's own clients read and
 * the rest of this repository with them: packages/cipher-client's metadata-identity.ts for the
 * metadata server, and packages/daemon's internal/repocache for a Cloud Storage double. They are
 * a host, or a host and a port, with no scheme, and the storage one is read over http.
 */
const METADATA_HOST_VAR = "GCE_METADATA_HOST";
const STORAGE_HOST_VAR = "STORAGE_EMULATOR_HOST";
/**
 * All STORAGE_EMULATOR_HOST may name: a loopback host and a port, an address of 127.0.0.0/8 or
 * ::1, or localhost. Each request to the bucket carries this pod's own access token, so a value
 * that names anywhere else is refused before a request is made, as internal/repocache refuses
 * one.
 */
const LOOPBACK_HOST = /^(?:127(?:\.\d{1,3}){3}|\[::1\]|localhost):\d{1,5}$/;
/** The most one request to the bucket or to the metadata server may take, whole, unless
 *  ARCHIVE_TIMEOUT_ENV names another. */
export const ARCHIVE_TIMEOUT_ENV = "SESSION_ARCHIVE_TIMEOUT_MS";
const DEFAULT_ARCHIVE_TIMEOUT_MS = 120_000;
/** What ARCHIVE_TIMEOUT_ENV may hold: a whole, positive number of milliseconds. */
const TIMEOUT_MS = /^[1-9]\d{0,8}$/;

/** The deadline ARCHIVE_TIMEOUT_ENV's `value` names, the default for an empty one, and null for
 *  one that is no whole, positive number of milliseconds. */
export function archiveTimeoutMs(value: string): number | null {
  if (value === "") return DEFAULT_ARCHIVE_TIMEOUT_MS;
  return TIMEOUT_MS.test(value) ? Number(value) : null;
}

/** Sessions whose manifests are read at once, where a run needs every session's. A session's
 *  own competing copies are read one after the other, so this is the bound on manifest reads. */
export const ARCHIVE_READERS = 16;
/** A manifest's own name: its group's newest write, the group's version, and its content's. */
const MANIFEST_NAME = /^(\d+)-[0-9a-f]+-[0-9a-f]+\.json$/;
/** Oh My Pi's session stem, `<launch instant>_<id>` with any extension: the component of a row's
 *  path that names the session the row belongs to. */
const SESSION_STEM = /^\d{4}-\d{2}-\d{2}T\d{2}-\d{2}-\d{2}-\d{3}Z_([^./\\]+)(?:\.[^/\\]*)?$/;
/** A row whose parts are the artifact parts table's, which the script's text statement reads none
 *  of. */
const ARTIFACT_KIND = "artifact";

/**
 * The archive could not be read, or does not hold what its manifest says. Its message is this
 * reader's own words, with at most an object's name and an HTTP status: never the bucket the
 * variable names, never the access token, never a row's text.
 */
export class ArchiveError extends Error {}

/** One archived row: the path it had in the store, and where its bytes are. */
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

/**
 * What another program wrote and this reader names the fields it reads of: a manifest, one of
 * its rows, the metadata server's answer, and a page of the bucket's listing. Every field is
 * `unknown` and checked before it is used, as a session record's are.
 */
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

/** Where the archive's objects are: a bucket, or a directory laid out as one. A test drives
 *  `archiveOf` over one of its own. */
export interface ObjectStore {
  /** Every object name that starts with `prefix`, sorted. */
  names(prefix: string): Promise<readonly string[]>;
  /** One object's bytes, at the generation the manifest named where it named one. */
  get(name: string, generation: number | null): Promise<Uint8Array>;
}

/** One answer to a request: the status it gave and the body it wrote. */
interface Answer {
  readonly status: number;
  readonly body: Uint8Array;
}

/**
 * The connections made to the metadata server and to a loopback Cloud Storage double: an agent
 * of this module's own, never the global one, as packages/cipher-client's metadata-identity.ts
 * makes them. Bun's `fetch` honours HTTP_PROXY and HTTPS_PROXY, and both of those requests are
 * plain http that carries a credential: the metadata server's answer is the pod's access token,
 * and each request to a double carries it. A proxy variable would hand that token to whatever it
 * names. A request made through `node:http` with an agent of its own reads no proxy variable.
 */
const unproxied = new Agent({ keepAlive: false });

/**
 * One GET through {@link unproxied}, or what went wrong. `timeoutMs` bounds the whole exchange,
 * the answer's last byte included: node:http's own `timeout` is an idle timer, which a peer that
 * sends a byte now and then never lets fire. At the deadline the GET fails and its connection is
 * dropped.
 */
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

/**
 * One GET to Cloud Storage itself, over TLS. This one goes through `fetch`, so a pod whose egress
 * is a proxy reaches the bucket through it, and the token travels inside the TLS session. The
 * signal bounds the whole exchange, the body's read included.
 */
async function tlsGet(
  url: string,
  headers: Record<string, string>,
  timeoutMs: number
): Promise<Answer> {
  const answer = await fetch(url, { headers, signal: AbortSignal.timeout(timeoutMs) });
  return { status: answer.status, body: new Uint8Array(await answer.arrayBuffer()) };
}

/**
 * The bucket, through the Cloud Storage JSON API, as the account this pod runs as. Both hosts
 * come from the environment where it names them (METADATA_HOST_VAR, STORAGE_HOST_VAR), and a
 * storage host that is no loopback host and port is refused here, before a request carrying the
 * pod's token is made. `timeoutMs` bounds each request, whole.
 */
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
    // A token with a line break in it would be a header of the server's choosing, so it is
    // refused rather than sent.
    if (typeof token !== "string" || token === "" || /[\r\n]/.test(token)) {
      throw new ArchiveError("the session archive: the metadata server's answer holds no token");
    }
    const seconds = body.expires_in;
    // The token is held for as long as the server says it lasts, less a minute.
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
        // A page is an object whose fields, where present, have the API's types: a page that
        // is anything else is refused, since reading it as no objects would measure the store
        // alone and say nothing. An empty listing is a page with no `items`.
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

/**
 * The archive as a directory, laid out as the bucket is: what the archive job's copy to a
 * directory writes, and what a test hands the script. A directory keeps one generation of each
 * object, so the manifest's generation is not read here; the bytes are checked against the
 * manifest either way. `.meta/` holds each object's generation and metadata, and a `.part` is a
 * write that never finished, so neither is an object.
 */
function directoryStore(root: string): ObjectStore {
  /**
   * The root, listed once before any prefix is: a root that is missing, or that is no directory
   * this run can list, is no empty archive, so it fails the run rather than leaving it to measure
   * the store alone.
   */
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
      // The walk starts at the directory the prefix names and goes no higher: the root also holds
      // `.meta/` and every other database's objects, which a listing of this prefix never needs.
      const base = prefix.slice(0, prefix.lastIndexOf("/") + 1);
      const found: string[] = [];
      const walk = async (under: string): Promise<void> => {
        let entries: Dirent[];
        try {
          entries = await readdir(join(root, ...under.split("/")), { withFileTypes: true });
        } catch (error) {
          // Under a root that is there, a prefix whose directory was never made lists nothing, as
          // a bucket's does.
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

/** The id of the session a row's path belongs to, by Oh My Pi's rule: the first component of the
 *  path that is a session's own file, or its subagents' directory, names it. */
function leaseRoot(key: string): string | null {
  for (const part of key.split("/")) {
    const match = SESSION_STEM.exec(part);
    if (match !== null) return match[1] as string;
  }
  return null;
}

/** One row of a manifest, checked: a row this reader cannot read fails the run, rather than
 *  leaving a session's text short with nothing said. */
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

/** `work` over every one of `items`, at most `atOnce` of them running, in the items' own order.
 *  Each worker takes the next item as its last one ends, so the results come back in the items'
 *  order whatever order the work ends in. */
export async function mapped<T, R>(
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

/** One database's archived sessions: their manifests, each read once, and their rows' bytes. */
export interface Archive {
  /** Every row of the newest manifest of each session whose newest copied write is at or after
   *  `sinceMs`. The bound picks groups, not rows: a group's older rows come with it. */
  rows(sinceMs: number): Promise<readonly ArchivedRow[]>;
  /** The archived row of one path, or null where the archive holds none. */
  row(key: string): Promise<ArchivedRow | null>;
  /** The row's text, as the store held it: its own content and the parts beside it. */
  text(row: ArchivedRow): Promise<string>;
}

/** The archive of `database` in `store`. `openArchive` builds it over a bucket or a directory; a
 *  test builds it over a store of its own, to see the reads `rows` makes. */
export function archiveOf(store: ObjectStore, database: string): Archive {
  /** Each session's manifests, `session id -> [its group's newest write, its name]`, once the
   *  whole database's manifests have been listed. */
  let listed: Map<string, [number, string][]> | null = null;
  /** Each session's newest manifest's rows, read once; null where the archive holds none. */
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

  /** The session's newest manifest's rows: the newest write, then the copy that finished last.
   *  Two copies that finished at the same instant are no order, so they fail the run. */
  const newest = async (
    sessionId: string,
    names: readonly (readonly [number, string])[]
  ): Promise<readonly ArchivedRow[]> => {
    const top = Math.max(...names.map(([at]) => at));
    const found: { name: string; finished: number; rows: readonly ArchivedRow[] }[] = [];
    // One copy after the other: `rows` already reads ARCHIVE_READERS sessions at once, and
    // reading each one's copies at once as well would multiply that bound by the copies.
    for (const [, name] of names.filter(([at]) => at === top).sort()) {
      found.push({ name, ...(await read(name, sessionId)) });
    }
    const last = Math.max(...found.map(({ finished }) => finished));
    const ties = found.filter(({ finished }) => finished === last);
    const [chosen] = ties;
    // Two copies of one group that finished at the same instant are in no order, so neither is
    // the newest. An empty `ties` cannot happen: `names` holds at least one manifest.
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
    // With the whole database listed, that listing answers; otherwise this one session's own
    // manifests are listed, which is all a read of one path needs.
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
      // An artifact row's parts are the artifact parts table's, which the script's text
      // statement joins none of, so such a row's text here is its own content alone, as that
      // statement reads it.
      return new TextDecoder().decode(
        row.kind === ARTIFACT_KIND ? data.subarray(0, row.contentLen) : data
      );
    },
  };
}

/** The archive `spec` names, `gs://BUCKET` or `dir:PATH`, of one database's sessions; each request
 *  to a bucket is bounded, whole, by `timeoutMs`. */
export function openArchive(spec: string, database: string, timeoutMs: number): Archive {
  const bucket = spec.startsWith("gs://") ? spec.slice(5).replace(/^\/+|\/+$/g, "") : "";
  if (bucket !== "") return archiveOf(bucketStore(bucket, timeoutMs), database);
  const root = spec.startsWith("dir:") ? spec.slice(4) : "";
  if (root !== "") return archiveOf(directoryStore(root), database);
  throw new ArchiveError(
    `the session archive is gs://BUCKET or dir:PATH, and ${ARCHIVE_ENV} holds neither`
  );
}

/**
 * Whether the archive can hold a session whose newest write is at or after `sinceMs`: the copy
 * takes a group once its newest write is ARCHIVE_KEEP_DAYS old by the store's clock, and a day of
 * slack stands for any difference between that clock and this one. A window that does not reach
 * back that far asks the archive nothing, so such a run sends the store exactly the statements it
 * sent before the archive and opens no connection of any other kind.
 */
export function reaches(sinceMs: number, nowMs: number): boolean {
  return sinceMs < nowMs - (ARCHIVE_KEEP_DAYS - 1) * DAY_MS;
}
