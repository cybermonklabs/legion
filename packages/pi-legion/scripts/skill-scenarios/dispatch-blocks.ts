/**
 * The rig's reading of Dispatch's parser: `dispatch-blocks.go`, built with `go build -overlay` as a
 * main inside a checkout's envoy module, beside its two files in Dispatch's docs and api packages
 * (dispatch-blocks-docs.go, dispatch-blocks-api.go), which is how it reaches the steps Dispatch
 * keeps internal. The Dispatch replay stand-in (replay-writes.ts) asks it for every read and write
 * of a document's blocks rather than restating Dispatch's parser, so the stand-in answers as the
 * build it is compiled from answers. A run builds it at the case's commit (rebuild.ts
 * runStagedCase), the commit the case's block schema is staged from, so the case's schema and its
 * parser come from one commit; the tests build it from this repository's packages/envoy, at this
 * repository's commit (dispatch-fixtures.ts repositoryParser). A build is kept, one per commit and
 * per digest of the program's sources (keptDispatchBlocks), so the runs of one commit and the
 * test processes of one commit share one build.
 *
 * Each call runs the built program once, its request as JSON on stdin and its answer as JSON on
 * stdout: a call carries all the program reads (the held document's text and block ids), so the
 * program holds nothing between calls, a call that fails fails its write alone, and no child
 * outlives a run. The program starts in about 30 ms: a write that leaves a text pays it once for
 * that text, an edit once more for its body (`ops`), a write over a captured document once more
 * for that document's first read (replay-writes.ts `#adopt`), and the pointer check once for each
 * captured document it is the first to read (replay-writes.ts `#capturedText`).
 */

import { createHash } from "node:crypto";
import { existsSync, mkdirSync, readFileSync, renameSync, rmSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import { z } from "zod";
import { withGoOverlay } from "./go-overlay";
import { commitId } from "./scored-runs-contracts";

/** This repository's envoy module, the one the tests build the program in. */
export const ENVOY_MODULE = path.resolve(import.meta.dir, "../../../envoy");

/** Where a build is kept where its caller names no place (keptDispatchBlocks): the tests' builds
 *  and a run's that names none. */
export const KEPT_PARSERS = path.join(os.tmpdir(), "skill-scenarios-parsers");

/** The program and the two files it adds to Dispatch's packages, each with the path the overlay
 *  gives it in an envoy module. */
const SOURCES = [
  ["cmd/dispatch-blocks/main.go", "dispatch-blocks.go"],
  ["internal/dispatch/docs/skill_scenarios_blocks.go", "dispatch-blocks-docs.go"],
  ["internal/dispatch/api/skill_scenarios_blocks.go", "dispatch-blocks-api.go"],
] as const;

/** The paths of the program's three sources in this checkout. */
export const SOURCE_FILES = SOURCES.map(([, source]) => path.join(import.meta.dir, source));

/** How long a call waits for the build of a kept parser that another holds the lock of
 *  (keptDispatchBlocks): past a build from an empty Go cache, which takes minutes (one of
 *  daemon-pane.go took 592 s, daemon-pane.test.ts). */
const KEPT_BUILD_WAIT_MS = 900_000;
/** How often a call that waits for another's build looks for it. */
const KEPT_BUILD_POLL_MS = 250;

/** A typed block's attribute as Dispatch's blocks read lists it (model.BlockAttributeValue): its
 *  name, its value unescaped and unquoted, and the kind the block schema declares it. */
const BlockAttribute = z.strictObject({ name: z.string(), value: z.string(), kind: z.string() });

/** One block of a text, at any depth, as GET /api/v1/artifacts/{id}/blocks lists it (its id, its
 *  type, its range of the text's UTF-8 bytes, a typed block's attributes) and the markdown in that
 *  range. */
const ParsedBlock = z.strictObject({
  id: z.string(),
  type: z.string(),
  from: z.number().int(),
  to: z.number().int(),
  markdown: z.string(),
  attributes: z.array(BlockAttribute).optional(),
});
export type ParsedBlock = z.infer<typeof ParsedBlock>;

/** One block pointer of a text that `pmdoc.CheckBlockPointers` checks (dispatch-blocks.go
 *  pointer, pmdoc.BlockPointers): the id and the type of the typed block holding it, its
 *  attribute, the reference as written, the attribute's targets and scope, and the block the
 *  reference names: its issue's key or its project's, its document's slug ("spec" for an issue's
 *  primary document) and the block's id; or, for a block of an ask, a comment or a message, that
 *  item's kind (`item`) and id (`document`). */
const ParsedPointer = z.strictObject({
  block: z.string(),
  type: z.string(),
  attribute: z.string(),
  ref: z.string(),
  targets: z.array(z.string()).min(1),
  scope: z.literal("document").optional(),
  issue: z.string().optional(),
  project: z.string().optional(),
  item: z.string().optional(),
  document: z.string(),
  target: z.string(),
});
export type ParsedPointer = z.infer<typeof ParsedPointer>;

/** A document's text as Dispatch stores it: its markdown, the id of each of its blocks in
 *  document order, which the program rebuilds the document's tree from, its blocks and its block
 *  pointers. */
const ParsedText = z.strictObject({
  markdown: z.string(),
  ids: z.array(z.string()),
  blocks: z.array(ParsedBlock),
  pointers: z.array(ParsedPointer),
});
export type ParsedText = z.infer<typeof ParsedText>;

/** Dispatch's refusal: the status and the body its route answers. */
const ParserRefusal = z.strictObject({
  status: z.number().int(),
  body: z.looseObject({ code: z.string(), error: z.string() }),
});
export type ParserRefusal = z.infer<typeof ParserRefusal>;

const Refused = z.strictObject({ refusal: ParserRefusal });
const Stored = z.strictObject({ text: ParsedText });
/** An edit body's operations, by name, as the edit route reads them. */
const EditOps = z.strictObject({ ops: z.array(z.string()).default([]) });
/** A body its route reads. */
const Read = z.strictObject({});
/** An edit's answer: the text it leaves and what the edit route reports of it. */
const Edited = z.strictObject({
  text: ParsedText,
  applied: z.number().int(),
  changed: z.boolean(),
  unchanged: z.array(z.number().int()).default([]),
  written: z.string(),
});
export type ParsedEdit = z.infer<typeof Edited>;

/** A block of a captured read of a document's blocks, which `blocks` names the block that stands
 *  where it stands by. */
export type ListedBlock = {
  readonly id: string;
  readonly type: string;
  readonly from: number;
  readonly to: number;
};

/** The tokens of a document the stand-in holds, which an edit's precondition is checked against:
 *  the document's and each block's by its id, as the stand-in's reads give them. */
export type HeldTokens = {
  readonly document: string;
  readonly blocks: Readonly<Record<string, string>>;
};

/** A call of the program that failed: a rig error, never Dispatch's answer. */
export class ParserFailed extends Error {}

/**
 * Builds dispatch-blocks.go in `module`, a checkout's envoy module at `commit`, into `binary`,
 * stamped with that commit (`dispatch-blocks commit` prints it), with its overlay file beside it
 * until the build ends, and answers the parser it is. `-trimpath` keeps the checkout's path out of
 * the build, so Go's cache serves a build of the same sources in another checkout. A module the
 * program does not build against, one missing among them (`go -C` names it), throws, naming the
 * build's error: a rig error, never a fall back to another parser.
 */
export function buildDispatchBlocks(
  module: string,
  commit: string,
  binary: string
): DispatchParser {
  const replace = Object.fromEntries(
    SOURCES.map(([placed, source]) => [
      path.join(module, placed),
      path.join(import.meta.dir, source),
    ])
  );
  const result = withGoOverlay(
    replace,
    (overlay) => {
      const flags = [
        "-overlay",
        overlay,
        "-trimpath",
        "-buildvcs=false",
        "-ldflags",
        `-X main.builtFrom=${commit}`,
      ];
      return Bun.spawnSync(
        ["go", "-C", module, "build", ...flags, "-o", binary, "./cmd/dispatch-blocks"],
        {
          stdin: "ignore",
          stdout: "pipe",
          stderr: "pipe",
        }
      );
    },
    path.dirname(binary)
  );
  if (result.exitCode !== 0) {
    throw new Error(
      `dispatch-blocks.go does not build against ${module} at ${commit}: ${result.stderr.toString().trim()}`
    );
  }
  return new DispatchParser(binary, commit);
}

/** The parser `binary` is, a dispatch-blocks.go built before, with the commit it was built from. */
export function openDispatchBlocks(binary: string): DispatchParser {
  const result = Bun.spawnSync([binary, "commit"], {
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
  });
  const commit = result.stdout.toString().trim();
  if (result.exitCode !== 0 || !commitId.safeParse(commit).success) {
    throw new Error(
      `${binary} names no commit it was built from: ${result.stderr.toString().trim() || commit}`
    );
  }
  return new DispatchParser(binary, commit);
}

let sourcesDigest: string | undefined;

/**
 * The parser of `commit` kept in `directory`: one build per commit and per digest of the
 * program's sources (SOURCES), `<commit>-<digest>/dispatch-blocks`, which each call of that commit
 * and digest opens (openDispatchBlocks). The first call builds it with `build`, given the path to
 * build it at, under a lock, the directory `<commit>-<digest>.lock`, which its mkdir takes: it
 * builds at a name of its own and renames the build into place, so no call opens half a build,
 * then gives the lock back, whether or not the build succeeded. Any other call waits for the build
 * meanwhile, at most `waitMs`, then throws naming the lock: a call that died holding it leaves it,
 * which goes by hand once no build runs. A build that failed is no build, and the next call builds
 * again.
 */
export function keptDispatchBlocks(
  directory: string,
  commit: string,
  build: (binary: string) => unknown,
  waitMs = KEPT_BUILD_WAIT_MS
): DispatchParser {
  sourcesDigest ??= createHash("sha256")
    .update(SOURCE_FILES.map((source) => readFileSync(source)).join("\0"))
    .digest("hex")
    .slice(0, 16);
  const name = `${commit}-${sourcesDigest}`;
  const kept = path.join(directory, name, "dispatch-blocks");
  const lock = path.join(directory, `${name}.lock`);
  mkdirSync(path.dirname(kept), { recursive: true });
  const until = performance.now() + waitMs;
  while (!existsSync(kept)) {
    if (tookLock(lock)) {
      try {
        if (!existsSync(kept)) {
          const building = `${kept}.new`;
          build(building);
          renameSync(building, kept);
        }
      } finally {
        rmSync(lock, { recursive: true, force: true });
      }
      break;
    }
    if (performance.now() > until)
      throw new Error(
        `waited ${waitMs / 1000} s for the build of ${kept}, which ${lock} holds: a build that died leaves its lock, which goes by hand once no build runs`
      );
    Bun.sleepSync(KEPT_BUILD_POLL_MS);
  }
  return openDispatchBlocks(kept);
}

/** Whether this call took `lock`, a directory its mkdir makes: false where another holds it. */
function tookLock(lock: string): boolean {
  try {
    mkdirSync(lock);
    return true;
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "EEXIST") return false;
    throw error;
  }
}

/**
 * Dispatch's parser as one build answers it (dispatch-blocks.go): the blocks of a text, a write of
 * a document's text and an edit, each Dispatch's answer or its refusal (ParserRefusal), under
 * `schema`, the block schema a case's bundle holds (block-schema.ts stagedBlockSchema), else the
 * schema the build embeds (`embeddedSchema`).
 */
export class DispatchParser {
  constructor(
    readonly binary: string,
    readonly commit: string,
    readonly schema?: unknown
  ) {}

  /** This parser under `schema`. */
  withSchema(schema: unknown): DispatchParser {
    return new DispatchParser(this.binary, this.commit, schema);
  }

  /** The block schema the build embeds, as GET /api/v1/schema/blocks answers it. */
  embeddedSchema(): string {
    return this.#run("schema");
  }

  /** The blocks of `markdown`, a stored text: each named by `held.ids` where given, else by the
   *  block of `held.listed` that stands where it stands, else by its typed block's id, else by a
   *  new id; or Dispatch's refusal of the text. */
  blocks(
    markdown: string,
    held: { readonly ids?: readonly string[]; readonly listed?: readonly ListedBlock[] } = {}
  ): ParsedText | ParserRefusal {
    return this.#text(this.#call("blocks", { markdown, ...held }));
  }

  /** A new document's text, a filing's spec or an upload naming a new document, as Dispatch stores
   *  it, or its refusal. */
  seed(markdown: string): ParsedText | ParserRefusal {
    return this.#text(this.#call("seed", { markdown }));
  }

  /** An upload of `markdown` over `document`, the text the stand-in holds, or over a document
   *  whose text it does not hold (undefined), as Dispatch stores it, or its refusal. */
  replace(document: ParsedText | undefined, markdown: string): ParsedText | ParserRefusal {
    return this.#text(this.#call("replace", { document: held(document), markdown }));
  }

  /** Dispatch's refusal of `body` as `route` reads it, a write route that takes a JSON body named
   *  by its method and pattern, each route into its own input with its own reader; undefined where
   *  the route reads it. */
  readBody(route: string, body: string): ParserRefusal | undefined {
    const answer = this.#call("body", { route, body });
    const refused = Refused.safeParse(answer);
    if (refused.success) return refused.data.refusal;
    Read.parse(answer);
    return undefined;
  }
  /** The name of each operation of `body`, an edit's, as the edit route reads its body before it
   *  reads the document, or that read's refusal. */
  editOps(body: string): string[] | ParserRefusal {
    const answer = this.#call("ops", { body });
    const refused = Refused.safeParse(answer);
    return refused.success ? refused.data.refusal : EditOps.parse(answer).ops;
  }

  /** The edit route's answer to `body` over `document`, its precondition checked against `tokens`:
   *  the text it leaves and what it reports, or its refusal. */
  edit(document: ParsedText, body: string, tokens: HeldTokens): ParsedEdit | ParserRefusal {
    const answer = this.#call("edit", { document: held(document), body, tokens });
    const refused = Refused.safeParse(answer);
    return refused.success ? refused.data.refusal : Edited.parse(answer);
  }

  #text(answer: unknown): ParsedText | ParserRefusal {
    const refused = Refused.safeParse(answer);
    return refused.success ? refused.data.refusal : Stored.parse(answer).text;
  }

  #call(command: string, request: Record<string, unknown>): unknown {
    return JSON.parse(
      this.#run(
        command,
        JSON.stringify({
          ...request,
          ...(this.schema === undefined ? {} : { schema: this.schema }),
        })
      )
    );
  }

  /** What the program prints for `command`, given `input` on its stdin. */
  #run(command: string, input?: string): string {
    const result = Bun.spawnSync([this.binary, command], {
      stdin: input === undefined ? "ignore" : new TextEncoder().encode(input),
      stdout: "pipe",
      stderr: "pipe",
    });
    if (result.exitCode !== 0) {
      throw new ParserFailed(
        `dispatch-blocks ${command} (built from ${this.commit}) exited ${result.exitCode}: ${result.stderr.toString().trim()}`
      );
    }
    return result.stdout.toString();
  }
}

/** Whether `answer`, the parser's or a value beside it, is Dispatch's refusal. */
export function isRefusal<T extends object>(answer: T | ParserRefusal): answer is ParserRefusal {
  return "status" in answer && "body" in answer;
}

/** The document the program rebuilds a held text's tree from: its markdown and its block ids. */
function held(document: ParsedText | undefined) {
  return document === undefined ? undefined : { markdown: document.markdown, ids: document.ids };
}
