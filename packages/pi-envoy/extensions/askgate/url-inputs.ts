import * as fs from "node:fs";
import * as path from "node:path";

/** The host's `LocalProtocolOptions` (`internal-urls/local-protocol.ts`): where a session's
 * artifacts live, `local/` under them, and its id. */
type LocalProtocolOptions = {
  getArtifactsDir?: () => string | null;
  getSessionId?: () => string | null;
};

export type UrlCaller = {
  /** The session's working directory, against which a `bash` call's `cwd` resolves. */
  cwd: string;
  /** The calling session's mapping, absent where the host gives an extension none. */
  localProtocolOptions?: LocalProtocolOptions;
  sessionManager: {
    getSessionId(): string;
    /** The session's file; null or absent for a session that has none. */
    getSessionFile?(): string | null | undefined;
  };
};

/**
 * The part of the bash tool's resolve context an extension's context gives (`createContext` in the
 * host's `extensibility/extensions/runner.ts`), built from the calling session for each lookup.
 */
export type UrlContext = {
  cwd: string;
  localProtocolOptions: LocalProtocolOptions;
  sessionFile?: string;
  sessionId: string;
};
/** The lookup of one URL's host path with the caller's context. */
export type BackingPath = (
  url: string,
  context: UrlContext,
  signal: AbortSignal
) => Promise<string | undefined>;
/**
 * What the gate asks of one scheme's handler in the host's URL router (`ProtocolHandler` in
 * `internal-urls/types.ts`): the file it locates for a parsed URL, null where none backs it.
 */
export type UrlHandler = {
  locate?(
    url: unknown,
    context: UrlContext & { signal: AbortSignal },
    options: { directory: true; create: false }
  ): Promise<string | null>;
};
/**
 * The gate's `backingPath` over the host's URL router (`InternalUrlRouter`, whose
 * `getHandler` takes a scheme in any case) and its `parseInternalUrl`: the path the scheme's own
 * handler locates for the URL, asked as the bash tool's shell filesystem asks it for a URL
 * argument (`#locate` in the host's `internal-urls/url-filesystem.ts`, with `{ directory: true }`
 * and no `create`), and undefined where the handler finds no file. The handler gets the URL as
 * written: the gate asks for none whose path holds an empty, `.` or `..` segment, which the
 * shell would first normalise (`plainUrlPath`), and the shell peels no read selector, so
 * `local://x.md:1-2` is the file of that name. The handler is asked directly, not through the
 * router's own `locate`, which peels a read selector (`local://x.md:1-2` would be `x.md`), nor
 * through the shell filesystem, which follows a link whose literal target is a URL into that
 * URL's scheme (`skill://`, `vault://`), which needs more of the session than an extension gets
 * and can run a provider such as Obsidian's.
 */
export function locateBackingPath(
  router: { getHandler(scheme: string): UrlHandler | undefined },
  parseInternalUrl: (input: string) => unknown
): BackingPath {
  return async (url, context, signal) => {
    const handler = router.getHandler(url.slice(0, url.indexOf("://")));
    if (handler?.locate === undefined) return undefined;
    const located = await handler.locate(
      parseInternalUrl(url),
      { ...context, signal },
      { directory: true, create: false }
    );
    return located ?? undefined;
  };
}

/**
 * Whether `word` is spelled as an Oh My Pi internal URL, the test Oh My Pi's bash tool makes of a
 * word before it asks the host for the path behind it (`url_root_len` in its
 * `crates/pi-vfs/src/path.rs`): an ASCII letter, then ASCII letters, digits, `+`, `-` or `.`, two
 * characters in all at least, and `://` right after them (`local://q.md`, `https://h/x`; not
 * `a://x`, `1x://y` or `--x=local://y`).
 */
export function isUrlPath(word: string): boolean {
  return /^[A-Za-z][A-Za-z0-9+.-]+:\/\//.test(word);
}

/**
 * A character Rust's `char::is_whitespace` takes, which `names_nothing` reads with, at the start:
 * the Unicode White_Space property (not JavaScript's `\s`, which differs on U+0085 and U+FEFF).
 */
const RUST_WHITESPACE = /^\p{White_Space}/u;

/**
 * Whether a URL (`isUrlPath`) names nothing below its scheme, so the bash tool gives it as
 * written (`names_nothing` in Oh My Pi's `crates/pi-shell/src/host/urls.rs`): a bare root
 * (`local://`, `local:///`) or a root followed by whitespace (`skill:// some words`).
 */
function namesNothing(url: string): boolean {
  const rest = url.slice(url.indexOf("://") + 3).replace(/^\/+/, "");
  return rest === "" || RUST_WHITESPACE.test(rest);
}

/**
 * The internal URL Oh My Pi's bash tool asks the host to map in one word of an external command,
 * and the text it keeps before it (`host_arg` in its `crates/pi-shell/src/host/urls.rs`);
 * undefined for a word it gives as written whatever the host serves. A word that is a URL
 * (`isUrlPath`) is one whole, unless it names nothing (`namesNothing`). Any other word with `=` is
 * split at the first one, and its value is the URL when it is one that names something and the
 * name holds no `://` (`--x=local://a.md`, `x=local://a.md`; not `--x=a=local://y`). So
 * `https://h/cb?next=local://x` is one URL, whose own scheme decides. The host gives the path
 * behind the URL, or none for a scheme that backs no file, which leaves the word as written too.
 */
export function urlArgument(word: string): { prefix: string; url: string } | undefined {
  if (!word.includes("://")) return undefined;
  if (isUrlPath(word)) return namesNothing(word) ? undefined : { prefix: "", url: word };
  const eq = word.indexOf("=");
  if (eq === -1) return undefined;
  const name = word.slice(0, eq);
  const value = word.slice(eq + 1);
  if (name.includes("://") || !isUrlPath(value) || namesNothing(value)) return undefined;
  return { prefix: `${name}=`, url: value };
}

/**
 * The schemes whose host path the gate asks for. The bash tool resolves a URL with its whole
 * session, and an extension's context gives only the directory, the `local://` mapping, the
 * session file and id (`UrlContext`): with those the host resolves `local://` and the caller's own
 * `artifact://` as the bash tool does, and no other scheme.
 */
const RESOLVED_SCHEMES = ["local", "artifact"];
/**
 * The other schemes the host backs with a file, which the bash tool maps and the gate cannot
 * (`skill://` and `agent://` need the session's own registry, `memory://` and `vault://` its
 * settings, `attachment://` the session object). The gate asks nothing for them, so it never runs
 * a provider such as Obsidian's, and a file operand of one is refused with the path `realpath`
 * prints for it.
 */
const UNRESOLVED_SCHEMES = ["skill", "agent", "memory", "vault", "attachment"];

/**
 * The words the CLI receives from the argv of the command that runs, as Oh My Pi's bash tool
 * gives them: `words` maps each written word the bash tool replaces (`urlArgument`) to the word it
 * gives, with the host path behind its URL, and every other word reaches the CLI as written.
 * `failed` maps each word whose lookup failed to why, in argv order: the host refused it (the bash
 * tool then starts no command), or it gave no answer within the lookups' budget.
 * `missing` holds each word whose `local://` or `artifact://` URL no file backs (a missing file,
 * or a link the scheme's handler does not follow). `unresolved` maps each word the bash tool
 * replaces and the gate cannot (`UNRESOLVED_SCHEMES`, a `local://` or `artifact://` whose path the
 * shell would normalise first (`plainUrlPath`), or of a session whose context gives no `local://`
 * mapping, an `artifact://` outside the caller's own artifacts directory) to its URL's scheme.
 * The gate keeps each word of those three as written.
 */
export type GivenWords = {
  words: ReadonlyMap<string, string>;
  failed: ReadonlyMap<string, string>;
  missing: ReadonlySet<string>;
  unresolved: ReadonlyMap<string, string>;
};

/**
 * Whether a URL's path after `scheme://` holds no empty, `.` or `..` segment
 * (`local://dir/../notes.md`, `local://./notes.md`, `local://dir//notes.md`, `local://dir/` and
 * `local:///x` all do). The shell's filesystem normalises such a path before it asks the handler
 * (`parseUrlPath` and `formatUrlPath` in the host's `internal-urls/url-filesystem.ts`), and the
 * gate does not repeat that: it asks the handler only for a path the shell hands on as written.
 */
function plainUrlPath(url: string): boolean {
  return url
    .slice(url.indexOf("://") + 3)
    .split("/")
    .every((segment) => segment !== "" && segment !== "." && segment !== "..");
}

/**
 * Whether `file` lies inside `directory`: under the directory as written, both resolved, or under
 * its realpath, so that a symbolic link on the directory's own path refuses nothing.
 */
function inside(file: string, directory: string): boolean {
  const target = path.resolve(file);
  const under = (root: string) => {
    const relative = path.relative(root, target);
    return (
      relative !== "" &&
      relative !== ".." &&
      !relative.startsWith(`..${path.sep}`) &&
      !path.isAbsolute(relative)
    );
  };
  if (under(path.resolve(directory))) return true;
  try {
    return under(fs.realpathSync(directory));
  } catch {
    return false;
  }
}

/**
 * Resolves each URL once with the caller's context. The lookups of one call share one budget,
 * started at the first: `maxLookupMs`, or what is left before `readsEnd` when that is less. The
 * host's handlers read no signal, so each lookup races the budget's own timer, and a lookup still
 * running when it ends, or one after it, fails. An `artifact://` path is taken only inside the
 * caller's own artifacts directory: the host's handler falls back to other sessions' artifacts,
 * which the bash tool, holding its own session, does not. Every later step of the call (its reads,
 * its dry run, its marker) takes this one answer.
 */
export function createUrlResolver(deps: {
  now: () => number;
  backingPath: BackingPath;
  maxLookupMs: number;
}): (argv: readonly string[], caller: UrlCaller, readsEnd: number) => Promise<GivenWords> {
  return async (argv, caller, readsEnd) => {
    const words = new Map<string, string>();
    const failed = new Map<string, string>();
    const missing = new Set<string>();
    const unresolved = new Map<string, string>();
    let context: UrlContext | undefined;
    // Set at the first lookup, so a call that needs none sets no timer.
    let budget: { controller: AbortController; expired: Promise<never>; timer: Timer } | undefined;
    try {
      for (const word of new Set(argv)) {
        const found = urlArgument(word);
        if (found === undefined) continue;
        const scheme = found.url.slice(0, found.url.indexOf("://")).toLowerCase();
        if (UNRESOLVED_SCHEMES.includes(scheme)) {
          unresolved.set(word, scheme);
          continue;
        }
        if (!RESOLVED_SCHEMES.includes(scheme)) continue;
        // A path the shell would normalise before it asks the handler is not asked for (no
        // lookup): its file operand takes the same note, the path `realpath` prints.
        if (!plainUrlPath(found.url)) {
          unresolved.set(word, scheme);
          continue;
        }
        const options = caller.localProtocolOptions;
        const artifacts = scheme === "artifact" ? options?.getArtifactsDir?.() : undefined;
        if (options === undefined || (scheme === "artifact" && !artifacts)) {
          unresolved.set(word, scheme);
          continue;
        }
        if (context === undefined) {
          const sessionFile = caller.sessionManager.getSessionFile?.() ?? undefined;
          context = {
            cwd: caller.cwd,
            localProtocolOptions: options,
            ...(sessionFile === undefined ? {} : { sessionFile }),
            sessionId: caller.sessionManager.getSessionId(),
          };
        }
        if (budget === undefined) {
          const budgetMs = Math.max(0, Math.min(deps.maxLookupMs, readsEnd - deps.now()));
          const controller = new AbortController();
          const { promise: expired, reject } = Promise.withResolvers<never>();
          const timer = setTimeout(() => {
            reject(new Error(`no answer within ${budgetMs} ms`));
            controller.abort();
          }, budgetMs);
          budget = { controller, expired, timer };
        }
        const { controller, expired } = budget;
        try {
          // Once the budget is spent, no further lookup starts. Promise.race subscribes to the
          // lookup, so one that rejects after the budget ended is handled.
          const host = await (controller.signal.aborted
            ? expired
            : Promise.race([deps.backingPath(found.url, context, controller.signal), expired]));
          if (host === undefined) missing.add(word);
          else if (artifacts && !inside(host, artifacts)) unresolved.set(word, scheme);
          else words.set(word, `${found.prefix}${host}`);
        } catch (error) {
          failed.set(word, error instanceof Error ? error.message : String(error));
        }
      }
    } finally {
      if (budget !== undefined) {
        clearTimeout(budget.timer);
        // Nothing reads a lookup once the words are given: one still running is abandoned.
        budget.controller.abort();
      }
    }
    return { words, failed, missing, unresolved };
  };
}
