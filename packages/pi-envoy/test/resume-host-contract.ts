// Test-only wire contract shared with the integrated host's resume observer. It contains no SDK
// runtime import. A missing event or counter is a failed proof, never an implied zero.
/** The integrated host's `SessionManager.transcriptLoads`, counted for its whole process: each
 *  `partial` or `full` open, each completed older-history load (`history`), and each recovery
 *  read started after a bounded older-history read could not prove its answer (`recovery`).
 *  A normal partial, full-fallback or hook cell starts no recovery read. */
export interface HostHistoryCounts {
  readonly partial: number;
  readonly full: number;
  readonly history: number;
  readonly recovery: number;
}

/** Every history counter name, so the type rejects a counter this table leaves out. */
const HISTORY_COUNTERS: Record<keyof HostHistoryCounts, true> = {
  partial: true,
  full: true,
  history: true,
  recovery: true,
};

/**
 * `value` as the host's exact history counters: every member of `HostHistoryCounts` as a
 * nonnegative safe integer, and no other member. A missing, invalid or unknown counter throws,
 * naming `where`, so no proof reads an absent count as zero or drops a count it does not know.
 */
export function hostHistoryCounts(value: unknown, where: string): HostHistoryCounts {
  if (typeof value !== "object" || value === null) {
    throw new Error(`${where} has no history counters`);
  }
  const counters: object = value;
  const extra = Object.keys(counters).filter((name) => !Object.hasOwn(HISTORY_COUNTERS, name));
  if (extra.length > 0) {
    throw new Error(`${where} has unknown history counters: ${extra.join(", ")}`);
  }
  const count = (name: keyof HostHistoryCounts): number => {
    const found: unknown = Reflect.get(counters, name);
    if (typeof found !== "number" || !Number.isSafeInteger(found) || found < 0) {
      throw new Error(`${where} has no valid ${name} history counter`);
    }
    return found;
  };
  return {
    partial: count("partial"),
    full: count("full"),
    history: count("history"),
    recovery: count("recovery"),
  };
}

/** `row`, read from the host's wire, with its `loads` checked as exact history counters. */
export function withHostHistoryCounts<Row extends { readonly loads: unknown }>(
  row: Row,
  where: string
): Row & { readonly loads: HostHistoryCounts } {
  return { ...row, loads: hostHistoryCounts(row.loads, where) };
}

export interface ResumeHostEvent {
  readonly event:
    | "admission"
    | "hook.begin"
    | "hook.end"
    | "provider.request"
    | "read.begin"
    | "read.end"
    | "load.begin"
    | "load.held"
    | "load.end";
  readonly sessionId: string;
  readonly loaded: boolean;
  readonly loads: HostHistoryCounts;
  readonly fences: number;
  readonly fenceOperations: Readonly<Record<string, number>>;
  readonly fallbacks: Readonly<Record<string, number>>;
  readonly hook?: string;
  readonly extension?: string;
  // `metadata`: a read that asks for no bytes (`readTextFrom` with `maxBytes` 0), such as the
  // claim's check of the stored size. It returns none and is no head, suffix, prefix or full read.
  readonly operation?: "head" | "suffix" | "prefix" | "full" | "metadata";
  readonly file?: string;
  readonly offset?: number;
  readonly bytes?: number;
  // Actual returned transcript part-body rows, including genuine repeated fetches. Excludes
  // session/metadata rows (Content/ReadFrom kind 0; Slice kind 0). Slice kinds 1/2 belong to
  // head/suffix; chunked reads count actual PartRow[].length. Unobserved backends omit this.
  // An observed SQL metadata-only read is 0; an absent value is never treated as 0.
  readonly rows?: number;
  // Bytes of those actual fetched part-body buffers, including fetched-but-unyielded overfetch.
  // Separate from bytes (public yielded/sliced UTF-8). No estimate from row counts or offsets.
  readonly partBytes?: number;
  readonly reason?: string;
}

// The integrated host test seam appends ResumeHostEvent JSON lines to this owned file. It is
// inactive unless explicitly set. Admission follows actual reducer admission and precedes any
// startup handler. Hook events bracket each actual handler (including failures), identifying its
// real module path. Read events wrap real storage I/O; bytes count actual returned UTF-8 bytes.
export const RESUME_HOST_TRACE = "OMP_TEST_RESUME_HOST_TRACE";

// An optional loopback HTTP endpoint. Once a real prefix read has completed but before its result
// becomes visible to the manager/caller, emit load.held and POST {sessionId, file, reason} here.
// Await its successful response, then finish the original load once and emit load.end. No reader,
// hook, prompt or relay action is replayed. The fixture refuses release until it has checked all
// external effects while held. The gate is used only by the intentional old-attempt fence case.
export const RESUME_HOST_PREFIX_GATE = "OMP_TEST_RESUME_PREFIX_GATE_URL";

/** The owned root for proof artifacts and temporary fixture directories. */
export const RESUME_PROOF_ROOT = "/legion/scratch/tmp";
