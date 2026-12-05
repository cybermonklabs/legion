/**
 * The rig's reading of Dispatch's parser: `dispatch-blocks.go`, built with `go build -overlay` as a
 * main inside a checkout's envoy module, beside its two files in Dispatch's docs and api packages
 * (dispatch-blocks-docs.go, dispatch-blocks-api.go), which is how it reaches the steps Dispatch
 * keeps internal. The Dispatch replay stand-in (replay-writes.ts) asks it for every read and write
 * of a document's blocks rather than restating Dispatch's parser, so the stand-in answers as the
 * build it is compiled from answers. A run builds it at the case's commit (rebuild.ts
 * runStagedCase), the commit the case's block schema is staged from, so the case's schema and its
 * parser come from one commit; the tests build it once per test process from this repository's
 * packages/envoy, at this repository's commit (dispatch-fixtures.ts repositoryParser).
 *
 * Each call runs the built program once, its request as JSON on stdin and its answer as JSON on
 * stdout: a call carries all the program reads (the held document's text and block ids), so the
 * program holds nothing between calls, a call that fails fails its write alone, and no child
 * outlives a run; the program starts in about 30 ms, which each write pays once.
 */
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import { z } from "zod";

/** This repository's envoy module, the one the tests build the program in. */
export const ENVOY_MODULE = path.resolve(import.meta.dir, "../../../envoy");

/** The program and the two files it adds to Dispatch's packages, each with the path the overlay
 *  gives it in an envoy module. */
const SOURCES = [
  ["cmd/dispatch-blocks/main.go", "dispatch-blocks.go"],
  ["internal/dispatch/docs/skill_scenarios_blocks.go", "dispatch-blocks-docs.go"],
  ["internal/dispatch/api/skill_scenarios_blocks.go", "dispatch-blocks-api.go"],
] as const;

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

/** A document's text as Dispatch stores it: its markdown, the id of each of its blocks in
 *  document order, which the program rebuilds the document's tree from, and its blocks. */
const ParsedText = z.strictObject({
  markdown: z.string(),
  ids: z.array(z.string()),
  blocks: z.array(ParsedBlock),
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

/** A call of the program that failed: a rig error, never Dispatch's answer. */
export class ParserFailed extends Error {}

/**
 * Builds dispatch-blocks.go in `module`, a checkout's envoy module at `commit`, into `binary`,
 * stamped with that commit (`dispatch-blocks commit` prints it), and answers the parser it is. A
 * module the program does not build against, one missing among them (`go -C` names it), throws,
 * naming the build's error: a rig error, never a fall back to another parser.
 */
export function buildDispatchBlocks(
  module: string,
  commit: string,
  binary: string
): DispatchParser {
  const scratch = mkdtempSync(path.join(os.tmpdir(), "dispatch-blocks-"));
  try {
    const overlay = path.join(scratch, "overlay.json");
    const replace = Object.fromEntries(
      SOURCES.map(([placed, source]) => [
        path.join(module, placed),
        path.join(import.meta.dir, source),
      ])
    );
    writeFileSync(overlay, JSON.stringify({ Replace: replace }));
    const flags = [
      "-overlay",
      overlay,
      "-buildvcs=false",
      "-ldflags",
      `-X main.builtFrom=${commit}`,
    ];
    const result = Bun.spawnSync(
      ["go", "-C", module, "build", ...flags, "-o", binary, "./cmd/dispatch-blocks"],
      {
        stdin: "ignore",
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    if (result.exitCode !== 0) {
      throw new Error(
        `dispatch-blocks.go does not build against ${module} at ${commit}: ${result.stderr.toString().trim()}`
      );
    }
  } finally {
    rmSync(scratch, { recursive: true, force: true });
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
  if (result.exitCode !== 0 || !/^[0-9a-f]{40}$/.test(commit)) {
    throw new Error(
      `${binary} names no commit it was built from: ${result.stderr.toString().trim() || commit}`
    );
  }
  return new DispatchParser(binary, commit);
}

/**
 * Dispatch's parser as one build answers it (dispatch-blocks.go): the blocks of a text, a write of
 * a document's text and an edit, each Dispatch's answer or its refusal (ParserRefusal), under
 * `schema`, the block schema a case's bundle holds (block-schema.ts stagedSchemaRead), else the
 * schema the build embeds.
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

  /** The edit route's answer to `body` over `document`: the text it leaves and what it reports,
   *  or its refusal. */
  edit(document: ParsedText, body: string): ParsedEdit | ParserRefusal {
    const answer = this.#call("edit", { document: held(document), body });
    const refused = Refused.safeParse(answer);
    return refused.success ? refused.data.refusal : Edited.parse(answer);
  }

  #text(answer: unknown): ParsedText | ParserRefusal {
    const refused = Refused.safeParse(answer);
    return refused.success ? refused.data.refusal : Stored.parse(answer).text;
  }

  #call(command: string, request: Record<string, unknown>): unknown {
    const result = Bun.spawnSync([this.binary, command], {
      stdin: new TextEncoder().encode(
        JSON.stringify({
          ...request,
          ...(this.schema === undefined ? {} : { schema: this.schema }),
        })
      ),
      stdout: "pipe",
      stderr: "pipe",
    });
    if (result.exitCode !== 0) {
      throw new ParserFailed(
        `dispatch-blocks ${command} (built from ${this.commit}) exited ${result.exitCode}: ${result.stderr.toString().trim()}`
      );
    }
    return JSON.parse(result.stdout.toString());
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
