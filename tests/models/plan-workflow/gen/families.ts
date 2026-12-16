/**
 * Bounded families of plans for the plan-workflow Quint model (dispatch://INFRA-6542/spec#b-r-properties,
 * #b-r-coverage).
 *
 *   bun tests/models/plan-workflow/gen/families.ts count <family> [flags...]
 *     prints the count of plans in the family and in the full bound it lies in.
 *   bun tests/models/plan-workflow/gen/families.ts write <family> [flags...] [--out <dir>]
 *     writes plans/<family>.qnt (module `plans_<family>`, `pure val PLANS: List[Plan]`), refusing
 *     any family whose count exceeds 2,000 plans.
 *   bun tests/models/plan-workflow/gen/families.ts shards <family> <count> <shard> [--out <dir>]
 *     writes shard <shard> of <count> of a named family into shards/: the plans i of the family
 *     with i mod <count> == <shard>, in order, in plans_<shard>.qnt, the main module
 *     approved_<shard>.qnt, which checks them under the approved text as the deeper run checks a
 *     plan family, and the same plans in the same order as the TLA+ data module
 *     plans_data_<shard>.tla, which the deep run's TLC part of the shard binds the constant
 *     FAMILY_PLANS of the compiled family_data.qnt to (README.md, "The deep run's parts"); refusing
 *     any shard of more than 2,000 plans. The deeper run writes the shard it checks at run time: no
 *     shard is committed (README.md, "Files"). The main module stays, so that the compile of the
 *     shard's own module can stand beside the data route, as the deep run's equality part does.
 *   bun tests/models/plan-workflow/gen/families.ts plan <family> <count> <plan id> <text>
 *       [--out <dir>] [--shapes <file>]
 *     writes into shards/ the plans of the shard of <count> of a named family that holds plan
 *     <plan id>, the plan's place in the family's plans (p<n>), in plans_<shard>.qnt as `shards`
 *     writes them, and the main module <plan id>_<text>.qnt, which checks that plan alone under the
 *     text <text> at the family's bounds, as a shard's main module binds them, and declares every
 *     `hold` and `violate` property by its name. Before it writes anything, it checks the plan
 *     against its committed shape in gen/plan-shapes.json (or <file>), and fails, naming the plan and
 *     both shapes, where they differ: an id is a place in the generator's output, so a change to the
 *     generator can give it to another plan. It refuses a plan with no committed shape, a text that
 *     is none of TEXTS, and a shard of more than 2,000 plans.
 *   bun tests/models/plan-workflow/gen/families.ts corpus <plan> [--out <dir>]
 *     writes into shards/ the corpus plan <plan> (corpus/<plan>.md, read as gen/plans.ts reads it)
 *     alone as the TLA+ data module plans_data_<plan>.tla, each `-` of the name made `_`, which the
 *     deep run's TLC part of the corpus plan binds FAMILY_PLANS to; refusing a name that is no
 *     corpus plan's.
 *   bun tests/models/plan-workflow/gen/families.ts probe <drop> [<focus name>...] --out <dir>
 *     writes <dir>/probe_data.tla, the TLA+ data module probe_data that holds ProbeDrop == "<drop>"
 *     and ProbeFocus == {"<focus name>", ...}, the values that one TLC run on the compile of deep.qnt
 *     binds its constants DROP and FOCUS to: "" and {} for the setups part's whole hold, the names of
 *     a group of setups and plans for a hold of that group alone, and for a refusal probe a refusal
 *     fault or a probe of workflow.qnt and the set of the one setup it checks; refusing a drop that is
 *     not lower-case letters, digits and -, and a focus name that is not letters, digits and -.
 *
 * Named families: ci_small, ci_struct, ci_sample, ci_shape_1232, ci_shape_1232_sample, sim12.
 * Flags after a family's name override its spec. Flags with no family name before them change the
 * spec of ci_small without canonicalisation, and `write` names that family `custom`. `shards` and
 * `corpus` take no flag but `--out`, `probe` none but the `--out` it needs, and `plan` none but
 * `--out` and `--shapes`.
 */
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import {
  at,
  CORPUS_DIR,
  planNames as corpusPlanNames,
  type Plan,
  planOf,
  type Role,
  renderPlansData,
  renderPlanValue,
  type Shape,
  type StepDef,
  shape,
  sharedKeys,
  type TaskDef,
  targets,
  withAddedParts,
  writeFiles,
} from "./plans";

export const PLANS_DIR = join(import.meta.dir, "..", "plans");

/** Where `shards` and `plan` write: the sibling of PLANS_DIR, which `.gitignore` keeps out of git. */
export const SHARDS_DIR = join(import.meta.dir, "..", "shards");

/** The committed shapes of the plans that `plan` writes (README.md, "Files"). */
export const SHAPES_FILE = join(import.meta.dir, "plan-shapes.json");

export const MAX_WRITE_PLANS = 2_000;

type GroupsMode = "any" | "tr";
type NeedsMode = "any" | "dag";
type MergesMode = "any" | "none";
type KeysMode = "partitions" | "fresh" | "patterns";
type AttestsMode = "any" | "needs";

export interface FamilySpec {
  tasks: number;
  steps: number;
  subowners: number;
  levels: number;
  roles: string;
  groups: GroupsMode;
  needs: NeedsMode;
  merges: MergesMode;
  keys: KeysMode;
  attests: AttestsMode;
  canonical: boolean;
  shape?: Shape;
  sample?: number;
  seed?: number;
}

/** The seed of a sampled family that names none. */
const DEFAULT_SEED = 6542;

/**
 * Every canonical plan of INFRA-1232 normal's shape (3,0,1,5,0,1,2) with groups that a test or
 * review step opens, DAGs, key patterns and attests=needs.
 */
const CI_SHAPE_1232: FamilySpec = {
  tasks: 3,
  steps: 5,
  subowners: 0,
  levels: 1,
  roles: "ITRO",
  groups: "tr",
  needs: "dag",
  merges: "any",
  keys: "patterns",
  attests: "needs",
  canonical: true,
  shape: {
    tasks: 3,
    parts: 0,
    depth: 1,
    steps: 5,
    sharedKeys: 0,
    separateMerges: 1,
    longestChain: 2,
  },
};

/** Each named family keeps its own type, so that a sampled family's `sample` reads as a number. */
export const FAMILIES = {
  /** The first model's bound: flat, and every graph, group, merge, key partition and attests. */
  ci_small: {
    tasks: 2,
    steps: 3,
    subowners: 0,
    levels: 1,
    roles: "ITRO",
    groups: "any",
    needs: "any",
    merges: "any",
    keys: "partitions",
    attests: "any",
    canonical: true,
  },
  /** The CI bound with groups that a test or review step opens, DAGs, key patterns and attests=needs. */
  ci_struct: {
    tasks: 3,
    steps: 5,
    subowners: 1,
    levels: 1,
    roles: "ITRO",
    groups: "tr",
    needs: "dag",
    merges: "any",
    keys: "patterns",
    attests: "needs",
    canonical: true,
  },
  /** A uniform sample of 300 labelled plans of the full CI bound, canonicalised. */
  ci_sample: {
    tasks: 3,
    steps: 5,
    subowners: 1,
    levels: 1,
    roles: "ITRO",
    groups: "any",
    needs: "any",
    merges: "any",
    keys: "partitions",
    attests: "any",
    canonical: true,
    sample: 300,
    seed: DEFAULT_SEED,
  },
  ci_shape_1232: CI_SHAPE_1232,
  /** A uniform sample of 40 labelled plans of ci_shape_1232, canonicalised. */
  ci_shape_1232_sample: { ...CI_SHAPE_1232, sample: 40, seed: DEFAULT_SEED },
  /**
   * The simulator's depth: a sample of 20 plans of 12 step tasks and 24 steps, plus sub-owners, in
   * up to three levels.
   */
  sim12: {
    tasks: 12,
    steps: 24,
    subowners: 6,
    levels: 3,
    roles: "ITRO",
    groups: "tr",
    needs: "dag",
    merges: "any",
    keys: "patterns",
    attests: "needs",
    canonical: true,
    sample: 20,
    seed: DEFAULT_SEED,
  },
} satisfies Record<string, FamilySpec>;

function parseRoleChar(ch: string): Role {
  if (ch === "I") return "Impl";
  if (ch === "T") return "Test";
  if (ch === "R") return "Review";
  if (ch === "O" || ch === "A") return "Other";
  throw new Error(`unknown role character "${ch}" (expected I, T, R, O, or A)`);
}

function roleLabel(role: Role): string {
  if (role === "Impl") return "implementer";
  if (role === "Test") return "tester";
  if (role === "Review") return "reviewer";
  return "other";
}

function parseAlphabet(roles: string): Role[] {
  const seen = new Set<Role>();
  const out: Role[] = [];
  for (const ch of roles) {
    const role = parseRoleChar(ch);
    if (seen.has(role)) throw new Error(`duplicate role "${role}" in --roles ${roles}`);
    seen.add(role);
    out.push(role);
  }
  if (out.length === 0) throw new Error("--roles cannot be empty");
  return out;
}

function parseShape(text: string): Shape {
  const fields = text.split(",");
  const parts = fields.map((s) => Number(s.trim()));
  if (
    parts.length !== 7 ||
    fields.some((s) => s.trim() === "") ||
    parts.some((n) => !Number.isInteger(n) || n < 0)
  ) {
    throw new Error(`--shape must be 7 non-negative integers T,P,D,S,K,G,C; got "${text}"`);
  }
  return {
    tasks: at(parts, 0),
    parts: at(parts, 1),
    depth: at(parts, 2),
    steps: at(parts, 3),
    sharedKeys: at(parts, 4),
    separateMerges: at(parts, 5),
    longestChain: at(parts, 6),
  };
}

function formatShape(s: Shape): string {
  return `${s.tasks},${s.parts},${s.depth},${s.steps},${s.sharedKeys},${s.separateMerges},${s.longestChain}`;
}

export function shapeEquals(a: Shape, b: Shape): boolean {
  return (
    a.tasks === b.tasks &&
    a.parts === b.parts &&
    a.depth === b.depth &&
    a.steps === b.steps &&
    a.sharedKeys === b.sharedKeys &&
    a.separateMerges === b.separateMerges &&
    a.longestChain === b.longestChain
  );
}

// ---------------------------------------------------------------------------
// Seeded PRNG (splitmix64) for deterministic uniform sampling
// ---------------------------------------------------------------------------

const MASK64 = (1n << 64n) - 1n;

class SplitMix64 {
  private state: bigint;

  constructor(seed: number | bigint) {
    this.state = BigInt(seed) & MASK64;
  }

  nextU64(): bigint {
    this.state = (this.state + 0x9e3779b97f4a7c15n) & MASK64;
    let z = this.state;
    z = ((z ^ (z >> 30n)) * 0xbf58476d1ce4e5b9n) & MASK64;
    z = ((z ^ (z >> 27n)) * 0x94d049bb133111ebn) & MASK64;
    return (z ^ (z >> 31n)) & MASK64;
  }

  /** Uniform integer in [0, bound) without modulo bias. */
  nextBigInt(bound: bigint): bigint {
    if (bound <= 0n) throw new Error(`bound must be positive, got ${bound}`);
    if (bound === 1n) return 0n;
    const bits = bound.toString(2).length;
    const words = Math.ceil(bits / 64);
    const totalBits = BigInt(words * 64);
    const range = 1n << totalBits;
    const limit = range - (range % bound);
    while (true) {
      let x = 0n;
      for (let i = 0; i < words; i++) {
        x = (x << 64n) | this.nextU64();
      }
      if (x < limit) return x % bound;
    }
  }

  nextInt(bound: number): number {
    return Number(this.nextBigInt(BigInt(bound)));
  }
}

// ---------------------------------------------------------------------------
// Combinatorics: Bell numbers, Stirling numbers of the second kind, partitions
// ---------------------------------------------------------------------------

const bellCache: bigint[] = [1n];
const stirlingCache: Map<string, bigint> = new Map();

function bell(n: number): bigint {
  while (bellCache.length <= n) {
    const k = bellCache.length - 1;
    // Bell(k + 1) is the sum of the Stirling numbers S(k + 1, j) over j.
    let s = 0n;
    for (let j = 0; j <= k + 1; j++) s += stirling2(k + 1, j);
    bellCache.push(s);
  }
  return at(bellCache, n);
}

function stirling2(n: number, k: number): bigint {
  if (n === 0 && k === 0) return 1n;
  if (n === 0 || k === 0 || k > n) return 0n;
  if (k === 1 || k === n) return 1n;
  const key = `${n},${k}`;
  const hit = stirlingCache.get(key);
  if (hit !== undefined) return hit;
  const val = BigInt(k) * stirling2(n - 1, k) + stirling2(n - 1, k - 1);
  stirlingCache.set(key, val);
  return val;
}

const rgsSuffixCache = new Map<string, bigint>();

/**
 * The number of ways to end a restricted growth string (RGS) with `rem` more values when the
 * largest value so far is `maxUsed`: an RGS of `m` values (`rgs[0] = 0`, and each `rgs[i]` at most
 * one more than the largest before it) is one set partition of `m` elements, `Bell(m)` in all,
 * and `unrankPartition` ranks them by these counts.
 */
function countRgsSuffix(rem: number, maxUsed: number): bigint {
  if (rem === 0) return 1n;
  const key = `${rem},${maxUsed}`;
  const hit = rgsSuffixCache.get(key);
  if (hit !== undefined) return hit;
  // Choice of next value: 0..maxUsed (maxUsed + 1 choices keeping maxUsed) or maxUsed + 1 (1 choice)
  const val =
    BigInt(maxUsed + 1) * countRgsSuffix(rem - 1, maxUsed) + countRgsSuffix(rem - 1, maxUsed + 1);
  rgsSuffixCache.set(key, val);
  return val;
}

function unrankPartition(m: number, idx: bigint): number[] {
  if (m === 0) return [];
  const rgs: number[] = [0];
  let maxUsed = 0;
  let r = idx;
  for (let i = 1; i < m; i++) {
    const rem = m - 1 - i;
    const sameCount = countRgsSuffix(rem, maxUsed);
    const totalSame = BigInt(maxUsed + 1) * sameCount;
    if (r < totalSame) {
      const choice = Number(r / sameCount);
      rgs.push(choice);
      r = r % sameCount;
    } else {
      r -= totalSame;
      maxUsed += 1;
      rgs.push(maxUsed);
    }
  }
  return rgs;
}

function allPartitions(m: number): number[][] {
  if (m === 0) return [[]];
  const out: number[][] = [];
  const cur: number[] = [0];
  function rec(i: number, maxUsed: number) {
    if (i === m) {
      out.push([...cur]);
      return;
    }
    for (let v = 0; v <= maxUsed + 1; v++) {
      cur.push(v);
      rec(i + 1, Math.max(maxUsed, v));
      cur.pop();
    }
  }
  rec(1, 0);
  return out;
}

// ---------------------------------------------------------------------------
// Compositions, trees of sub-owners, needs graphs, groups, roles, key patterns
// ---------------------------------------------------------------------------

/** All compositions of `m` into `n` positive parts (n >= 1, m >= n). */
function compositions(m: number, n: number): number[][] {
  const out: number[][] = [];
  const cur: number[] = [];
  function rec(rem: number, left: number) {
    if (left === 1) {
      out.push([...cur, rem]);
      return;
    }
    for (let x = 1; x <= rem - left + 1; x++) {
      cur.push(x);
      rec(rem - x, left - 1);
      cur.pop();
    }
  }
  rec(m, n);
  return out;
}

/**
 * A labelled task tree with `p` sub-owner tasks at indices `0..p-1` and `n` step tasks at indices
 * `p..p+n-1`. Each sub-owner has `sub: true`, no steps, `subAgent = 1..p`, and holds at least one
 * child (so every leaf sub-owner holds at least one step task). At `p = 0`, indices `0..n-1` are
 * flat top-level tasks. Under task renaming, sub-owners map only to sub-owners and step tasks only
 * to step tasks, so the symmetry group acting on this labelled space is `S_p x S_n`.
 */
interface TreeShape {
  /** parent[t] for each task t (-1 for top-level). */
  parent: number[];
  /** Sibling groups: list of task index arrays, one for top-level (-1) and one for each sub-owner 0..p-1. */
  siblingGroups: number[][];
}

function buildTreeShape(numSubs: number, parent: number[]): TreeShape {
  const groupsMap = new Map<number, number[]>();
  groupsMap.set(-1, []);
  for (let s = 0; s < numSubs; s++) groupsMap.set(s, []);
  for (const [t, par] of parent.entries()) {
    const arr = groupsMap.get(par);
    if (arr === undefined) throw new Error(`invalid parent ${par} for task ${t}`);
    arr.push(t);
  }
  const siblingGroups: number[][] = [];
  const top = groupsMap.get(-1) ?? [];
  if (top.length > 0) siblingGroups.push(top);
  for (let s = 0; s < numSubs; s++) {
    siblingGroups.push(groupsMap.get(s) ?? []);
  }
  return { parent, siblingGroups };
}

/**
 * Enumerate all valid parent arrays for `numSubs` sub-owners (indices 0..numSubs-1) and
 * `numStepTasks` step tasks (indices numSubs..numSubs+numStepTasks-1) with sub-owner nesting
 * depth <= `maxLevels`.
 *
 * Rules:
 * - Every sub-owner `s` has depth in `1..maxLevels` (top-level sub-owner has depth 1,
 *   a sub-owner whose parent is a top-level sub-owner has depth 2, etc.).
 * - Every sub-owner's parent is `-1` or an earlier sub-owner `< s` (to avoid sub-owner cycles
 *   and fix topological order of sub-owners).
 * - Every sub-owner holds at least one child (either a step task or a child sub-owner; and
 *   inductively every leaf sub-owner holds at least one step task).
 * - For `maxLevels === 1`: every sub-owner has `parent = -1`, and every step task has
 *   `parent in {-1, 0, ..., numSubs - 1}`, such that every sub-owner has >= 1 step task.
 */
function enumerateTrees(numSubs: number, numStepTasks: number, maxLevels: number): TreeShape[] {
  if (numSubs === 0) {
    return [buildTreeShape(0, new Array(numStepTasks).fill(-1))];
  }
  if (numStepTasks === 0) return [];
  const out: TreeShape[] = [];
  const subParent = new Array<number>(numSubs).fill(-1);
  const subDepth = new Array<number>(numSubs).fill(1);

  function assignSubParents(s: number) {
    if (s === numSubs) {
      const stepParent = new Array<number>(numStepTasks).fill(-1);
      const hasChild = new Array<boolean>(numSubs).fill(false);
      for (const par of subParent) {
        if (par !== -1) hasChild[par] = true;
      }
      // Count how many sub-owners still need at least one step task
      let missing = 0;
      for (let i = 0; i < numSubs; i++) if (!hasChild[i]) missing++;
      if (missing > numStepTasks) return;

      const childCount = new Array<number>(numSubs).fill(0);
      for (const par of subParent) if (par !== -1) childCount[par] = at(childCount, par) + 1;

      function assignSteps(k: number, remMissing: number) {
        if (k === numStepTasks) {
          if (remMissing === 0) {
            out.push(buildTreeShape(numSubs, [...subParent, ...stepParent]));
          }
          return;
        }
        const remSteps = numStepTasks - k;
        if (remMissing > remSteps) return;
        // Try parent = -1 (only if remMissing < remSteps)
        if (remMissing < remSteps) {
          stepParent[k] = -1;
          assignSteps(k + 1, remMissing);
        }
        for (let p = 0; p < numSubs; p++) {
          const wasEmpty = childCount[p] === 0;
          if (!wasEmpty && remMissing === remSteps) continue;
          stepParent[k] = p;
          childCount[p] = at(childCount, p) + 1;
          assignSteps(k + 1, remMissing - (wasEmpty ? 1 : 0));
          childCount[p] = at(childCount, p) - 1;
        }
      }
      assignSteps(0, missing);
      return;
    }
    // s can have parent = -1 (depth 1) or any j < s with subDepth[j] < maxLevels
    subParent[s] = -1;
    subDepth[s] = 1;
    assignSubParents(s + 1);
    if (maxLevels > 1) {
      for (let j = 0; j < s; j++) {
        const depth = at(subDepth, j);
        if (depth < maxLevels) {
          subParent[s] = j;
          subDepth[s] = depth + 1;
          assignSubParents(s + 1);
        }
      }
    }
  }

  assignSubParents(0);
  return out;
}

// ---------------------------------------------------------------------------
// Needs graphs on a sibling group of size k
// ---------------------------------------------------------------------------

const dagCache = new Map<string, number[]>();

function isDag(k: number, mask: number): boolean {
  // Kahn's algorithm
  const indeg = new Array<number>(k).fill(0);
  for (let i = 0; i < k; i++) {
    for (let j = 0; j < k; j++) {
      if ((mask >> (i * k + j)) & 1) {
        if (i === j) return false;
        indeg[i] = at(indeg, i) + 1; // edge j -> i (i needs j, so j must come before i)
      }
    }
  }
  const queue: number[] = [];
  for (let i = 0; i < k; i++) if (indeg[i] === 0) queue.push(i);
  let visited = 0;
  while (visited < queue.length) {
    const u = at(queue, visited++);
    for (let v = 0; v < k; v++) {
      if ((mask >> (v * k + u)) & 1) {
        indeg[v] = at(indeg, v) - 1;
        if (indeg[v] === 0) queue.push(v);
      }
    }
  }
  return visited === k;
}

/**
 * Returns adjacency bitmask representation of all directed graphs (or DAGs) on k vertices.
 * Bit `i * k + j` is 1 iff vertex `i` needs vertex `j`.
 */
function enumerateGraphs(k: number, mode: NeedsMode): number[] {
  if (k * k > 30) {
    throw new Error(
      `the needs of ${k} tasks under one parent take ${k * k} bits, more than the 30 of a needs mask: at most 5 tasks under one parent`
    );
  }
  const key = `${k},${mode}`;
  const hit = dagCache.get(key);
  if (hit !== undefined) return hit;
  const total = 1 << (k * k);
  const out: number[] = [];
  for (let mask = 0; mask < total; mask++) {
    if (mode === "any" || isDag(k, mask)) out.push(mask);
  }
  dagCache.set(key, out);
  return out;
}

// ---------------------------------------------------------------------------
// Roles & joined groups for a single step task of length `len`
// ---------------------------------------------------------------------------

interface RoleSeqInfo {
  roles: Role[];
  hasImpl: boolean;
  hasAttest: boolean;
  /** Bitmasks of joins: bit i (0 <= i < len-1) = 1 iff step i+1 joins step i. */
  groupMasks: number[];
}

/** The most entries a JavaScript array holds. */
const MAX_ARRAY_LENGTH = 2 ** 32 - 1;

const isTR = (r: Role) => r === "Test" || r === "Review";
const isTRO = (r: Role) => r === "Test" || r === "Review" || r === "Other";

/**
 * The count of masks that `allowedGroupMasks` returns for `roles`, without listing them. Under
 * `tr` it counts the masks by whether the group of the last step read starts with Test or Review.
 */
function allowedGroupMaskCount(roles: Role[], mode: GroupsMode): number {
  if (roles.length <= 1) return 1;
  if (mode === "any") return 2 ** (roles.length - 1);
  let fromTR = isTR(at(roles, 0)) ? 1 : 0;
  let fromOther = 1 - fromTR;
  for (let i = 1; i < roles.length; i++) {
    const role = at(roles, i);
    const joined = isTRO(role) ? fromTR : 0;
    const total = fromTR + fromOther;
    if (isTR(role)) {
      fromTR = total + joined;
      fromOther = 0;
    } else {
      fromTR = joined;
      fromOther = total;
    }
  }
  return fromTR + fromOther;
}

/**
 * Allowed join bitmasks for a sequence of roles.
 * Join masks hold 32 bits, and the returned array holds at most 2^32 - 1 masks. So 33 steps whose
 * 32 joins are each free do not fit: every sequence under `any`, and under `tr` a sequence whose
 * steps are each Test or Review, the last one Other too.
 * - `any`: every bit i in 0..len-2 may be 0 or 1.
 * - `tr`: a join group of size >= 2 must start with Test or Review, and every following
 *   step in that joined group must be Test, Review, or Other.
 *   Equivalently: bit i (joining step i+1 to step i's group) can be 1 iff:
 *   - step i+1 is in {Test, Review, Other}, AND
 *   - the start of step i's group is in {Test, Review}.
 */
export function allowedGroupMasks(roles: Role[], mode: GroupsMode): number[] {
  const len = roles.length;
  if (len > 33) {
    throw new Error(
      `the joins of ${len} steps take ${len - 1} bits, more than the 32 of a join mask`
    );
  }
  if (len <= 1) return [0];
  const count = allowedGroupMaskCount(roles, mode);
  if (count > MAX_ARRAY_LENGTH) {
    throw new Error(
      `groups=${mode} for ${len} steps requires ${count} masks, more than the ${MAX_ARRAY_LENGTH} entries of a JavaScript array`
    );
  }
  if (mode === "any") {
    const out: number[] = [];
    for (let m = 0; m < count; m++) out.push(m);
    return out;
  }
  const out: number[] = [];
  function rec(i: number, mask: number, groupStart: Role) {
    if (i === len) {
      out.push(mask);
      return;
    }
    // Option 0: start new group at step i
    rec(i + 1, mask, at(roles, i));
    // Option 1: join step i to current group (only if groupStart is T/R and roles[i] is T/R/O)
    if (isTR(groupStart) && isTRO(at(roles, i))) {
      rec(i + 1, mask | (1 << (i - 1)), groupStart);
    }
  }
  rec(1, 0, at(roles, 0));
  return out;
}

function groupMaskToPos(len: number, mask: number): number[] {
  const pos: number[] = [0];
  for (let i = 1; i < len; i++) {
    const prev = at(pos, i - 1);
    pos.push(((mask >> (i - 1)) & 1) === 1 ? prev : prev + 1);
  }
  return pos;
}

function enumerateRoleSeqs(len: number, alphabet: Role[], groupsMode: GroupsMode): RoleSeqInfo[] {
  const out: RoleSeqInfo[] = [];
  const cur: Role[] = [];
  function rec(i: number) {
    if (i === len) {
      const roles = [...cur];
      const hasImpl = roles.includes("Impl");
      const hasAttest = roles.includes("Test") || roles.includes("Review");
      const groupMasks = allowedGroupMasks(roles, groupsMode);
      out.push({ roles, hasImpl, hasAttest, groupMasks });
      return;
    }
    for (const r of alphabet) {
      cur.push(r);
      rec(i + 1);
      cur.pop();
    }
  }
  rec(0);
  return out;
}

/**
 * Count (roleSeq, groupMask) pairs for a single task of length `len`, split into:
 * - `other`: tasks that are NOT attest-only (either have Impl, or have neither Test nor Review)
 * - `attOnly`: tasks with NO Impl and at least one Test or Review
 */
function countTaskRoleGroupPairs(
  len: number,
  alphabet: Role[],
  groupsMode: GroupsMode
): { other: bigint; attOnly: bigint } {
  if (groupsMode === "any") {
    const groups = 1n << BigInt(len - 1);
    const A = BigInt(alphabet.length);
    const hasI = alphabet.includes("Impl") ? 1 : 0;
    const hasT = alphabet.includes("Test") ? 1 : 0;
    const hasR = alphabet.includes("Review") ? 1 : 0;
    const allr = A ** BigInt(len);
    const noI = BigInt(alphabet.length - hasI) ** BigInt(len);
    const noITR = BigInt(alphabet.length - hasI - hasT - hasR) ** BigInt(len);
    const attOnly = (noI - noITR) * groups;
    return { other: (allr - (noI - noITR)) * groups, attOnly };
  }
  // For `tr`, use DP over step index tracking:
  // (groupStartIsTR: 0|1, hasImpl: 0|1, hasAttest: 0|1)
  const nI = BigInt(alphabet.filter((r) => r === "Impl").length);
  const nTR = BigInt(alphabet.filter((r) => r === "Test" || r === "Review").length);
  const nO = BigInt(alphabet.filter((r) => r === "Other").length);
  // State index: (gTR << 2) | (hasI << 1) | hasA
  // Adds `x` to the count of state `st` in `counts`.
  const add = (counts: bigint[], st: number, x: bigint) => {
    counts[st] = at(counts, st) + x;
  };
  let dp = new Array<bigint>(8).fill(0n);
  // First step (starts a new group)
  add(dp, (0 << 2) | (1 << 1) | 0, nI);
  add(dp, (1 << 2) | (0 << 1) | 1, nTR);
  add(dp, (0 << 2) | (0 << 1) | 0, nO);
  for (let step = 1; step < len; step++) {
    const next = new Array<bigint>(8).fill(0n);
    for (const [st, c] of dp.entries()) {
      if (c === 0n) continue;
      const gTR = (st >> 2) & 1;
      const hasI = (st >> 1) & 1;
      const hasA = st & 1;
      // Start new group with I, T/R, or O
      add(next, (0 << 2) | (1 << 1) | hasA, c * nI);
      add(next, (1 << 2) | (hasI << 1) | 1, c * nTR);
      add(next, (0 << 2) | (hasI << 1) | hasA, c * nO);
      // Join current group (allowed only when gTR === 1, with T/R or O; keeps gTR = 1)
      if (gTR === 1) {
        add(next, (1 << 2) | (hasI << 1) | 1, c * nTR);
        add(next, (1 << 2) | (hasI << 1) | hasA, c * nO);
      }
    }
    dp = next;
  }
  let other = 0n;
  let attOnly = 0n;
  for (const [st, c] of dp.entries()) {
    const hasI = (st >> 1) & 1;
    const hasA = st & 1;
    if (hasI === 0 && hasA === 1) attOnly += c;
    else other += c;
  }
  return { other, attOnly };
}

/** `enumerateRoleSeqs` for each task length 1..spec.steps, by length. */
function roleSeqsByLength(spec: FamilySpec): Map<number, RoleSeqInfo[]> {
  const alphabet = parseAlphabet(spec.roles);
  const seqs = new Map<number, RoleSeqInfo[]>();
  for (let l = 1; l <= spec.steps; l++) seqs.set(l, enumerateRoleSeqs(l, alphabet, spec.groups));
  return seqs;
}

/** `countTaskRoleGroupPairs` for each task length 1..spec.steps, by length. */
function roleGroupPairsByLength(spec: FamilySpec): Map<number, { other: bigint; attOnly: bigint }> {
  const alphabet = parseAlphabet(spec.roles);
  const pairs = new Map<number, { other: bigint; attOnly: bigint }>();
  for (let l = 1; l <= spec.steps; l++) {
    pairs.set(l, countTaskRoleGroupPairs(l, alphabet, spec.groups));
  }
  return pairs;
}

// ---------------------------------------------------------------------------
// Agent key assignment (partitions | fresh | patterns)
// ---------------------------------------------------------------------------

/** The agent of a step keyed `owner`: the issue owner 0 at the top, else its parent's sub-owner. */
function stepOwnerAgent(tasks: TaskDef[], taskIdx: number): number {
  const { parent } = at(tasks, taskIdx);
  return parent === -1 ? 0 : at(tasks, parent).subAgent;
}

function freshAgents(m: number, firstFree: number): number[] {
  const out = new Array<number>(m);
  for (let i = 0; i < m; i++) out[i] = firstFree + i;
  return out;
}

function assignPairShared(m: number, a: number, b: number, firstFree: number): number[] {
  const lo = Math.min(a, b);
  const hi = Math.max(a, b);
  const out = new Array<number>(m);
  let next = firstFree;
  for (let i = 0; i < m; i++) {
    if (i === hi) out[i] = at(out, lo);
    else out[i] = next++;
  }
  return out;
}

function assignOwner(m: number, stepIdx: number, ownerAgent: number, firstFree: number): number[] {
  const out = new Array<number>(m);
  let next = firstFree;
  for (let i = 0; i < m; i++) {
    if (i === stepIdx) out[i] = ownerAgent;
    else out[i] = next++;
  }
  return out;
}

export function patternAssignments(
  tasks: TaskDef[],
  steps: StepDef[],
  numSubs: number
): number[][] {
  const m = steps.length;
  const firstFree = numSubs + 1;
  const seen = new Set<string>();
  const out: number[][] = [];
  const add = (agents: number[]) => {
    const key = agents.join(",");
    if (!seen.has(key)) {
      seen.add(key);
      out.push(agents);
    }
  };

  // 1. All fresh
  add(freshAgents(m, firstFree));

  // 2a. An Impl key shared by two Impl steps of two tasks
  for (const [i, si] of steps.entries()) {
    if (si.role !== "Impl") continue;
    for (let j = i + 1; j < m; j++) {
      const sj = at(steps, j);
      if (sj.role === "Impl" && sj.task !== si.task) {
        add(assignPairShared(m, i, j, firstFree));
      }
    }
  }

  // 2b. An attesting step keyed to an Impl step of a task it attests
  for (const [i, s] of steps.entries()) {
    if (s.role !== "Test" && s.role !== "Review") continue;
    const targs = targets({ tasks, steps }, s);
    if (targs.length === 0) continue;
    const targSet = new Set(targs);
    for (const [j, sj] of steps.entries()) {
      if (sj.role === "Impl" && targSet.has(sj.task)) {
        add(assignPairShared(m, i, j, firstFree));
      }
    }
  }

  // 2c. A Review key shared by two Review steps of two tasks
  for (const [i, si] of steps.entries()) {
    if (si.role !== "Review") continue;
    for (let j = i + 1; j < m; j++) {
      const sj = at(steps, j);
      if (sj.role === "Review" && sj.task !== si.task) {
        add(assignPairShared(m, i, j, firstFree));
      }
    }
  }

  // 2d. An Other step keyed `owner`
  for (const [i, s] of steps.entries()) {
    if (s.role === "Other") {
      add(assignOwner(m, i, stepOwnerAgent(tasks, s.task), firstFree));
    }
  }

  return out;
}

/**
 * Compute the set of agent-key assignments for a base plan (tasks & steps with roles, needs,
 * attests, parent, sub, subAgent already fixed, before added parts).
 *
 * Agent numbering matches `gen/plans.ts`:
 * - 0 is the issue owner (top-level `owner`)
 * - 1..numSubs are the sub-owners (`subAgent = 1..numSubs` in task order)
 * - fresh / shared non-owner keys take numbers starting from `numSubs + 1` in step order.
 *
 * For `fresh`: 1 assignment, every step gets `numSubs + 1 + s`.
 * For `partitions`: Bell(m) assignments, one per set partition of the `m` steps; block `b` gets
 *   agent `numSubs + 1 + b`.
 * For `patterns` (`patternAssignments`):
 *   1. All fresh.
 *   2. Plus each plan obtained by ONE of these:
 *      (a) An Impl key shared by two Impl steps of two distinct tasks (the two steps share one
 *          agent, all other steps fresh).
 *      (b) An attesting step (Test or Review) keyed to an Impl step of a task it attests
 *          (by `targets`, which for an implTask is itself and for an attest-only task is its
 *          attests/needs that hold work).
 *      (c) A Review key shared by two Review steps of two distinct tasks.
 *      (d) An Other step keyed `owner` (0 if its task's parent is -1, else parent's subAgent).
 */
function keyAssignments(
  tasks: TaskDef[],
  steps: StepDef[],
  numSubs: number,
  mode: KeysMode
): number[][] {
  const m = steps.length;
  const firstFree = numSubs + 1;
  if (mode === "fresh") return [freshAgents(m, firstFree)];
  if (mode === "partitions") {
    return allPartitions(m).map((rgs) => rgs.map((b) => firstFree + b));
  }
  return patternAssignments(tasks, steps, numSubs);
}

// ---------------------------------------------------------------------------
// Building a Plan value and canonicalising under task renaming
// ---------------------------------------------------------------------------

/** Build a complete Plan (including R24 added parts) from base tasks and steps. */
export function finalizePlan(name: string, tasks: TaskDef[], steps: StepDef[]): Plan {
  const copiedTasks: TaskDef[] = tasks.map((d, idx) => ({
    id: d.id || `t${idx}`,
    parent: d.parent,
    sub: d.sub,
    subAgent: d.subAgent,
    needs: [...d.needs].sort((a, b) => a - b),
    merges: d.merges,
    attests: [...d.attests].sort((a, b) => a - b),
    hasAttests: d.hasAttests,
    added: d.added,
  }));
  const copiedSteps: StepDef[] = steps.map((s) => ({
    task: s.task,
    role: s.role,
    agent: s.agent,
    pos: s.pos,
    label: s.label || roleLabel(s.role),
  }));
  return withAddedParts({ name, tasks: copiedTasks, steps: copiedSteps, addedFor: [] });
}

function emptyPlan(name = "p0"): Plan {
  return { name, tasks: [], steps: [], addedFor: [] };
}

/** The shape of the plan with no task, which every family holds unless its `shape` excludes it. */
const EMPTY_SHAPE = shape(emptyPlan());

/**
 * Strip R24 added parts so canonicalisation operates on the base plan (and re-applies added parts
 * deterministically afterwards).
 */
function basePart(p: Plan): { tasks: TaskDef[]; steps: StepDef[] } {
  const keepIdx: number[] = [];
  const oldToNew = new Map<number, number>();
  for (const [i, d] of p.tasks.entries()) {
    if (!d.added) {
      oldToNew.set(i, keepIdx.length);
      keepIdx.push(i);
    }
  }
  const tasks: TaskDef[] = keepIdx.map((old) => {
    const d = at(p.tasks, old);
    return {
      id: d.id,
      parent: d.parent === -1 ? -1 : (oldToNew.get(d.parent) ?? -1),
      sub: d.sub,
      subAgent: d.subAgent,
      needs: d.needs.flatMap((j) => {
        const mapped = oldToNew.get(j);
        return mapped === undefined ? [] : [mapped];
      }),
      merges: d.merges,
      attests: d.attests.flatMap((j) => {
        const mapped = oldToNew.get(j);
        return mapped === undefined ? [] : [mapped];
      }),
      hasAttests: d.hasAttests,
      added: false,
    };
  });
  const steps: StepDef[] = p.steps.flatMap((s) => {
    const task = oldToNew.get(s.task);
    return task === undefined
      ? []
      : [{ task, role: s.role, agent: s.agent, pos: s.pos, label: s.label }];
  });
  return { tasks, steps };
}

const ROLE_CODE: Record<Role, number> = { Impl: 0, Test: 1, Review: 2, Other: 3 };

/**
 * Permute the base tasks of a plan by `perm` (where `newIdx = perm[oldIdx]`),
 * re-order steps in task order (preserving within-task step order), and normalise
 * sub-owner agents (`1..numSubs` in new task order) and step agents (keeping owner 0
 * and sub-owner agents mapped to their new sub-owner numbers, and non-owner agents
 * numbered `numSubs+1, ...` in first-appearance order).
 */
export function permuteBasePlan(
  tasks: TaskDef[],
  steps: StepDef[],
  perm: number[]
): { tasks: TaskDef[]; steps: StepDef[]; key: string } {
  const n = tasks.length;
  const inv = new Array<number>(n);
  for (let old = 0; old < n; old++) inv[at(perm, old)] = old;

  // Map old sub-owner agent id -> new sub-owner agent id
  const oldSubAgentToNew = new Map<number, number>();
  let nextSub = 1;
  const newTasks: TaskDef[] = new Array(n);
  for (let nw = 0; nw < n; nw++) {
    const old = at(inv, nw);
    const d = at(tasks, old);
    const newSubAgent = d.sub ? nextSub++ : -1;
    if (d.sub) oldSubAgentToNew.set(d.subAgent, newSubAgent);
    newTasks[nw] = {
      id: `t${nw}`,
      parent: d.parent === -1 ? -1 : at(perm, d.parent),
      sub: d.sub,
      subAgent: newSubAgent,
      needs: d.needs.map((j) => at(perm, j)).sort((a, b) => a - b),
      merges: d.merges,
      attests: d.attests.map((j) => at(perm, j)).sort((a, b) => a - b),
      hasAttests: d.hasAttests,
      added: false,
    };
  }

  // Group steps by old task index (preserving order within each task)
  const stepsByOldTask: StepDef[][] = Array.from({ length: n }, () => []);
  for (const s of steps) at(stepsByOldTask, s.task).push(s);

  // Owner 0 stays, a sub-owner's agent becomes its new number, and every other agent takes the
  // next number at its first step in the new order.
  const nonOwnerMap = new Map<number, number>();
  let nextAgent = nextSub;
  const agentOf = (old: number): number => {
    if (old === 0) return 0;
    const subMapped = oldSubAgentToNew.get(old);
    if (subMapped !== undefined) return subMapped;
    const hit = nonOwnerMap.get(old);
    if (hit !== undefined) return hit;
    nonOwnerMap.set(old, nextAgent);
    return nextAgent++;
  };
  const newSteps: StepDef[] = [];
  for (let nw = 0; nw < n; nw++) {
    for (const s of at(stepsByOldTask, at(inv, nw))) {
      newSteps.push({
        task: nw,
        role: s.role,
        agent: agentOf(s.agent),
        pos: s.pos,
        label: s.label || roleLabel(s.role),
      });
    }
  }

  // The renamed plan as one string, which `canonicalise` compares with `<`.
  const encTask = newTasks
    .map(
      (d) =>
        `${d.parent + 1},${d.sub ? 1 : 0},${d.merges ? 1 : 0},${d.hasAttests ? 1 : 0},` +
        `[${d.needs.join(".")}],[${d.attests.join(".")}]`
    )
    .join(";");
  const encStep = newSteps
    .map((s) => `${s.task},${ROLE_CODE[s.role]},${s.pos},${s.agent}`)
    .join(";");
  const key = `${n}|${encTask}|${encStep}`;
  return { tasks: newTasks, steps: newSteps, key };
}

/**
 * The least renaming of the base tasks of a plan (`basePart`) by the key of `permuteBasePlan`: the
 * renamed tasks and steps, and their key. For up to seven tasks it tries every permutation, with no
 * pruning, so every renaming of a plan gets one key. Above seven (sim12), it refines the tasks by
 * Weisfeiler-Leman colours and tries every permutation that keeps each colour's tasks together in
 * colour order; above 720 such permutations it keeps the refined order, which is not guaranteed
 * canonical: two renamings of one plan may then get two keys.
 */
function canonicalBase(p: Plan): { tasks: TaskDef[]; steps: StepDef[]; key: string } {
  const { tasks, steps } = basePart(p);
  const n = tasks.length;
  if (n === 0) return { tasks, steps, key: "0||" };

  if (n <= 7) {
    const perms = allPermutations(n);
    let best = permuteBasePlan(tasks, steps, at(perms, 0));
    for (let i = 1; i < perms.length; i++) {
      const res = permuteBasePlan(tasks, steps, at(perms, i));
      if (res.key < best.key) best = res;
    }
    return best;
  }

  // Group steps per task to compute permutation-invariant task signatures
  const stepsByTask: StepDef[][] = Array.from({ length: n }, () => []);
  for (const s of steps) at(stepsByTask, s.task).push(s);

  const depthOf = (t: number): number => {
    let d = 0;
    let cur = at(tasks, t).parent;
    const seen = new Set<number>([t]);
    while (cur !== -1 && !seen.has(cur)) {
      seen.add(cur);
      d++;
      cur = at(tasks, cur).parent;
    }
    return d;
  };

  // Weisfeiler-Leman colour refinement for n > 7 (sim12)
  const indeg = new Array<number>(n).fill(0);
  const childCount = new Array<number>(n).fill(0);
  for (const d of tasks) {
    for (const j of d.needs) indeg[j] = at(indeg, j) + 1;
    if (d.parent !== -1) childCount[d.parent] = at(childCount, d.parent) + 1;
  }
  let color = tasks.map((d, t) => {
    const seq = at(stepsByTask, t)
      .map((s) => `${ROLE_CODE[s.role]}:${s.pos}`)
      .join(",");
    return `${depthOf(t)}|${d.sub ? 1 : 0}|${d.merges ? 1 : 0}|${d.hasAttests ? 1 : 0}|${d.needs.length}|${d.attests.length}|${indeg[t]}|${childCount[t]}|${seq}`;
  });
  for (let round = 0; round < n; round++) {
    const next = tasks.map((d, t) => {
      const pCol = d.parent === -1 ? "-" : color[d.parent];
      const nCols = d.needs
        .map((j) => color[j])
        .sort()
        .join(",");
      const aCols = d.attests
        .map((j) => color[j])
        .sort()
        .join(",");
      return `${color[t]}|P(${pCol})|N(${nCols})|A(${aCols})`;
    });
    const uniq = [...new Set(next)].sort();
    const rank = new Map(uniq.map((v, idx) => [v, String(idx)]));
    const nextRank = next.map((v) => rank.get(v) ?? "");
    if (nextRank.every((v, idx) => v === color[idx])) break;
    color = nextRank;
  }
  // Order tasks by refined colour; permute within small tie groups if total permutations <= 720
  const groups = new Map<string, number[]>();
  for (const [t, c] of color.entries()) {
    const g = groups.get(c) ?? [];
    g.push(t);
    groups.set(c, g);
  }
  const sortedKeys = [...groups.keys()].sort((a, b) => Number(a) - Number(b));
  const buckets = sortedKeys.map((k) => groups.get(k) ?? []);
  let totalPerms = 1;
  for (const b of buckets) {
    for (let k = 2; k <= b.length; k++) {
      totalPerms *= k;
      if (totalPerms > 720) break;
    }
  }
  if (totalPerms <= 720) {
    let bestKey: string | undefined;
    let bestTasks: TaskDef[] = tasks;
    let bestSteps: StepDef[] = steps;
    const order: number[] = [];
    const recBucket = (bIdx: number) => {
      if (bIdx === buckets.length) {
        const perm = new Array<number>(n);
        for (let pos = 0; pos < n; pos++) perm[at(order, pos)] = pos;
        const res = permuteBasePlan(tasks, steps, perm);
        if (bestKey === undefined || res.key < bestKey) {
          bestKey = res.key;
          bestTasks = res.tasks;
          bestSteps = res.steps;
        }
        return;
      }
      const b = at(buckets, bIdx);
      const used = new Array<boolean>(b.length).fill(false);
      const recElem = (k: number) => {
        if (k === b.length) {
          recBucket(bIdx + 1);
          return;
        }
        for (let i = 0; i < b.length; i++) {
          if (used[i]) continue;
          used[i] = true;
          order.push(at(b, i));
          recElem(k + 1);
          order.pop();
          used[i] = false;
        }
      };
      recElem(0);
    };
    recBucket(0);
    return { tasks: bestTasks, steps: bestSteps, key: bestKey ?? "" };
  }
  // Fallback for large symmetry buckets: use refined order directly
  const order = buckets.flat();
  const perm = new Array<number>(n);
  for (let pos = 0; pos < n; pos++) perm[at(order, pos)] = pos;
  return permuteBasePlan(tasks, steps, perm);
}

/** A plan canonicalised under renaming of tasks (`canonicalBase`), with its added parts, and its key. */
export function canonicalise(p: Plan): { plan: Plan; key: string } {
  const c = canonicalBase(p);
  return { plan: finalizePlan(p.name, c.tasks, c.steps), key: c.key };
}

// ---------------------------------------------------------------------------
// Arithmetic counter for labelled plans (no enumeration for large bounds)
// ---------------------------------------------------------------------------

/**
 * Full-bound spec corresponding to a given family spec (same tasks, steps, subowners, levels,
 * roles, but relaxing groups=any, needs=any, merges=any, keys=partitions, attests=any, no shape,
 * no canonical, no sample).
 */
export function fullBoundSpec(spec: FamilySpec): FamilySpec {
  return {
    tasks: spec.tasks,
    steps: spec.steps,
    subowners: spec.subowners,
    levels: spec.levels,
    roles: spec.roles,
    groups: "any",
    needs: "any",
    merges: "any",
    keys: "partitions",
    attests: "any",
    canonical: false,
  };
}

/**
 * Count labelled plans of a spec arithmetically (works for any groups/needs/merges/attests and
 * keys in {partitions, fresh}, and without shape/canonical/sample).
 *
 * The count:
 * - Empty plan (+1)
 * - For each `numSubs` in 0..P, `n` step tasks in 1..N, `m` total steps in n..M:
 *   - For each valid tree (parent assignment of `numSubs` sub-owners and `n` step tasks, depth <= levels):
 *     - For each composition `lens` of `m` into `n` positive parts:
 *       - For each sibling group, sum over allowed needs graphs:
 *         - `merges`: if mergesMode == "any", `2^used` (where `used` = vertices in this sibling group
 *           that are needed by at least one sibling in this group); else 1.
 *         - For each step task `t` in the sibling group:
 *           - `(other, attOnly)` pairs of `(roles, groups)` for length `lens[t]`.
 *           - If `attestsMode == "any"`: factor is `other + attOnly * 2^outdeg(t)`.
 *           - If `attestsMode == "needs"`: factor is `other + attOnly`.
 *       - Multiply across sibling groups, and multiply by `Bell(m)` if `keys == "partitions"`, or `1` if `fresh`.
 */
export function countLabelledExact(spec: FamilySpec): bigint {
  if (spec.shape !== undefined || spec.canonical || spec.keys === "patterns") {
    throw new Error(
      "countLabelledExact does not handle shape, canonical, or keys=patterns directly"
    );
  }
  const rgCache = roleGroupPairsByLength(spec);

  let total = 1n; // empty plan

  for (let p = 0; p <= spec.subowners; p++) {
    for (let n = 1; n <= spec.tasks; n++) {
      const trees = enumerateTrees(p, n, spec.levels);
      if (trees.length === 0) continue;

      for (let m = n; m <= spec.steps; m++) {
        const keyFactor = spec.keys === "partitions" ? bell(m) : 1n;
        const comps = compositions(m, n);

        for (const tree of trees) {
          // Pre-enumerate allowed graphs for each sibling group of this tree
          const sibGraphs = tree.siblingGroups.map((g) => enumerateGraphs(g.length, spec.needs));

          for (const lens of comps) {
            // lens[i] is the step count of step task (p + i)
            let treeProd = 1n;
            for (let gIdx = 0; gIdx < tree.siblingGroups.length; gIdx++) {
              const sibs = at(tree.siblingGroups, gIdx);
              const k = sibs.length;
              const graphs = at(sibGraphs, gIdx);
              let gsum = 0n;
              for (const mask of graphs) {
                let used = 0;
                if (spec.merges === "any") {
                  for (let j = 0; j < k; j++) {
                    let isUsed = false;
                    for (let i = 0; i < k; i++) {
                      if ((mask >> (i * k + j)) & 1) {
                        isUsed = true;
                        break;
                      }
                    }
                    if (isUsed) used++;
                  }
                }
                const mergesFactor = 1n << BigInt(used);
                let prod = 1n;
                for (let i = 0; i < k; i++) {
                  const taskId = at(sibs, i);
                  if (taskId < p) {
                    // Sub-owner task: no steps, no roles, no attests choice
                    continue;
                  }
                  const len = at(lens, taskId - p);
                  const { other, attOnly } = rgCache.get(len) ?? { other: 0n, attOnly: 0n };
                  if (spec.attests === "any") {
                    let outdeg = 0;
                    for (let j = 0; j < k; j++) {
                      if ((mask >> (i * k + j)) & 1) outdeg++;
                    }
                    prod *= other + attOnly * (1n << BigInt(outdeg));
                  } else {
                    prod *= other + attOnly;
                  }
                }
                gsum += prod * mergesFactor;
              }
              treeProd *= gsum;
              if (treeProd === 0n) break;
            }
            total += treeProd * keyFactor;
          }
        }
      }
    }
  }

  return total;
}

/**
 * The labelled plans of the full bound that a spec lies in (`fullBoundSpec`), where the arithmetic
 * counter counts them in reach: up to 4 tasks, 2 sub-owners and one level; else undefined.
 */
function fullBoundCount(spec: FamilySpec): bigint | undefined {
  return spec.tasks <= 4 && spec.subowners <= 2 && spec.levels <= 1
    ? countLabelledExact(fullBoundSpec(spec))
    : undefined;
}

// ---------------------------------------------------------------------------
// Exact arithmetic / Burnside counter (labelled and canonical, with optional shape)
// ---------------------------------------------------------------------------

/** Every permutation of 0..k-1, by Heap's algorithm, starting with the identity. */
export function allPermutations(k: number): number[][] {
  if (k === 0) return [[]];
  const out: number[][] = [];
  const a = Array.from({ length: k }, (_, i) => i);
  const c = new Array<number>(k).fill(0);
  out.push([...a]);
  let i = 0;
  while (i < k) {
    const ci = at(c, i);
    if (ci < i) {
      const s = i % 2 === 0 ? 0 : ci;
      const tmp = at(a, s);
      a[s] = at(a, i);
      a[i] = tmp;
      out.push([...a]);
      c[i] = ci + 1;
      i = 0;
    } else {
      c[i] = 0;
      i++;
    }
  }
  return out;
}

function cyclesOf(perm: number[], elements: number[]): number[][] {
  const inSet = new Set(elements);
  const seen = new Set<number>();
  const cycles: number[][] = [];
  for (const start of elements) {
    if (seen.has(start)) continue;
    const cyc: number[] = [];
    let cur = start;
    while (!seen.has(cur) && inSet.has(cur)) {
      seen.add(cur);
      cyc.push(cur);
      cur = at(perm, cur);
    }
    cycles.push(cyc);
  }
  return cycles;
}

function permPower(perm: number[], exp: number): number[] {
  const n = perm.length;
  let cur = Array.from({ length: n }, (_, i) => i);
  for (let e = 0; e < exp; e++) {
    cur = cur.map((x) => at(perm, x));
  }
  return cur;
}

function countFixedPartitions(
  m: number,
  stepPerm: number[],
  stepTask: number[],
  wantShared?: number
): bigint {
  const parts = allPartitions(m);
  let count = 0n;
  const blockMap = new Int32Array(m);
  const usedTarget = new Uint8Array(m);
  const blockTaskMask = new Int32Array(m);
  for (const rgs of parts) {
    blockMap.fill(-1);
    usedTarget.fill(0);
    let ok = true;
    for (let s = 0; s < m; s++) {
      const b = at(rgs, s);
      const target = at(rgs, at(stepPerm, s));
      const prev = at(blockMap, b);
      if (prev === -1) {
        if (usedTarget[target]) {
          ok = false;
          break;
        }
        blockMap[b] = target;
        usedTarget[target] = 1;
      } else if (prev !== target) {
        ok = false;
        break;
      }
    }
    if (!ok) continue;
    if (wantShared !== undefined) {
      blockTaskMask.fill(0);
      let maxB = 0;
      for (let s = 0; s < m; s++) {
        const b = at(rgs, s);
        if (b > maxB) maxB = b;
        blockTaskMask[b] = at(blockTaskMask, b) | (1 << at(stepTask, s));
      }
      let shared = 0;
      for (let b = 0; b <= maxB; b++) {
        const mask = at(blockTaskMask, b);
        if ((mask & (mask - 1)) !== 0) shared++;
      }
      if (shared !== wantShared) continue;
    }
    count++;
  }
  return count;
}

/**
 * Exact counter using Burnside's lemma over task renamings `S_p x S_n`.
 * Handles both labelled (`canonical: false`) and canonical (`canonical: true`) families,
 * with or without `--shape`, and all options (`groups`, `needs`, `merges`, `keys`, `attests`).
 */
export function countByBurnside(spec: FamilySpec): {
  canonicalCount: bigint;
  labelledCount: bigint;
} {
  if (spec.levels > 1 && spec.subowners > 1 && spec.canonical) {
    throw new Error("countByBurnside requires levels<=1 or subowners<=1 when canonical");
  }
  const rgCache = roleGroupPairsByLength(spec);
  const roleSeqCache =
    spec.keys === "patterns" ? roleSeqsByLength(spec) : new Map<number, RoleSeqInfo[]>();
  const wantShape = spec.shape;
  const wantShared = wantShape?.sharedKeys;

  const emptyMatches = wantShape === undefined || shapeEquals(EMPTY_SHAPE, wantShape);
  let labelledTotal = emptyMatches ? 1n : 0n;
  let canonicalTotal = emptyMatches ? 1n : 0n;

  for (let p = 0; p <= spec.subowners; p++) {
    const subPerms = spec.canonical ? allPermutations(p) : [Array.from({ length: p }, (_, i) => i)];
    for (let n = 1; n <= spec.tasks; n++) {
      if (wantShape !== undefined && p + n !== wantShape.tasks) continue;
      const trees = enumerateTrees(p, n, spec.levels).filter((tree) => {
        if (wantShape === undefined) return true;
        const parts = tree.parent.filter((par) => par !== -1).length;
        return parts === wantShape.parts && treeDepth(tree) === wantShape.depth;
      });
      if (trees.length === 0) continue;

      const stepPerms = spec.canonical
        ? allPermutations(n)
        : [Array.from({ length: n }, (_, i) => i)];
      const perms: number[][] = [];
      for (const sp of subPerms) {
        for (const tp of stepPerms) {
          perms.push([...sp, ...tp.map((x) => p + x)]);
        }
      }
      const groupSize = BigInt(perms.length);

      const minM = wantShape !== undefined ? wantShape.steps : n;
      const maxM = wantShape !== undefined ? wantShape.steps : spec.steps;
      if (minM < n || maxM > spec.steps || minM > maxM) continue;

      for (let m = minM; m <= maxM; m++) {
        const allComps = compositions(m, n);
        let fixSum = 0n;
        let idCount = 0n;

        for (let permIdx = 0; permIdx < perms.length; permIdx++) {
          const perm = at(perms, permIdx);
          const isIdentity = permIdx === 0;
          const stepElems = Array.from({ length: n }, (_, i) => p + i);
          const stepCycles = cyclesOf(perm, stepElems);
          const cycleLenOfTask = new Int32Array(p + n).fill(0);
          for (const cyc of stepCycles) for (const t of cyc) cycleLenOfTask[t] = cyc.length;

          // Compositions fixed by perm (constant on each step cycle)
          const fixedComps = allComps.filter((lens) => {
            for (const cyc of stepCycles) {
              const l0 = at(lens, at(cyc, 0) - p);
              for (let k = 1; k < cyc.length; k++) {
                if (at(lens, at(cyc, k) - p) !== l0) return false;
              }
            }
            return true;
          });
          if (fixedComps.length === 0) continue;

          // Precompute fixedKeyCount per fixed composition when keys is partitions or fresh
          const compKeyCounts: bigint[] = fixedComps.map((lens) => {
            if (spec.keys === "fresh") {
              return wantShared === undefined || wantShared === 0 ? 1n : 0n;
            }
            if (spec.keys === "patterns") return 1n; // computed per role sequence
            const offsets = new Array<number>(n);
            let off = 0;
            for (let i = 0; i < n; i++) {
              offsets[i] = off;
              off += at(lens, i);
            }
            const stepPerm = new Array<number>(m);
            const stepTask = new Array<number>(m);
            for (let i = 0; i < n; i++) {
              const targetI = at(perm, p + i) - p;
              for (let r = 0; r < at(lens, i); r++) {
                const s = at(offsets, i) + r;
                stepTask[s] = p + i;
                stepPerm[s] = at(offsets, targetI) + r;
              }
            }
            return countFixedPartitions(m, stepPerm, stepTask, wantShared);
          });

          // Trees fixed by perm
          const fixedTrees = trees.filter((tree) => {
            for (let t = 0; t < p + n; t++) {
              const pt = at(tree.parent, t);
              const mappedPt = pt === -1 ? -1 : at(perm, pt);
              if (tree.parent[at(perm, t)] !== mappedPt) return false;
            }
            return true;
          });

          let permTotal = 0n;
          for (const tree of fixedTrees) {
            // Enumerate fixed needs graphs per sibling group (when perm maps each sibling group to itself)
            const sibGraphs: number[][] = [];
            let allGroupsSelfMapped = true;
            for (const sibs of tree.siblingGroups) {
              const posInSib = new Map<number, number>();
              for (const [idx, t] of sibs.entries()) posInSib.set(t, idx);
              const localPerm: number[] = [];
              for (const t of sibs) {
                const mapped = posInSib.get(at(perm, t));
                if (mapped === undefined) {
                  allGroupsSelfMapped = false;
                  break;
                }
                localPerm.push(mapped);
              }
              if (!allGroupsSelfMapped) break;
              const k = sibs.length;
              const allG = enumerateGraphs(k, spec.needs);
              const fixedG = isIdentity
                ? allG
                : allG.filter((mask) => {
                    for (let i = 0; i < k; i++) {
                      const pi = at(localPerm, i);
                      for (let j = 0; j < k; j++) {
                        const a = (mask >> (i * k + j)) & 1;
                        const b = (mask >> (pi * k + at(localPerm, j))) & 1;
                        if (a !== b) return false;
                      }
                    }
                    return true;
                  });
              sibGraphs.push(fixedG);
            }

            let graphTuples: number[][];
            if (allGroupsSelfMapped) {
              graphTuples = product(sibGraphs);
            } else {
              // General fallback when perm swaps sibling groups (p >= 2)
              graphTuples = product(
                tree.siblingGroups.map((g) => enumerateGraphs(g.length, spec.needs))
              ).filter((gTuple) => {
                const adj: boolean[][] = Array.from({ length: p + n }, () =>
                  new Array<boolean>(p + n).fill(false)
                );
                for (const [gIdx, sibs] of tree.siblingGroups.entries()) {
                  const k = sibs.length;
                  const mask = at(gTuple, gIdx);
                  for (let i = 0; i < k; i++) {
                    const row = at(adj, at(sibs, i));
                    for (let j = 0; j < k; j++) {
                      if ((mask >> (i * k + j)) & 1) row[at(sibs, j)] = true;
                    }
                  }
                }
                for (let u = 0; u < p + n; u++) {
                  const row = at(adj, u);
                  const mappedRow = at(adj, at(perm, u));
                  for (let v = 0; v < p + n; v++) {
                    if (row[v] !== mappedRow[at(perm, v)]) return false;
                  }
                }
                return true;
              });
            }

            for (const gTuple of graphTuples) {
              if (
                wantShape !== undefined &&
                longestChainOfMasks(tree, gTuple) !== wantShape.longestChain
              ) {
                continue;
              }

              const { needsByTask, needed, usedTasks } = graphNeeds(tree, gTuple);
              const topMerges = implicitTopMerges(tree, needed);

              // Count fixed merge subsets
              let mergesFactor = 0n;
              if (spec.merges === "none") {
                mergesFactor =
                  wantShape === undefined || topMerges === wantShape.separateMerges ? 1n : 0n;
              } else {
                const usedCycles = cyclesOf(perm, usedTasks);
                if (wantShape === undefined) {
                  mergesFactor = 1n << BigInt(usedCycles.length);
                } else {
                  const target = wantShape.separateMerges - topMerges;
                  if (target >= 0) {
                    const limit = 1 << usedCycles.length;
                    let cnt = 0n;
                    for (let mm = 0; mm < limit; mm++) {
                      let sum = 0;
                      for (let b = 0; b < usedCycles.length; b++) {
                        if ((mm >> b) & 1) sum += at(usedCycles, b).length;
                      }
                      if (sum === target) cnt++;
                    }
                    mergesFactor = cnt;
                  }
                }
              }
              if (mergesFactor === 0n) continue;

              // Attests orbits for each step-task cycle representative u = C[0] under perm^|C|
              const attOrbitCount = stepCycles.map((cyc) => {
                const u = at(cyc, 0);
                const pPow = permPower(perm, cyc.length);
                return cyclesOf(pPow, at(needsByTask, u)).length;
              });

              for (const [cIdx, lens] of fixedComps.entries()) {
                const keyCount = at(compKeyCounts, cIdx);
                if (keyCount === 0n) continue;

                if (spec.keys !== "patterns") {
                  let prod = 1n;
                  for (const [q, cyc] of stepCycles.entries()) {
                    const lq = at(lens, at(cyc, 0) - p);
                    const { other, attOnly } = rgCache.get(lq) ?? { other: 0n, attOnly: 0n };
                    if (spec.attests === "any") {
                      prod *= other + attOnly * (1n << BigInt(at(attOrbitCount, q)));
                    } else {
                      prod *= other + attOnly;
                    }
                  }
                  permTotal += prod * mergesFactor * keyCount;
                } else {
                  // Keys === "patterns": recurse over one RoleSeqInfo per step-task cycle
                  const cycSeqLists = stepCycles.map(
                    (cyc) => roleSeqCache.get(at(lens, at(cyc, 0) - p)) ?? []
                  );
                  const chosenByCyc: RoleSeqInfo[] = new Array(stepCycles.length);
                  const allowShared0 = wantShared === undefined || wantShared === 0;
                  const allowShared1 = wantShared === undefined || wantShared === 1;

                  const recCyc = (q: number, groupProd: bigint) => {
                    if (q === stepCycles.length) {
                      let fixedImplSingle = 0; // sum of tI over length-1 cycles seen so far
                      let fixedRevSingle = 0;
                      let implPairs = 0;
                      let revPairs = 0;
                      let otherCount = 0;
                      let selfAttImpl = 0;
                      const implCountOfTask = new Int32Array(p + n);
                      const attCountOfTask = new Int32Array(p + n);

                      for (let idx = 0; idx < stepCycles.length; idx++) {
                        const cyc = at(stepCycles, idx);
                        const seq = at(chosenByCyc, idx);
                        let tI = 0;
                        let tR = 0;
                        let tA = 0;
                        let tO = 0;
                        for (const r of seq.roles) {
                          if (r === "Impl") tI++;
                          else if (r === "Review") {
                            tR++;
                            tA++;
                          } else if (r === "Test") tA++;
                          else tO++;
                        }
                        for (const t of cyc) {
                          implCountOfTask[t] = tI;
                          attCountOfTask[t] = tA;
                        }
                        if (cyc.length === 1) {
                          implPairs += fixedImplSingle * tI;
                          revPairs += fixedRevSingle * tR;
                          fixedImplSingle += tI;
                          fixedRevSingle += tR;
                          otherCount += tO;
                          if (tI > 0) selfAttImpl += tA * tI;
                        } else if (cyc.length === 2) {
                          // Swapping the 2 tasks fixes a pair of same-position Impl or Review steps
                          implPairs += tI;
                          revPairs += tR;
                        }
                      }

                      let basePatterns = 0;
                      if (allowShared0) basePatterns += 1 + otherCount + selfAttImpl;
                      if (allowShared1) basePatterns += implPairs + revPairs;

                      // Attests combinations across all attOnly cycles + cross-task 2b patterns
                      let attChoicesProd = 1n;
                      const uInfo: { choices: bigint; sumCross: bigint }[] = [];
                      for (let idx = 0; idx < stepCycles.length; idx++) {
                        const seq = at(chosenByCyc, idx);
                        if (seq.hasImpl || !seq.hasAttest) continue;
                        const cyc = at(stepCycles, idx);
                        const orbits = at(attOrbitCount, idx);
                        const choices = spec.attests === "needs" ? 1n : 1n << BigInt(orbits);
                        attChoicesProd *= choices;

                        if (allowShared1 && cyc.length === 1) {
                          const u = at(cyc, 0);
                          // Only targets j that are ALSO fixed points (length-1 cycles) can be fixed by perm
                          let fixedImplInNeeds = 0;
                          for (const j of at(needsByTask, u)) {
                            if (cycleLenOfTask[j] === 1) fixedImplInNeeds += at(implCountOfTask, j);
                          }
                          if (fixedImplInNeeds > 0) {
                            const crossAll = BigInt(at(attCountOfTask, u) * fixedImplInNeeds);
                            // When attests === "any", each fixed-point j is its own singleton orbit,
                            // so it appears in exactly half of the 2^orbits subsets!
                            const sumCross =
                              spec.attests === "needs"
                                ? crossAll
                                : crossAll * (1n << BigInt(orbits - 1));
                            uInfo.push({ choices, sumCross });
                          }
                        }
                      }

                      let crossSumNum = 0n;
                      for (const info of uInfo) {
                        crossSumNum += (attChoicesProd / info.choices) * info.sumCross;
                      }
                      const totalPatterns = attChoicesProd * BigInt(basePatterns) + crossSumNum;
                      if (totalPatterns > 0n) {
                        permTotal += totalPatterns * groupProd * mergesFactor;
                      }
                      return;
                    }
                    for (const seq of at(cycSeqLists, q)) {
                      chosenByCyc[q] = seq;
                      recCyc(q + 1, groupProd * BigInt(seq.groupMasks.length));
                    }
                  };
                  recCyc(0, 1n);
                }
              }
            }
          }

          if (isIdentity) idCount = permTotal;
          fixSum += permTotal;
        }

        labelledTotal += idCount;
        if (spec.canonical) {
          if (fixSum % groupSize !== 0n) {
            throw new Error(
              `internal Burnside error: fixSum ${fixSum} not divisible by ${groupSize} at p=${p},n=${n},m=${m}`
            );
          }
          canonicalTotal += fixSum / groupSize;
        } else {
          canonicalTotal += idCount;
        }
      }
    }
  }

  return { canonicalCount: canonicalTotal, labelledCount: labelledTotal };
}

// ---------------------------------------------------------------------------
// Shape-aware fast filter helpers (pre-filter before expanding groups/keys)
// ---------------------------------------------------------------------------

/**
 * Longest chain of needs (among same-parent tasks) for a tree and its sibling-group graph masks.
 */
function longestChainOfMasks(tree: TreeShape, graphTuple: number[]): number {
  let best = 0;
  for (let gIdx = 0; gIdx < tree.siblingGroups.length; gIdx++) {
    const k = at(tree.siblingGroups, gIdx).length;
    const mask = at(graphTuple, gIdx);
    // With a cycle, the longest path that visits no task twice, as plans.ts `shape` counts it.
    if (!isDag(k, mask)) {
      const walk = (u: number, visited: number, len: number): number => {
        let m = len;
        for (let v = 0; v < k; v++) {
          if ((mask >> (u * k + v)) & 1 && !((visited >> v) & 1)) {
            const sub = walk(v, visited | (1 << v), len + 1);
            if (sub > m) m = sub;
          }
        }
        return m;
      };
      for (let u = 0; u < k; u++) {
        best = Math.max(best, walk(u, 1 << u, 1));
      }
    } else {
      const dp = new Array<number>(k).fill(0);
      const len = (u: number): number => {
        const known = at(dp, u);
        if (known > 0) return known;
        let m = 0;
        for (let v = 0; v < k; v++) {
          if ((mask >> (u * k + v)) & 1) m = Math.max(m, len(v));
        }
        dp[u] = 1 + m;
        return dp[u];
      };
      for (let u = 0; u < k; u++) best = Math.max(best, len(u));
    }
  }
  return best;
}

function treeDepth(tree: TreeShape): number {
  let maxD = 0;
  for (const parent of tree.parent) {
    let d = 1;
    let cur = parent;
    while (cur !== -1) {
      d++;
      cur = at(tree.parent, cur);
    }
    if (d > maxD) maxD = d;
  }
  return maxD;
}

// ---------------------------------------------------------------------------
// Sibling-group graphs and the tasks of a family's plan
// ---------------------------------------------------------------------------

/** Every tuple of one element of each list, in the order of nested loops, the first list outermost. */
function product(lists: number[][]): number[][] {
  let tuples: number[][] = [[]];
  for (const list of lists) {
    const next: number[][] = [];
    for (const tuple of tuples) for (const x of list) next.push([...tuple, x]);
    tuples = next;
  }
  return tuples;
}

/**
 * The needs of a tree's tasks under one needs mask for each sibling group (`enumerateGraphs`): the
 * needs of each task in task order, the tasks that a sibling needs, and those in task order.
 */
function graphNeeds(
  tree: TreeShape,
  gTuple: number[]
): { needsByTask: number[][]; needed: Set<number>; usedTasks: number[] } {
  const needsByTask: number[][] = Array.from({ length: tree.parent.length }, () => []);
  const needed = new Set<number>();
  for (let gIdx = 0; gIdx < tree.siblingGroups.length; gIdx++) {
    const sibs = at(tree.siblingGroups, gIdx);
    const k = sibs.length;
    const mask = at(gTuple, gIdx);
    for (let i = 0; i < k; i++) {
      for (let j = 0; j < k; j++) {
        if ((mask >> (i * k + j)) & 1) {
          const need = at(sibs, j);
          at(needsByTask, at(sibs, i)).push(need);
          needed.add(need);
        }
      }
    }
  }
  return { needsByTask, needed, usedTasks: [...needed].sort((a, b) => a - b) };
}

/** The top-level tasks that no task needs: each merges by itself, whatever its `merges`. */
function implicitTopMerges(tree: TreeShape, needed: Set<number>): number {
  let count = 0;
  for (let t = 0; t < tree.parent.length; t++) {
    if (tree.parent[t] === -1 && !needed.has(t)) count++;
  }
  return count;
}

/**
 * The merge masks of a family over `usedTasks` (bit b: `usedTasks[b]` merges by itself): every mask
 * under merges=any, only 0 under merges=none, and with a `shape`, only those that give its count of
 * separate merges.
 */
function validMergeMasks(
  spec: FamilySpec,
  tree: TreeShape,
  needed: Set<number>,
  usedTasks: number[]
): number[] {
  const topMerges = implicitTopMerges(tree, needed);
  const limit = spec.merges === "any" ? 1 << usedTasks.length : 1;
  const masks: number[] = [];
  for (let mm = 0; mm < limit; mm++) {
    if (spec.shape !== undefined) {
      let bits = 0;
      for (let b = 0; b < usedTasks.length; b++) if ((mm >> b) & 1) bits++;
      if (bits + topMerges !== spec.shape.separateMerges) continue;
    }
    masks.push(mm);
  }
  return masks;
}

/**
 * The tasks of a family's plan, with no attests: the sub-owners `s0..s<p-1>` (agents 1..p), then
 * the step tasks `t0, t1, ...`, with the parents of `tree`, the needs of `needsByTask` and the
 * merges of `merges`.
 */
function familyTasks(
  p: number,
  tree: TreeShape,
  needsByTask: number[][],
  merges = new Set<number>()
): TaskDef[] {
  return Array.from({ length: tree.parent.length }, (_, t) => ({
    id: t < p ? `s${t}` : `t${t - p}`,
    parent: at(tree.parent, t),
    sub: t < p,
    subAgent: t < p ? t + 1 : -1,
    needs: at(needsByTask, t),
    merges: merges.has(t),
    attests: [],
    hasAttests: false,
    added: false,
  }));
}

/**
 * Sets the attests of a task to `sub`, a subset of its needs. All of its needs is written as no
 * `attests` attribute, so each of the 2^|needs| subsets gives one task.
 */
function setAttests(d: TaskDef, sub: number[]): void {
  const isAll = sub.length === d.needs.length;
  d.attests = isAll ? [] : sub;
  d.hasAttests = !isAll;
}

/**
 * `familyTasks` with no merges and, under attests=any, the attests of each attest-only step task
 * `p + attOnlyIdx[k]` that `attMasks[k]` picks from its needs (bit b: its b-th need).
 */
function templateTasks(
  spec: FamilySpec,
  p: number,
  tree: TreeShape,
  needsByTask: number[][],
  attOnlyIdx: number[],
  attMasks: number[]
): TaskDef[] {
  const tasks = familyTasks(p, tree, needsByTask);
  if (spec.attests === "any") {
    attOnlyIdx.forEach((i, k) => {
      const d = at(tasks, p + i);
      const mask = at(attMasks, k);
      setAttests(
        d,
        d.needs.filter((_, b) => (mask >> b) & 1)
      );
    });
  }
  return tasks;
}

// ---------------------------------------------------------------------------
// Full enumerator (with optional shape filter and canonicalisation)
// ---------------------------------------------------------------------------

/**
 * Enumerate every plan matching `spec` (with optional `shape` filter and `canonical` dedup).
 * Uses structural pre-filtering on `shape` (tasks, parts, depth, steps, longestChain,
 * separateMerges, sharedKeys) so shape-constrained families enumerate quickly without
 * materialising plans that cannot match.
 */
export function enumeratePlans(spec: FamilySpec): { labelledCount: bigint; plans: Plan[] } {
  const roleSeqCache = roleSeqsByLength(spec);

  const seenCanonical = new Set<string>();
  const keyedPlans: { key: string; plan: Plan }[] = [];
  let labelledCount = 0n;

  const emitPlan = (p: Plan) => {
    if (spec.shape !== undefined && !shapeEquals(shape(p), spec.shape)) return;
    labelledCount++;
    if (spec.canonical) {
      const c = canonicalBase(p);
      if (!seenCanonical.has(c.key)) {
        seenCanonical.add(c.key);
        keyedPlans.push({ key: c.key, plan: finalizePlan(p.name, c.tasks, c.steps) });
      }
    } else {
      const b = basePart(p);
      const idPerm = Array.from({ length: b.tasks.length }, (_, i) => i);
      const key = permuteBasePlan(b.tasks, b.steps, idPerm).key;
      keyedPlans.push({ key, plan: p });
    }
  };

  if (spec.shape === undefined || shapeEquals(EMPTY_SHAPE, spec.shape)) emitPlan(emptyPlan("p0"));

  for (let p = 0; p <= spec.subowners; p++) {
    for (let n = 1; n <= spec.tasks; n++) {
      // Shape filter: total tasks = p + n
      if (spec.shape !== undefined && p + n !== spec.shape.tasks) continue;
      const trees = enumerateTrees(p, n, spec.levels);
      if (trees.length === 0) continue;

      const minM = spec.shape !== undefined ? spec.shape.steps : n;
      const maxM = spec.shape !== undefined ? spec.shape.steps : spec.steps;
      if (minM < n || maxM > spec.steps || minM > maxM) continue;

      for (const tree of trees) {
        if (spec.shape !== undefined) {
          const parts = tree.parent.filter((par) => par !== -1).length;
          if (parts !== spec.shape.parts) continue;
          if (treeDepth(tree) !== spec.shape.depth) continue;
        }

        const sibGraphs = tree.siblingGroups.map((g) => enumerateGraphs(g.length, spec.needs));
        for (const gTuple of product(sibGraphs)) {
          if (
            spec.shape !== undefined &&
            longestChainOfMasks(tree, gTuple) !== spec.shape.longestChain
          ) {
            continue;
          }

          const { needsByTask, needed, usedTasks } = graphNeeds(tree, gTuple);
          const mergeMasks = validMergeMasks(spec, tree, needed, usedTasks);
          if (mergeMasks.length === 0) continue;

          for (let m = minM; m <= maxM; m++) {
            const comps = compositions(m, n);
            for (const lens of comps) {
              const seqLists = lens.map((l) => roleSeqCache.get(l) ?? []);
              const chosenSeqs: RoleSeqInfo[] = new Array(n);

              const recRoles = (tIdx: number) => {
                if (tIdx === n) {
                  // Enumerate attests choices for attOnly step tasks
                  const attOnlyIdx: number[] = [];
                  for (let i = 0; i < n; i++) {
                    const seq = at(chosenSeqs, i);
                    if (!seq.hasImpl && seq.hasAttest) attOnlyIdx.push(i);
                  }
                  const attMasks = new Array<number>(attOnlyIdx.length).fill(0);

                  const recAttests = (aPos: number) => {
                    if (aPos === attOnlyIdx.length) {
                      // Every group mask of each step task, then every key assignment and merge mask
                      const chosenGroups = new Array<number>(n).fill(0);
                      const recGroups = (gPos: number) => {
                        if (gPos === n) {
                          // Build steps template (agents filled per key assignment)
                          const baseSteps: StepDef[] = [];
                          for (let i = 0; i < n; i++) {
                            const seq = at(chosenSeqs, i);
                            const positions = groupMaskToPos(seq.roles.length, at(chosenGroups, i));
                            for (const [s, role] of seq.roles.entries()) {
                              baseSteps.push({
                                task: p + i,
                                role,
                                agent: p + 1 + baseSteps.length,
                                pos: at(positions, s),
                                label: roleLabel(role),
                              });
                            }
                          }
                          const tasks = templateTasks(
                            spec,
                            p,
                            tree,
                            needsByTask,
                            attOnlyIdx,
                            attMasks
                          );
                          for (const agents of keyAssignments(tasks, baseSteps, p, spec.keys)) {
                            if (
                              spec.shape !== undefined &&
                              sharedKeys(baseSteps, agents) !== spec.shape.sharedKeys
                            ) {
                              continue;
                            }

                            const stepsWithAgents = baseSteps.map((s, idx) => ({
                              ...s,
                              agent: at(agents, idx),
                            }));

                            for (const mm of mergeMasks) {
                              const mergeSet = new Set<number>();
                              for (let b = 0; b < usedTasks.length; b++) {
                                if ((mm >> b) & 1) mergeSet.add(at(usedTasks, b));
                              }
                              const tasksWithMerges = tasks.map((d, t) => ({
                                ...d,
                                merges: mergeSet.has(t),
                              }));
                              const plan = finalizePlan("p", tasksWithMerges, stepsWithAgents);
                              emitPlan(plan);
                            }
                          }
                          return;
                        }
                        for (const gm of at(chosenSeqs, gPos).groupMasks) {
                          chosenGroups[gPos] = gm;
                          recGroups(gPos + 1);
                        }
                      };
                      recGroups(0);
                      return;
                    }
                    const taskId = p + at(attOnlyIdx, aPos);
                    const choices =
                      spec.attests === "needs" ? 1 : 1 << at(needsByTask, taskId).length;
                    for (let mask = 0; mask < choices; mask++) {
                      attMasks[aPos] = mask;
                      recAttests(aPos + 1);
                    }
                  };
                  recAttests(0);
                  return;
                }
                for (const seq of at(seqLists, tIdx)) {
                  chosenSeqs[tIdx] = seq;
                  recRoles(tIdx + 1);
                }
              };
              recRoles(0);
            }
          }
        }
      }
    }
  }

  // Assign deterministic names in final order
  keyedPlans.sort((a, b) => (a.key < b.key ? -1 : a.key > b.key ? 1 : 0));
  return {
    labelledCount,
    plans: keyedPlans.map((entry, idx) => ({ ...entry.plan, name: `p${idx}` })),
  };
}

// ---------------------------------------------------------------------------
// Uniform sampling from the labelled family
// ---------------------------------------------------------------------------

/** Draws the attests of an attest-only task: each of its needs, in order, with probability 1/2. */
function drawAttests(d: TaskDef, rng: SplitMix64): void {
  setAttests(
    d,
    d.needs.filter(() => rng.nextInt(2) === 1)
  );
}

/** The plan of a family's tasks and steps, with the agents of its steps drawn by its keys. */
function withDrawnAgents(
  spec: FamilySpec,
  p: number,
  tasks: TaskDef[],
  steps: StepDef[],
  rng: SplitMix64
): Plan {
  const m = steps.length;
  const firstFree = p + 1;
  let agents: number[];
  if (spec.keys === "partitions") {
    const rgs = unrankPartition(m, rng.nextBigInt(bell(m)));
    agents = rgs.map((b) => firstFree + b);
  } else if (spec.keys === "fresh") {
    agents = freshAgents(m, firstFree);
  } else {
    const pats = patternAssignments(tasks, steps, p);
    agents = at(pats, rng.nextInt(pats.length));
  }
  return finalizePlan(
    "p",
    tasks,
    steps.map((s, idx) => ({ ...s, agent: at(agents, idx) }))
  );
}

/** Shuffles `xs` in place (Fisher-Yates, from the last element down) and returns it. */
function shuffle<T>(xs: T[], rng: SplitMix64): T[] {
  for (let i = xs.length - 1; i > 0; i--) {
    const j = rng.nextInt(i + 1);
    const tmp = at(xs, i);
    xs[i] = at(xs, j);
    xs[j] = tmp;
  }
  return xs;
}

/** One tree, composition and needs graph of the exact sampler, with its labelled plans' count. */
interface SampleBucket {
  weight: bigint;
  p: number;
  tree: TreeShape;
  lens: number[];
  gTuple: number[];
}

interface ExactSampleTable {
  total: bigint;
  buckets: SampleBucket[];
  /** `roleSeqsByLength` of the spec, for each draw. */
  roleSeqs: Map<number, RoleSeqInfo[]>;
}

/**
 * Exact uniform random sampler for small/medium bounds (e.g. ci_sample: tasks<=3, steps<=5, subowners<=1).
 * Precomputes exact bucket weights (tree, composition, sibling-group graphs) using BigInt,
 * draws each plan uniformly from the exact labelled space, then canonicalises and deduplicates.
 */
function buildExactSampleTable(spec: FamilySpec): ExactSampleTable {
  const rgCache = roleGroupPairsByLength(spec);

  const buckets: SampleBucket[] = [];
  let total = 1n; // empty plan (index 0)

  for (let p = 0; p <= spec.subowners; p++) {
    for (let n = 1; n <= spec.tasks; n++) {
      const trees = enumerateTrees(p, n, spec.levels);
      if (trees.length === 0) continue;
      for (let m = n; m <= spec.steps; m++) {
        const keyFactor = spec.keys === "partitions" ? bell(m) : 1n;
        const comps = compositions(m, n);
        for (const tree of trees) {
          const sibGraphs = tree.siblingGroups.map((g) => enumerateGraphs(g.length, spec.needs));
          for (const gTuple of product(sibGraphs)) {
            const { needsByTask, usedTasks } = graphNeeds(tree, gTuple);
            const mergesFactor = spec.merges === "any" ? 1n << BigInt(usedTasks.length) : 1n;

            for (const lens of comps) {
              let taskProd = 1n;
              for (let i = 0; i < n; i++) {
                const { other, attOnly } = rgCache.get(at(lens, i)) ?? { other: 0n, attOnly: 0n };
                if (spec.attests === "any") {
                  taskProd *= other + attOnly * (1n << BigInt(at(needsByTask, p + i).length));
                } else {
                  taskProd *= other + attOnly;
                }
              }
              const weight = taskProd * mergesFactor * keyFactor;
              if (weight > 0n) {
                buckets.push({ weight, p, tree, lens, gTuple });
                total += weight;
              }
            }
          }
        }
      }
    }
  }
  return { total, buckets, roleSeqs: roleSeqsByLength(spec) };
}

function sampleFromExactTable(spec: FamilySpec, table: ExactSampleTable, rng: SplitMix64): Plan {
  let pick = rng.nextBigInt(table.total);
  if (pick === 0n) return emptyPlan("p");
  pick -= 1n;

  // A linear scan of the buckets for the one that holds the pick
  let bucket = at(table.buckets, 0);
  for (const b of table.buckets) {
    if (pick < b.weight) {
      bucket = b;
      break;
    }
    pick -= b.weight;
  }

  const { p, tree, lens, gTuple } = bucket;
  const n = lens.length;
  const { needsByTask, usedTasks } = graphNeeds(tree, gTuple);

  // Uniformly sample merge bits
  const mergeSet = new Set<number>();
  if (spec.merges === "any") {
    for (const u of usedTasks) {
      if (rng.nextInt(2) === 1) mergeSet.add(u);
    }
  }

  // Uniformly sample (roleSeq, groupMask, attests) for each step task
  const tasks = familyTasks(p, tree, needsByTask, mergeSet);
  const steps: StepDef[] = [];

  for (let i = 0; i < n; i++) {
    const taskId = p + i;
    const seqs = table.roleSeqs.get(at(lens, i)) ?? [];
    const outdeg = at(needsByTask, taskId).length;
    const weights = seqs.map((seq) => {
      const attFactor =
        spec.attests === "any" && !seq.hasImpl && seq.hasAttest ? 1n << BigInt(outdeg) : 1n;
      return BigInt(seq.groupMasks.length) * attFactor;
    });
    const sumW = weights.reduce((a, b) => a + b, 0n);
    let r = rng.nextBigInt(sumW);
    let chosen = at(seqs, 0);
    for (const [idx, seq] of seqs.entries()) {
      const w = at(weights, idx);
      if (r < w) {
        chosen = seq;
        break;
      }
      r -= w;
    }
    const gm = at(chosen.groupMasks, rng.nextInt(chosen.groupMasks.length));
    const positions = groupMaskToPos(chosen.roles.length, gm);
    for (const [s, role] of chosen.roles.entries()) {
      steps.push({
        task: taskId,
        role,
        agent: p + 1 + steps.length,
        pos: at(positions, s),
        label: roleLabel(role),
      });
    }
    if (spec.attests === "any" && !chosen.hasImpl && chosen.hasAttest) {
      drawAttests(at(tasks, taskId), rng);
    }
  }

  return withDrawnAgents(spec, p, tasks, steps, rng);
}

/**
 * Structured random sampler for large bounds such as `sim12` (12 step tasks and 24 steps, plus
 * sub-owners, in up to three levels), where enumerating all trees and sibling graphs is intractable.
 *
 * Guarantees every drawn plan lies inside the bound AND exercises the full depth (for `sim12`,
 * draws 3-level sub-owner hierarchies, DAGs, tr-groups, merges, and key patterns). It draws exactly
 * `tasks` step tasks of at least one step each and `steps` steps, so it refuses fewer steps than tasks.
 */
function sampleLargePlan(spec: FamilySpec, rng: SplitMix64): Plan {
  const alphabet = parseAlphabet(spec.roles);
  const n = spec.tasks;
  const m = spec.steps;
  const maxLevels = spec.levels;
  if (m < n) {
    throw new Error(
      `the sampler of large plans gives each of the --tasks ${n} step tasks a step, so --steps must be at least ${n}, got ${m}`
    );
  }

  // Build a valid sub-owner hierarchy of depth up to maxLevels (reaching maxLevels when subowners >= maxLevels)
  const minSubs = Math.min(spec.subowners, maxLevels);
  const p = spec.subowners === 0 ? 0 : minSubs + rng.nextInt(spec.subowners - minSubs + 1);

  const subParent = new Array<number>(p).fill(-1);
  const subDepth = new Array<number>(p).fill(1);
  if (p > 0) {
    // Ensure a chain of length `min(p, maxLevels)` so 3 levels of parts actually occur in sim12
    const chainLen = Math.min(p, maxLevels);
    for (let s = 1; s < chainLen; s++) {
      subParent[s] = s - 1;
      subDepth[s] = s + 1;
    }
    for (let s = chainLen; s < p; s++) {
      const candidates = [-1];
      for (let j = 0; j < s; j++) {
        if (at(subDepth, j) < maxLevels) candidates.push(j);
      }
      const par = at(candidates, rng.nextInt(candidates.length));
      subParent[s] = par;
      subDepth[s] = par === -1 ? 1 : at(subDepth, par) + 1;
    }
  }

  // Assign each of the `n` step tasks to a parent in {-1, 0..p-1}, guaranteeing every leaf sub-owner
  // gets at least one step task (and every sub-owner gets at least one child).
  const stepParent = new Array<number>(n).fill(-1);
  const hasChild = new Array<boolean>(p).fill(false);
  for (const par of subParent) if (par !== -1) hasChild[par] = true;
  const needStep: number[] = [];
  for (let s = 0; s < p; s++) if (!hasChild[s]) needStep.push(s);

  // Shuffle step task indices to assign required leaf sub-owner children first
  const stepOrder = shuffle(
    Array.from({ length: n }, (_, i) => i),
    rng
  );
  for (let i = 0; i < needStep.length && i < n; i++) {
    stepParent[at(stepOrder, i)] = at(needStep, i);
  }
  for (let i = needStep.length; i < n; i++) {
    const choice = rng.nextInt(p + 1) - 1; // -1..p-1
    stepParent[at(stepOrder, i)] = choice;
  }

  const tree = buildTreeShape(p, [...subParent, ...stepParent]);

  // Random composition of `m` steps into `n` step tasks (each >= 1, sum = m)
  const lens = new Array<number>(n).fill(1);
  let extra = m - n;
  while (extra > 0) {
    const i = rng.nextInt(n);
    lens[i] = at(lens, i) + 1;
    extra--;
  }

  // Random needs DAG (or directed graph) within each sibling group
  const needsByTask: number[][] = Array.from({ length: p + n }, () => []);
  const neededSet = new Set<number>();
  for (const sibs of tree.siblingGroups) {
    const k = sibs.length;
    if (spec.needs === "dag") {
      // Pick a random topological order of sibs; edge only from later -> earlier
      const topo = shuffle([...sibs], rng);
      // Each edge with probability 1 / max(2, min(4, k)): one in two for two tasks, one in four
      // from four tasks up
      const denom = Math.max(2, Math.min(4, k));
      for (let i = 1; i < k; i++) {
        for (let j = 0; j < i; j++) {
          if (rng.nextInt(denom) === 0) {
            const need = at(topo, j);
            at(needsByTask, at(topo, i)).push(need);
            neededSet.add(need);
          }
        }
      }
    } else {
      for (let i = 0; i < k; i++) {
        for (let j = 0; j < k; j++) {
          if (rng.nextInt(3) === 0) {
            const need = at(sibs, j);
            at(needsByTask, at(sibs, i)).push(need);
            neededSet.add(need);
          }
        }
      }
    }
  }

  const mergeSet = new Set<number>();
  if (spec.merges === "any") {
    for (const u of neededSet) {
      if (rng.nextInt(2) === 1) mergeSet.add(u);
    }
  }

  for (const needs of needsByTask) needs.sort((a, b) => a - b);
  const tasks = familyTasks(p, tree, needsByTask, mergeSet);

  const steps: StepDef[] = [];
  for (let i = 0; i < n; i++) {
    const taskId = p + i;
    const len = at(lens, i);
    const roles: Role[] = [];
    for (let s = 0; s < len; s++) roles.push(at(alphabet, rng.nextInt(alphabet.length)));
    const masks = allowedGroupMasks(roles, spec.groups);
    const gm = at(masks, rng.nextInt(masks.length));
    const positions = groupMaskToPos(len, gm);
    for (const [s, role] of roles.entries()) {
      steps.push({
        task: taskId,
        role,
        agent: p + 1 + steps.length,
        pos: at(positions, s),
        label: roleLabel(role),
      });
    }
    const hasImpl = roles.includes("Impl");
    const hasAttest = roles.includes("Test") || roles.includes("Review");
    if (spec.attests === "any" && !hasImpl && hasAttest) drawAttests(at(tasks, taskId), rng);
  }

  return withDrawnAgents(spec, p, tasks, steps, rng);
}

interface ShapeBucket {
  prefixEnd: bigint;
  p: number;
  usedTasks: number[];
  validMergeMasks: number[];
  templateTasks: TaskDef[];
  chosenSeqs: RoleSeqInfo[];
  validKeys: number[][];
}

function buildShapeSampleTable(spec: FamilySpec): { total: bigint; buckets: ShapeBucket[] } {
  const roleSeqCache = roleSeqsByLength(spec);
  const wantShape = spec.shape;
  const buckets: ShapeBucket[] = [];
  let total = 0n;

  const emptyMatches = wantShape === undefined || shapeEquals(EMPTY_SHAPE, wantShape);
  if (emptyMatches) {
    total += 1n;
    buckets.push({
      prefixEnd: total,
      p: 0,
      usedTasks: [],
      validMergeMasks: [0],
      templateTasks: [],
      chosenSeqs: [],
      validKeys: [[]],
    });
  }

  for (let p = 0; p <= spec.subowners; p++) {
    for (let n = 1; n <= spec.tasks; n++) {
      if (wantShape !== undefined && p + n !== wantShape.tasks) continue;
      const trees = enumerateTrees(p, n, spec.levels).filter((tree) => {
        if (wantShape === undefined) return true;
        const parts = tree.parent.filter((par) => par !== -1).length;
        return parts === wantShape.parts && treeDepth(tree) === wantShape.depth;
      });
      if (trees.length === 0) continue;

      const minM = wantShape !== undefined ? wantShape.steps : n;
      const maxM = wantShape !== undefined ? wantShape.steps : spec.steps;
      if (minM < n || maxM > spec.steps || minM > maxM) continue;

      for (const tree of trees) {
        const sibGraphs = tree.siblingGroups.map((g) => enumerateGraphs(g.length, spec.needs));
        for (const gTuple of product(sibGraphs)) {
          if (
            wantShape !== undefined &&
            longestChainOfMasks(tree, gTuple) !== wantShape.longestChain
          ) {
            continue;
          }
          const { needsByTask, needed, usedTasks } = graphNeeds(tree, gTuple);
          const mergeMasks = validMergeMasks(spec, tree, needed, usedTasks);
          if (mergeMasks.length === 0) continue;

          for (let m = minM; m <= maxM; m++) {
            for (const lens of compositions(m, n)) {
              const seqLists = lens.map((l) => roleSeqCache.get(l) ?? []);
              const chosenSeqs: RoleSeqInfo[] = new Array(n);

              const recRoles = (tIdx: number, groupProd: bigint) => {
                if (tIdx === n) {
                  const attOnlyIdx: number[] = [];
                  for (let i = 0; i < n; i++) {
                    const seq = at(chosenSeqs, i);
                    if (!seq.hasImpl && seq.hasAttest) attOnlyIdx.push(i);
                  }
                  const attMasks = new Array<number>(attOnlyIdx.length).fill(0);
                  const baseSteps: StepDef[] = [];
                  for (let i = 0; i < n; i++) {
                    for (const role of at(chosenSeqs, i).roles) {
                      baseSteps.push({
                        task: p + i,
                        role,
                        agent: p + 1 + baseSteps.length,
                        pos: 0,
                        label: roleLabel(role),
                      });
                    }
                  }

                  const recAttests = (aPos: number) => {
                    if (aPos === attOnlyIdx.length) {
                      const tasks = templateTasks(spec, p, tree, needsByTask, attOnlyIdx, attMasks);
                      const allKeys = keyAssignments(tasks, baseSteps, p, spec.keys);
                      const validKeys =
                        wantShape === undefined
                          ? allKeys
                          : allKeys.filter(
                              (agents) => sharedKeys(baseSteps, agents) === wantShape.sharedKeys
                            );
                      if (validKeys.length === 0) return;

                      const weight =
                        BigInt(mergeMasks.length) * groupProd * BigInt(validKeys.length);
                      total += weight;
                      buckets.push({
                        prefixEnd: total,
                        p,
                        usedTasks,
                        validMergeMasks: mergeMasks,
                        templateTasks: tasks,
                        chosenSeqs: [...chosenSeqs],
                        validKeys,
                      });
                      return;
                    }
                    const taskId = p + at(attOnlyIdx, aPos);
                    const choices =
                      spec.attests === "needs" ? 1 : 1 << at(needsByTask, taskId).length;
                    for (let mask = 0; mask < choices; mask++) {
                      attMasks[aPos] = mask;
                      recAttests(aPos + 1);
                    }
                  };
                  recAttests(0);
                  return;
                }
                for (const seq of at(seqLists, tIdx)) {
                  chosenSeqs[tIdx] = seq;
                  recRoles(tIdx + 1, groupProd * BigInt(seq.groupMasks.length));
                }
              };
              recRoles(0, 1n);
            }
          }
        }
      }
    }
  }

  return { total, buckets };
}

function sampleFromShapeTable(
  table: { total: bigint; buckets: ShapeBucket[] },
  rng: SplitMix64
): Plan {
  if (table.total === 0n) throw new Error("cannot sample from an empty family");
  const pick = rng.nextBigInt(table.total);
  // Binary search first bucket with prefixEnd > pick
  let lo = 0;
  let hi = table.buckets.length - 1;
  while (lo < hi) {
    const mid = (lo + hi) >>> 1;
    if (at(table.buckets, mid).prefixEnd > pick) hi = mid;
    else lo = mid + 1;
  }
  const b = at(table.buckets, lo);
  if (b.templateTasks.length === 0) return emptyPlan("p");

  const mm = at(b.validMergeMasks, rng.nextInt(b.validMergeMasks.length));
  const mergeSet = new Set<number>();
  for (let bit = 0; bit < b.usedTasks.length; bit++) {
    if ((mm >> bit) & 1) mergeSet.add(at(b.usedTasks, bit));
  }
  const tasks = b.templateTasks.map((d, t) => ({ ...d, merges: mergeSet.has(t) }));
  const agents = at(b.validKeys, rng.nextInt(b.validKeys.length));
  const steps: StepDef[] = [];
  for (const [i, seq] of b.chosenSeqs.entries()) {
    const gm = at(seq.groupMasks, rng.nextInt(seq.groupMasks.length));
    const positions = groupMaskToPos(seq.roles.length, gm);
    for (const [s, role] of seq.roles.entries()) {
      steps.push({
        task: b.p + i,
        role,
        agent: at(agents, steps.length),
        pos: at(positions, s),
        label: roleLabel(role),
      });
    }
  }
  return finalizePlan("p", tasks, steps);
}

export function samplePlans(spec: FamilySpec): Plan[] {
  if (spec.sample === undefined) throw new Error("samplePlans requires --sample K");
  const k = spec.sample;
  const seed = spec.seed ?? DEFAULT_SEED;
  const rng = new SplitMix64(seed);

  const useShapeTable =
    spec.shape !== undefined ||
    (spec.keys === "patterns" && spec.tasks <= 3 && spec.subowners <= 1 && spec.levels <= 1);
  const useExact =
    !useShapeTable &&
    spec.tasks <= 4 &&
    spec.subowners <= 2 &&
    spec.levels <= 2 &&
    spec.keys !== "patterns";

  const shapeTable = useShapeTable ? buildShapeSampleTable(spec) : undefined;
  const exactTable = useExact ? buildExactSampleTable(spec) : undefined;

  const seen = new Set<string>();
  const plans: Plan[] = [];
  for (let i = 0; i < k; i++) {
    const drawn =
      shapeTable !== undefined
        ? sampleFromShapeTable(shapeTable, rng)
        : exactTable !== undefined
          ? sampleFromExactTable(spec, exactTable, rng)
          : sampleLargePlan(spec, rng);
    if (spec.shape !== undefined && !shapeEquals(shape(drawn), spec.shape)) continue;
    if (spec.canonical) {
      const c = canonicalBase(drawn);
      if (!seen.has(c.key)) {
        seen.add(c.key);
        plans.push(finalizePlan(drawn.name, c.tasks, c.steps));
      }
    } else {
      plans.push(drawn);
    }
  }
  return plans.map((p, idx) => ({ ...p, name: `p${idx}` }));
}

// ---------------------------------------------------------------------------
// High-level count & generate API
// ---------------------------------------------------------------------------

function describeSpec(spec: FamilySpec): string {
  const parts = [
    `tasks<=${spec.tasks}`,
    `steps<=${spec.steps}`,
    `subowners<=${spec.subowners}`,
    ...(spec.levels > 1 ? [`levels<=${spec.levels}`] : []),
    `roles=${spec.roles}`,
    `groups=${spec.groups}`,
    `needs=${spec.needs}`,
    `merges=${spec.merges}`,
    `keys=${spec.keys}`,
    `attests=${spec.attests}`,
  ];
  if (spec.shape !== undefined) parts.push(`shape=${formatShape(spec.shape)}`);
  if (spec.sample !== undefined) {
    parts.push(`sample=${spec.sample} seed=${spec.seed ?? DEFAULT_SEED}`);
  }
  if (spec.canonical) parts.push("canonical");
  return parts.join(", ");
}

/**
 * Count a family: a sampled family by drawing its sample, whose plans it returns too; a family of
 * labelled plans with no shape and no key patterns by `countLabelledExact`; every other family by
 * `countByBurnside`, which counts by Burnside's lemma, without enumerating the plans.
 */
export function countFamily(spec: FamilySpec): {
  familyCount: bigint;
  labelledCount?: bigint;
  plans?: Plan[];
} {
  if (spec.sample !== undefined) {
    const plans = samplePlans(spec);
    return { familyCount: BigInt(plans.length), plans };
  }
  if (!spec.canonical && spec.shape === undefined && spec.keys !== "patterns") {
    const c = countLabelledExact(spec);
    return { familyCount: c, labelledCount: c };
  }
  const { canonicalCount, labelledCount } = countByBurnside(spec);
  return { familyCount: canonicalCount, labelledCount };
}

// ---------------------------------------------------------------------------
// Quint module writer (reusing renderPlanValue from gen/plans.ts)
// ---------------------------------------------------------------------------

/** A shard's place in its family: shard `shard` of `count`, of the family's `familyCount` plans. */
interface ShardPlace {
  shard: number;
  count: number;
  familyCount: number;
}

/** The module of a shard's plans, whose name is unique to the family and to the shard. */
function shardModuleName(familyName: string, { shard, count }: ShardPlace): string {
  return `plans_${familyName}_shard${count}_${shard}`;
}

function renderFamilyModule(
  familyName: string,
  command: string,
  spec: FamilySpec,
  plans: Plan[],
  fullBoundCount?: bigint,
  shard?: ShardPlace
): string {
  const lines = [
    "// Generated by tests/models/plan-workflow/gen/families.ts; do not edit.",
    `// Command: ${command}`,
    `// Family: ${familyName} (${describeSpec(spec)})`,
    ...(shard === undefined
      ? []
      : [
          `// Shard: ${shard.shard} of ${shard.count}: the plans i of the family's ${shard.familyCount.toLocaleString("en-US")} with i mod ${shard.count} = ${shard.shard}, in order, each under its name in the family`,
        ]),
    `// Count: ${plans.length.toLocaleString("en-US")} plans${
      fullBoundCount !== undefined
        ? ` (full bound: ${fullBoundCount.toLocaleString("en-US")} labelled plans)`
        : ""
    }`,
    `module ${shard === undefined ? `plans_${familyName}` : shardModuleName(familyName, shard)} {`,
    `  import plan_form.* from "../plan_form"`,
    "",
  ];
  for (const [i, plan] of plans.entries()) {
    lines.push(`  pure val p${i}: Plan = ${renderPlanValue(plan)}`);
  }
  lines.push("");
  if (plans.length === 0) {
    lines.push("  pure val PLANS: List[Plan] = []");
  } else {
    lines.push("  pure val PLANS: List[Plan] = [");
    const rowSize = 16;
    for (let i = 0; i < plans.length; i += rowSize) {
      const slice = [];
      for (let j = i; j < Math.min(i + rowSize, plans.length); j++) slice.push(`p${j}`);
      const comma = i + rowSize < plans.length ? "," : "";
      lines.push(`    ${slice.join(", ")}${comma}`);
    }
    lines.push("  ]");
  }
  lines.push("}");
  lines.push("");
  return lines.join("\n");
}

// ---------------------------------------------------------------------------
// Shards of a family, which the deeper run writes at run time
// ---------------------------------------------------------------------------

/**
 * The model's texts, each the text of a main module: the approved text alone, which states
 * dispatch://INFRA-3570/spec at version 50. `plan` writes a plan's module under it, and gen/deadends.ts counts
 * under it.
 */
export const TEXTS = ["approved"] as const;
export type ModelText = (typeof TEXTS)[number];

/** The texts of a shard's main modules, one module each: the deeper run checks a shard under these. */
const SHARD_TEXTS = ["approved"] as const satisfies readonly ModelText[];
type ShardText = (typeof SHARD_TEXTS)[number];

/**
 * The R2 `hold` properties of README.md's table. Every shard and per-text module declares these and VERSION_HOLDS
 * below. The generator reads no README; families.test.ts checks this R2 list against its table.
 */
export const SHARD_HOLDS = [
  "attestedDone",
  "lastStepPass",
  "noOwnPass",
  "oneStepPerAgent",
  "startOrder",
  "mergeOrder",
  "doneStays",
  "noLostWork",
  "oneFixPerHead",
  "fixAlone",
  "closeOnlyWhenDone",
  "restartable",
  "completionOnFixtures",
  "onlyAllowedStartsOnFixtures",
  "oneRetroPerMergeOnFixtures",
  "attestedMergeOnFixtures",
  "measureDecreases",
  "returnAccounting",
  "verificationLifecycle",
  "defectNotice",
];

/** Additional R14/R16 transition properties: each has an independent accepted-state monitor and planted fault. */
export const VERSION_HOLDS = ["versionEditable", "versionOwned", "versionReferences"];

/**
 * Root-v44 workflow properties, also exported by no-part families without claiming composition coverage: among them
 * External interruption, which decides something only where a composition holds a person's close.
 */
export const COMPOSITION_HOLDS = [
  "identity",
  "composedWaits",
  "handoverAndClaims",
  "childWaitsAndReadiness",
  "dispositionRetained",
  "externalInterruption",
];

/**
 * The `violate` properties of README.md's table, declared beside SHARD_HOLDS and VERSION_HOLDS by each family-plan
 * module and per-text module (gen/texts.ts). A family check can name any of them.
 * families.test.ts checks this list against the README's R2 table.
 */
export const VIOLATES = [
  "attestedMerge",
  "onlyAllowedStarts",
  "oneRetroPerMerge",
  "completion",
  "noSilentStuck",
];

/**
 * The formerly `violate` properties that each shard declares beside SHARD_HOLDS and VERSION_HOLDS.
 * The approved text provisionally keeps all five until its exhaustive shard runs measure the changed model.
 * Earlier variant runs do not measure the approved text after its rules changed (README.md, "The deep run's parts").
 * The deeper run checks every declared property in one TLC run per shard.
 * This is the kept list; families.test.ts checks the generated module's declared property list.
 */
export const SHARD_KEEPS: Readonly<Record<ShardText, readonly string[]>> = {
  approved: VIOLATES,
};

/** Shard `shard` of `count` of `plans`: the plans i of `plans` with i mod count == shard, in order. */
export function shardPlans(plans: Plan[], count: number, shard: number): Plan[] {
  return plans.filter((_, i) => i % count === shard);
}

/**
 * The imports of a main module bound as the deeper run checks a plan family: `plansImport`, the import of the plans
 * that `plans` names, and `workflow` on `plans` under one text, with one failed report for each step, every other
 * count 0, the scope `chains+uncoded`, no setup and no witness flag. `modelDir` is the model's directory from the
 * module's own: `..` for a module of shards/, `.` for a per-text module (gen/texts.ts).
 */
export function shardMainImports(
  modelDir: string,
  plansImport: string,
  plans: string,
  text: ModelText
): string[] {
  return [
    `  import plan_form.REDUCE_CHAINS_UNCODED from "${modelDir}/plan_form"`,
    `  ${plansImport}`,
    `  import workflow(PLANS = ${plans}, TEXTS = Set("${text}"), SETUPS = List(), DROP = "", FOCUS = Set(),`,
    "    REDUCE = true, REDUCE_OUTSIDE = REDUCE_CHAINS_UNCODED, K = 1, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0,",
    `    STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = false) as wf from "${modelDir}/workflow"`,
  ];
}

/**
 * The main module `<text>_<shard>` of a shard, named as its file so that Quint's default `--main`
 * is right: `workflow` on the shard's plans under one text, bound as the deeper run checks a plan
 * family, with `init`, `step`, each property of SHARD_HOLDS and each of SHARD_KEEPS for the text by its own name.
 */
function renderShardMain(
  familyName: string,
  command: string,
  place: ShardPlace,
  text: ShardText
): string {
  const { shard, count } = place;
  return [
    "// Generated by tests/models/plan-workflow/gen/families.ts; do not edit.",
    `// Command: ${command}`,
    `// Shard: ${shard} of ${count} of the family ${familyName} (plans_${shard}.qnt), under the text "${text}".`,
    "// The main module of one TLC run of the deeper run: each plan of the shard with one failed report",
    "// for each step and no other act of the environment or the owner, under the deeper run's reduction",
    '// (REDUCE, the scope `chains+uncoded`; README.md, "Reductions"), for the `hold` properties and the',
    '// `violate` properties the family keeps in this text (README.md, "Properties" and "Run it"; WITNESS_FLAGS',
    "// false). The deeper run writes it at run time, by the command above: it is not committed",
    "// (tests/models/plan-workflow/.gitignore).",
    `module ${text}_${shard} {`,
    ...shardMainImports(
      "..",
      `import ${shardModuleName(familyName, place)} as shard from "./plans_${shard}"`,
      "shard::PLANS",
      text
    ),
    "",
    "  action init = wf::init",
    "  action step = wf::step",
    "",
    "  // Each `hold` property, by its name: a check names the ones it checks (`--invariants`).",
    ...[...SHARD_HOLDS, ...VERSION_HOLDS, ...COMPOSITION_HOLDS].map(
      (name) => `  val ${name} = wf::${name}`
    ),
    ...(SHARD_KEEPS[text].length === 0
      ? []
      : [
          "  // Each `violate` property that every shard of this text keeps, by its name: the one TLC run checks them too.",
          ...SHARD_KEEPS[text].map((name) => `  val ${name} = wf::${name}`),
        ]),
    "}",
    "",
  ].join("\n");
}

/**
 * The files of shard `shard` of `count` of a family whose plans, in order, are `familyPlans`: the
 * shard's plans in `plans_<shard>.qnt`, for each text of SHARD_TEXTS the main module
 * `<text>_<shard>.qnt`, which imports them, and the same plans as the data module `plans_data_<shard>.tla`.
 */
export function renderShard(
  familyName: string,
  spec: FamilySpec,
  count: number,
  shard: number,
  familyPlans: Plan[],
  command: string
): Map<string, string> {
  const place = { shard, count, familyCount: familyPlans.length };
  const files = new Map([renderShardPlans(familyName, spec, place, familyPlans, command)]);
  for (const text of SHARD_TEXTS) {
    files.set(`${text}_${shard}.qnt`, renderShardMain(familyName, command, place, text));
  }
  const plans = shardPlans(familyPlans, count, shard);
  files.set(
    `plans_data_${shard}.tla`,
    renderPlansData(
      `plans_data_${shard}`,
      [
        "Generated by tests/models/plan-workflow/gen/families.ts; do not edit.",
        `Command: ${command}`,
        `Shard: ${shard} of ${count} of the family ${familyName}: the ${plans.length.toLocaleString("en-US")} plans of plans_${shard}.qnt, in their order, each under its name in the family.`,
        "The deep run's TLC part of the shard binds the constant FAMILY_PLANS of the compiled family_data.qnt to",
        'PlansData (README.md, "The deep run\'s parts"). The deeper run writes it at run time, by the command above.',
      ],
      plans
    )
  );
  return files;
}

/** The file `plans_<shard>.qnt` of the shard `place` of a family whose plans, in order, are `familyPlans`. */
function renderShardPlans(
  familyName: string,
  spec: FamilySpec,
  place: ShardPlace,
  familyPlans: Plan[],
  command: string
): [string, string] {
  const plans = shardPlans(familyPlans, place.count, place.shard);
  return [
    `plans_${place.shard}.qnt`,
    renderFamilyModule(familyName, command, spec, plans, fullBoundCount(spec), place),
  ];
}

/**
 * The plans of a family, in order, for its shard `shard` of `count`, with the shard's count of plans. It refuses a
 * shard of more than MAX_WRITE_PLANS plans by the family's count, before it enumerates the family, once.
 */
function familyPlansForShard(
  familyName: string,
  spec: FamilySpec,
  count: number,
  shard: number
): { familyPlans: Plan[]; size: number } {
  const res = countFamily(spec);
  const k = BigInt(shard);
  const size = k < res.familyCount ? (res.familyCount - 1n - k) / BigInt(count) + 1n : 0n;
  if (size > BigInt(MAX_WRITE_PLANS)) {
    throw new Error(
      `refusing to write shard ${shard} of ${count} of ${familyName}: ${size.toLocaleString("en-US")} plans exceeds limit of ${MAX_WRITE_PLANS.toLocaleString("en-US")}`
    );
  }
  return { familyPlans: res.plans ?? enumeratePlans(spec).plans, size: Number(size) };
}

/**
 * Writes shard `shard` of `count` of a family into `outDir` (`renderShard`), refusing a shard of
 * more than MAX_WRITE_PLANS plans as `familyPlansForShard` does.
 */
export async function writeShard(
  familyName: string,
  spec: FamilySpec,
  count: number,
  shard: number,
  outDir: string,
  command: string
): Promise<{ paths: string[]; plans: number }> {
  const { familyPlans, size } = familyPlansForShard(familyName, spec, count, shard);
  const files = await writeFiles(
    outDir,
    renderShard(familyName, spec, count, shard, familyPlans, command)
  );
  return { paths: files.map((f) => join(outDir, f)), plans: size };
}

// ---------------------------------------------------------------------------
// One plan of a family alone, for a control or an investigation at the family's deep-run bounds
// ---------------------------------------------------------------------------

/**
 * The shape of a plan that `plan` checks against its committed shape: the plan's value in Quint but its name, so
 * every field of the plan that the model reads. For each task, its parent, its sub-owner (`sub`, `subAgent`), its
 * needs, `merges`, its attests (`attests`, `hasAttests`) and whether it is an added part; for each step, its task,
 * its role, its agent and its place (`pos`). Not the plan's `Shape` (`shape` of gen/plans.ts), which counts.
 */
export interface PlanShape {
  tasks: Omit<TaskDef, "id">[];
  steps: Omit<StepDef, "label">[];
}

/** The shape of plan `p` (PlanShape). */
export function planShape(p: Plan): PlanShape {
  return {
    tasks: p.tasks.map(({ parent, sub, subAgent, needs, merges, attests, hasAttests, added }) => ({
      parent,
      sub,
      subAgent,
      needs,
      merges,
      attests,
      hasAttests,
      added,
    })),
    steps: p.steps.map(({ task, role, agent, pos }) => ({ task, role, agent, pos })),
  };
}

/** A committed shape of a plan, as read from JSON, and the file it is read from. */
export interface CommittedShape {
  shape: unknown;
  file: string;
}

/** Whether `x` is a JSON object (not an array): the one guard of gen/ for a value read from JSON. */
function isRecord(x: unknown): x is Record<string, unknown> {
  return typeof x === "object" && x !== null && !Array.isArray(x);
}

/**
 * The committed shape of plan `planId` of the family `familyName` in `file`, a JSON object of each family's plans by
 * their ids. It refuses a plan that the file holds no shape of, naming the ones it holds.
 */
export async function committedShape(
  file: string,
  familyName: string,
  planId: string
): Promise<CommittedShape> {
  let shapes: unknown;
  try {
    shapes = JSON.parse(await readFile(file, "utf8"));
  } catch (e) {
    throw new Error(`cannot read the committed shapes in ${file}: ${(e as Error).message}`);
  }
  const family = isRecord(shapes) ? shapes[familyName] : undefined;
  const shape = isRecord(family) ? family[planId] : undefined;
  if (shape === undefined) {
    const held = isRecord(family) ? Object.keys(family) : [];
    throw new Error(
      `no committed shape of plan ${planId} of ${familyName} in ${file}, which holds ${held.length === 0 ? "none" : held.join(", ")} of ${familyName}`
    );
  }
  return { shape, file };
}

/** The first place, as `tasks[1].needs`, where two values read from JSON differ, with each one's value there. */
function firstShapeDifference(
  committed: unknown,
  generated: unknown,
  place = ""
): { place: string; committed: unknown; generated: unknown } | undefined {
  if (Array.isArray(committed) && Array.isArray(generated)) {
    for (let i = 0; i < Math.max(committed.length, generated.length); i++) {
      const d = firstShapeDifference(committed[i], generated[i], `${place}[${i}]`);
      if (d !== undefined) return d;
    }
    return undefined;
  }
  if (isRecord(committed) && isRecord(generated)) {
    for (const key of new Set([...Object.keys(generated), ...Object.keys(committed)])) {
      const d = firstShapeDifference(
        committed[key],
        generated[key],
        place ? `${place}.${key}` : key
      );
      if (d !== undefined) return d;
    }
    return undefined;
  }
  return committed === generated ? undefined : { place, committed, generated };
}

/**
 * The guard of `plan`: it throws, naming the plan and both shapes, where plan `planId` of the family `familyName`,
 * `plan` as the generator writes it, differs from its committed shape. A plan's id is its place in the generator's
 * output, so a change to the generator can give the id of a measured plan to another plan.
 */
function checkPlanShape(
  familyName: string,
  planId: string,
  plan: Plan,
  committed: CommittedShape
): void {
  const generated = planShape(plan);
  const d = firstShapeDifference(committed.shape, generated);
  if (d === undefined) return;
  const value = (x: unknown) => (x === undefined ? "nothing" : JSON.stringify(x));
  throw new Error(
    `plan ${planId} of ${familyName} differs from its committed shape in ${committed.file}: ` +
      `at ${d.place || "the top"}, the committed shape has ${value(d.committed)} and the generator's plan ` +
      `${value(d.generated)}, so the id names another plan than the one the shape was written from\n` +
      `  committed: ${JSON.stringify(committed.shape)}\n  generator: ${JSON.stringify(generated)}`
  );
}

/** The place of plan `planId`, `p<n>`, in its family's plans: n, refusing an id of another form. */
function planIndex(planId: string): number {
  if (!/^p(0|[1-9]\d*)$/.test(planId)) {
    throw new Error(`the plan id must be p<n>, the plan's place in the family, got "${planId}"`);
  }
  return Number(planId.slice(1));
}

/** Whether `text` is one of TEXTS. */
function isModelText(text: string): text is ModelText {
  return (TEXTS as readonly string[]).includes(text);
}

/**
 * The main module `<planId>_<text>` of plan `planId` of a family alone, named as its file so that Quint's default
 * `--main` is right: `workflow` on that plan, `p<local>` of its shard's plans, under one text, bound as a shard's
 * main module is, with `init`, `step`, and each property of SHARD_HOLDS and of VIOLATES by its own name.
 */
function renderPlanMain(
  familyName: string,
  command: string,
  place: ShardPlace,
  planId: string,
  local: number,
  text: ModelText
): string {
  const { shard, count } = place;
  return [
    "// Generated by tests/models/plan-workflow/gen/families.ts; do not edit.",
    `// Command: ${command}`,
    `// Plan ${planId} of the family ${familyName} alone (p${local} of shard ${shard} of ${count}, plans_${shard}.qnt), under the text "${text}".`,
    "// A main module for a control or an investigation of this one plan at the deeper run's bounds: the plan with",
    "// one failed report for each step and no other act of the environment or the owner, under the deeper run's",
    '// reduction (REDUCE, the scope `chains+uncoded`; README.md, "Reductions"), bound as a shard\'s main module is',
    "// (WITNESS_FLAGS false). The command checked the plan against its committed shape before it wrote this",
    "// module. CI does not write it: the deeper run checks the family through `shards`. It is not committed",
    "// (tests/models/plan-workflow/.gitignore).",
    `module ${planId}_${text} {`,
    ...shardMainImports(
      "..",
      `import ${shardModuleName(familyName, place)} as shard from "./plans_${shard}"`,
      `[shard::p${local}]`,
      text
    ),
    "",
    "  action init = wf::init",
    "  action step = wf::step",
    "",
    "  // Each `hold` property and each `violate` property, by its name: a check names the ones it checks.",
    ...[...SHARD_HOLDS, ...VERSION_HOLDS, ...COMPOSITION_HOLDS, ...VIOLATES].map(
      (name) => `  val ${name} = wf::${name}`
    ),
    "}",
    "",
  ].join("\n");
}

/**
 * The files of plan `planId` of a family whose plans, in order, are `familyPlans`, alone under `text`: the plans of
 * its shard of `count` in `plans_<shard>.qnt`, as `renderShard` writes them, and the main module
 * `<planId>_<text>.qnt`, which imports the plan from them. It throws where the plan differs from its committed
 * shape (`checkPlanShape`), and where the family has no plan `planId`.
 */
export function renderFamilyPlan(
  familyName: string,
  spec: FamilySpec,
  count: number,
  familyPlans: Plan[],
  planId: string,
  text: ModelText,
  committed: CommittedShape,
  command: string
): Map<string, string> {
  const index = planIndex(planId);
  const plan = familyPlans[index];
  if (plan === undefined) {
    throw new Error(
      `no plan ${planId} in ${familyName}, whose ${familyPlans.length.toLocaleString("en-US")} plans are p0 to p${familyPlans.length - 1}`
    );
  }
  checkPlanShape(familyName, planId, plan, committed);
  const place = { shard: index % count, count, familyCount: familyPlans.length };
  const local = Math.floor(index / count);
  return new Map([
    renderShardPlans(familyName, spec, place, familyPlans, command),
    [`${planId}_${text}.qnt`, renderPlanMain(familyName, command, place, planId, local, text)],
  ]);
}

/**
 * Writes plan `planId` of a family alone under `text` into `outDir` (`renderFamilyPlan`), only once the plan is the
 * plan of its committed shape in `shapesFile`. It refuses a plan with no committed shape before it enumerates the
 * family, and the plan's shard of `count` where `familyPlansForShard` refuses it.
 */
export async function writeFamilyPlan(
  familyName: string,
  spec: FamilySpec,
  count: number,
  planId: string,
  text: ModelText,
  outDir: string,
  command: string,
  shapesFile = SHAPES_FILE
): Promise<{ paths: string[]; shard: number }> {
  const committed = await committedShape(shapesFile, familyName, planId);
  const shard = planIndex(planId) % count;
  const { familyPlans } = familyPlansForShard(familyName, spec, count, shard);
  const files = await writeFiles(
    outDir,
    renderFamilyPlan(familyName, spec, count, familyPlans, planId, text, committed, command)
  );
  return { paths: files.map((f) => join(outDir, f)), shard };
}

// ---------------------------------------------------------------------------
// One corpus plan alone as data, for the deep run's TLC parts at the family's bounds
// ---------------------------------------------------------------------------

/**
 * The file `plans_data_<plan>.tla` of the corpus plan `plan` alone, each `-` of its name made `_`: the value its
 * Quint module corpus/<name>.qnt holds, as the data module that the deep run's TLC part of the plan binds the
 * constant FAMILY_PLANS of the compiled family_data.qnt to. family_data.qnt binds `workflow` as the corpus plan's own
 * main module corpus_<plan>_approved.qnt does (gen/texts.ts), so that part checks what a compile of that module
 * checks.
 */
export function renderCorpusData(plan: Plan, command: string): [string, string] {
  const module = `plans_data_${plan.name.replaceAll("-", "_")}`;
  return [
    `${module}.tla`,
    renderPlansData(
      module,
      [
        "Generated by tests/models/plan-workflow/gen/families.ts; do not edit.",
        `Command: ${command}`,
        `The corpus plan ${plan.name} alone, the value of corpus/${plan.name}.qnt. The deep run's TLC part of the plan`,
        'binds the constant FAMILY_PLANS of the compiled family_data.qnt to PlansData (README.md, "The deep run\'s parts").',
        "The deeper run writes it at run time, by the command above.",
      ],
      [plan]
    ),
  ];
}

/**
 * Writes the corpus plan `name` alone as data into `outDir` (`renderCorpusData`), reading it from `<corpusDir>/<name>.md`
 * as gen/plans.ts reads it, and refusing a name that is no plan file of `corpusDir`.
 */
export async function writeCorpusData(
  name: string,
  outDir: string,
  command: string,
  corpusDir = CORPUS_DIR
): Promise<string> {
  const known = await corpusPlanNames(corpusDir);
  if (!known.includes(name)) {
    throw new Error(`no corpus plan "${name}" in ${corpusDir} (known: ${known.join(", ")})`);
  }
  const [file, data] = renderCorpusData(
    planOf(name, await readFile(join(corpusDir, `${name}.md`), "utf8")),
    command
  );
  await writeFiles(outDir, new Map([[file, data]]));
  return join(outDir, file);
}

// ---------------------------------------------------------------------------
// The fault and the setup of one TLC run on the compile of deep.qnt
// ---------------------------------------------------------------------------

/**
 * The file `probe_data.tla`: the TLA+ data module `probe_data` that holds `ProbeDrop == "<drop>"` and
 * `ProbeFocus == {"<name>", ...}`, the values that one TLC run on the compile of deep.qnt binds its constants DROP
 * and FOCUS to (quint-check.sh tlc-data, with the bindings DROP=ProbeDrop and FOCUS=ProbeFocus). The setups part's
 * whole hold binds "" and {}; a hold of a group binds "" and the names of its setups and plans, the corpus plan by
 * its Plan.name INFRA-1232-normal; a refusal probe names a refusal fault or a probe of workflow.qnt
 * (`refusalFaults`, `refusalProbes`) and the set of the one setup it checks. It refuses a drop that is not
 * lower-case letters, digits and `-`, and a focus name that is empty or not letters, digits and `-`, so that each
 * value is a TLA+ string with no escape.
 */
export function renderProbeData(
  drop: string,
  focus: readonly string[],
  command: string
): [string, string] {
  if (!/^[a-z0-9-]*$/.test(drop)) {
    throw new Error(
      `the drop must be lower-case letters, digits and - alone, got ${JSON.stringify(drop)}`
    );
  }
  for (const name of focus) {
    if (!/^[A-Za-z0-9-]+$/.test(name)) {
      throw new Error(
        `a focus name must be nonempty letters, digits and - alone, got ${JSON.stringify(name)}`
      );
    }
  }
  return [
    "probe_data.tla",
    [
      "---- MODULE probe_data ----",
      "\\* Generated by tests/models/plan-workflow/gen/families.ts; do not edit.",
      `\\* Command: ${command}`,
      "\\* The fault and the setups of one TLC run on the compile of deep.qnt, which binds its constants DROP and FOCUS",
      '\\* to ProbeDrop and ProbeFocus: "" and {} for the setups part\'s whole hold. The deeper run writes it at run',
      "\\* time, by the command above.",
      "",
      `ProbeDrop == "${drop}"`,
      "",
      `ProbeFocus == {${focus.map((name) => `"${name}"`).join(", ")}}`,
      "====",
      "",
    ].join("\n"),
  ];
}

/** Writes `probe_data.tla` (`renderProbeData`) into `outDir`, which it makes, and returns its path. */
export async function writeProbeData(
  drop: string,
  focus: readonly string[],
  outDir: string,
  command: string
): Promise<string> {
  const [file, data] = renderProbeData(drop, focus, command);
  await writeFiles(outDir, new Map([[file, data]]));
  return join(outDir, file);
}

// ---------------------------------------------------------------------------
// CLI flag parsing and subcommands
// ---------------------------------------------------------------------------

/** The spec of the named family `name`, refusing a name that names none. */
function namedFamily(name: string): FamilySpec {
  const families: Readonly<Record<string, FamilySpec | undefined>> = FAMILIES;
  const named = families[name];
  if (!Object.hasOwn(families, name) || named === undefined) {
    throw new Error(`unknown family "${name}" (known: ${Object.keys(FAMILIES).join(", ")})`);
  }
  return { ...named };
}

/** A command line of `families.ts`: the command, the family and its spec, and where it writes. */
type ParsedArgs =
  | { command: "count" | "write"; familyName: string; spec: FamilySpec; outDir: string }
  | {
      command: "shards";
      familyName: string;
      spec: FamilySpec;
      count: number;
      shard: number;
      outDir: string;
    }
  | {
      command: "plan";
      familyName: string;
      spec: FamilySpec;
      count: number;
      planId: string;
      text: ModelText;
      outDir: string;
      shapesFile: string;
    };

/** Reads a CLI integer. Counts cannot be negative. The sampler also accepts negative seeds. */
function parseInteger(flag: string, text: string, nonNegative = true): number {
  const value = Number(text);
  if (text.trim() === "" || !Number.isInteger(value) || (nonNegative && value < 0)) {
    throw new Error(
      `${flag} must be ${nonNegative ? "a non-negative integer" : "an integer"}, got "${text}"`
    );
  }
  return value;
}

/** The count of shards of a `shards` or `plan` command line, refusing one that is not an integer of at least 1. */
function parseShardCount(countArg: string): number {
  const count = Number(countArg);
  if (!/^\d+$/.test(countArg) || !Number.isInteger(count) || count < 1) {
    throw new Error(`the count of shards must be an integer of at least 1, got "${countArg}"`);
  }
  return count;
}

/**
 * The value of each option `--<name> <value>` of `flags` that `defaults` names, the last where one is given twice,
 * and the value of `defaults` for each one not given. It refuses any other word and an option with no value after it.
 */
function parseOptions<T extends Record<string, string>>(flags: string[], defaults: T): T {
  const values: Record<string, string> = { ...defaults };
  for (let i = 0; i < flags.length; i++) {
    const flag = at(flags, i);
    const name = flag.slice("--".length);
    if (!flag.startsWith("--") || !Object.hasOwn(defaults, name)) {
      throw new Error(`unknown option "${flag}"`);
    }
    if (i + 1 >= flags.length) throw new Error(`missing value for ${flag}`);
    values[name] = at(flags, ++i);
  }
  return values as T;
}

/**
 * The arguments of `shards <family> <count> <shard> [--out <dir>]`. It refuses an unknown family, a
 * count of shards that is not an integer of at least 1, and a shard that is not an integer in
 * 0..count-1.
 */
function parseShardArgs(args: string[]): ParsedArgs {
  const [familyName, countArg, shardArg, ...flags] = args;
  if (familyName === undefined || countArg === undefined || shardArg === undefined) {
    throw new Error("usage: families.ts shards <family> <count> <shard> [--out <dir>]");
  }
  const spec = namedFamily(familyName);
  const count = parseShardCount(countArg);
  const shard = Number(shardArg);
  if (!/^\d+$/.test(shardArg) || shard >= count) {
    throw new Error(`the shard must be an integer in 0..${count - 1}, got "${shardArg}"`);
  }
  const { out: outDir } = parseOptions(flags, { out: SHARDS_DIR });
  return { command: "shards", familyName, spec, count, shard, outDir };
}

/**
 * The arguments of `plan <family> <count> <plan id> <text> [--out <dir>] [--shapes <file>]`. It refuses an unknown
 * family, a count of shards that is not an integer of at least 1, a plan id that is not `p<n>` and a text that is
 * none of TEXTS; `writeFamilyPlan` refuses a plan id that has no committed shape.
 */
function parsePlanArgs(args: string[]): ParsedArgs {
  const [familyName, countArg, planId, text, ...flags] = args;
  if (
    familyName === undefined ||
    countArg === undefined ||
    planId === undefined ||
    text === undefined
  ) {
    throw new Error(
      "usage: families.ts plan <family> <count> <plan id> <text> [--out <dir>] [--shapes <file>]"
    );
  }
  const spec = namedFamily(familyName);
  const count = parseShardCount(countArg);
  planIndex(planId);
  if (!isModelText(text)) {
    throw new Error(`unknown text "${text}" (known: ${TEXTS.join(", ")})`);
  }
  const { out: outDir, shapes: shapesFile } = parseOptions(flags, {
    out: SHARDS_DIR,
    shapes: SHAPES_FILE,
  });
  return { command: "plan", familyName, spec, count, planId, text, outDir, shapesFile };
}

/**
 * The arguments of `corpus <plan> [--out <dir>]`, which name no family, so that `parseArgs` takes no such command
 * line. It refuses a command line with no plan; `writeCorpusData` refuses a plan that is no corpus plan.
 */
export function parseCorpusArgs(args: string[]): { planName: string; outDir: string } {
  const [command, planName, ...flags] = args;
  if (command !== "corpus" || planName === undefined || planName.startsWith("--")) {
    throw new Error("usage: families.ts corpus <plan> [--out <dir>]");
  }
  const { out: outDir } = parseOptions(flags, { out: SHARDS_DIR });
  return { planName, outDir };
}

/**
 * The arguments of `probe <drop> [<focus name>...] --out <dir>`, which name no family, so that `parseArgs` takes no
 * such command line. The drop may be empty, and a command line with no focus name gives the empty FOCUS set, which
 * selects every setup. It refuses a command line with no drop or no `--out`; `renderProbeData` refuses a drop or a
 * focus name that it cannot write as a TLA+ string.
 */
export function parseProbeArgs(args: string[]): { drop: string; focus: string[]; outDir: string } {
  const usage = "usage: families.ts probe <drop> [<focus name>...] --out <dir>";
  const [command, drop, ...rest] = args;
  if (command !== "probe" || drop === undefined || drop.startsWith("--")) throw new Error(usage);
  const flagsAt = rest.findIndex((arg) => arg.startsWith("--"));
  const focus = flagsAt === -1 ? rest : rest.slice(0, flagsAt);
  const { out: outDir } = parseOptions(flagsAt === -1 ? [] : rest.slice(flagsAt), { out: "" });
  if (outDir === "") throw new Error(usage);
  return { drop, focus, outDir };
}

export function parseArgs(args: string[]): ParsedArgs {
  const [command, first, ...rest] = args;
  if (command === "shards") return parseShardArgs(args.slice(1));
  if (command === "plan") return parsePlanArgs(args.slice(1));
  if (command !== "count" && command !== "write") {
    throw new Error(
      "usage: families.ts count|write <family> [options...] | shards <family> <count> <shard> [--out <dir>] | " +
        "plan <family> <count> <plan id> <text> [--out <dir>] [--shapes <file>] | corpus <plan> [--out <dir>] | " +
        "probe <drop> [<focus name>...] --out <dir>"
    );
  }
  let familyName: string;
  let spec: FamilySpec;
  let flagArgs: string[];
  if (first !== undefined && !first.startsWith("--")) {
    familyName = first;
    spec = namedFamily(first);
    flagArgs = rest;
  } else {
    familyName = "custom";
    spec = { ...FAMILIES.ci_small, canonical: false };
    flagArgs = first === undefined ? [] : [first, ...rest];
  }

  let outDir = PLANS_DIR;
  for (let i = 0; i < flagArgs.length; i++) {
    const flag = flagArgs[i];
    const nextVal = () => {
      if (i + 1 >= flagArgs.length) throw new Error(`missing value for ${flag}`);
      return at(flagArgs, ++i);
    };
    if (flag === "--tasks") spec.tasks = parseInteger(flag, nextVal());
    else if (flag === "--steps") spec.steps = parseInteger(flag, nextVal());
    else if (flag === "--subowners") spec.subowners = parseInteger(flag, nextVal());
    else if (flag === "--levels") spec.levels = parseInteger(flag, nextVal());
    else if (flag === "--roles") spec.roles = nextVal();
    else if (flag === "--groups") {
      const v = nextVal();
      if (v !== "any" && v !== "tr") throw new Error(`--groups must be any|tr, got "${v}"`);
      spec.groups = v;
    } else if (flag === "--needs") {
      const v = nextVal();
      if (v !== "any" && v !== "dag") throw new Error(`--needs must be any|dag, got "${v}"`);
      spec.needs = v;
    } else if (flag === "--merges") {
      const v = nextVal();
      if (v !== "any" && v !== "none") throw new Error(`--merges must be any|none, got "${v}"`);
      spec.merges = v;
    } else if (flag === "--keys") {
      const v = nextVal();
      if (v !== "partitions" && v !== "fresh" && v !== "patterns") {
        throw new Error(`--keys must be partitions|fresh|patterns, got "${v}"`);
      }
      spec.keys = v;
    } else if (flag === "--attests") {
      const v = nextVal();
      if (v !== "any" && v !== "needs") throw new Error(`--attests must be any|needs, got "${v}"`);
      spec.attests = v;
    } else if (flag === "--canonical") spec.canonical = true;
    else if (flag === "--no-canonical") spec.canonical = false;
    else if (flag === "--shape") spec.shape = parseShape(nextVal());
    else if (flag === "--no-shape") delete spec.shape;
    else if (flag === "--sample") spec.sample = parseInteger(flag, nextVal());
    else if (flag === "--seed") spec.seed = parseInteger(flag, nextVal(), false);
    else if (flag === "--out") outDir = nextVal();
    else throw new Error(`unknown option "${flag}"`);
  }
  parseAlphabet(spec.roles);

  return { command, familyName, spec, outDir };
}

/**
 * The `Command:` line of a file written by `families.ts <args>`: every argument as given, an empty one as `""`, so
 * that the line runs the same command again.
 */
export function writeCommand(args: string[]): string {
  return [
    "bun tests/models/plan-workflow/gen/families.ts",
    ...args.map((a) => (a === "" ? '""' : a)),
  ].join(" ");
}

export async function writeFamily(
  familyName: string,
  spec: FamilySpec,
  outDir: string,
  command: string
): Promise<{ path: string; count: number; fullBoundCount: bigint | undefined }> {
  const res = countFamily(spec);
  if (res.familyCount > BigInt(MAX_WRITE_PLANS)) {
    throw new Error(
      `refusing to write ${familyName}: ${res.familyCount.toLocaleString("en-US")} plans exceeds limit of ${MAX_WRITE_PLANS.toLocaleString("en-US")}`
    );
  }
  const plans = res.plans ?? enumeratePlans(spec).plans;
  const fullCount = fullBoundCount(spec);
  const file = `${familyName}.qnt`;
  await writeFiles(
    outDir,
    new Map([[file, renderFamilyModule(familyName, command, spec, plans, fullCount)]])
  );
  return { path: join(outDir, file), count: plans.length, fullBoundCount: fullCount };
}

async function main(args: string[]) {
  if (args[0] === "corpus") {
    const { planName, outDir } = parseCorpusArgs(args);
    const path = await writeCorpusData(planName, outDir, writeCommand(args));
    console.log(`wrote the corpus plan ${planName} as data to ${path}`);
    return;
  }
  if (args[0] === "probe") {
    const { drop, focus, outDir } = parseProbeArgs(args);
    const path = await writeProbeData(drop, focus, outDir, writeCommand(args));
    console.log(
      `wrote deep.qnt's DROP "${drop}" and FOCUS {${focus.join(", ")}} as data to ${path}`
    );
    return;
  }
  const parsed = parseArgs(args);
  if (parsed.command === "shards") {
    const { familyName, spec, count, shard, outDir } = parsed;
    const written = await writeShard(familyName, spec, count, shard, outDir, writeCommand(args));
    console.log(
      `wrote shard ${shard} of ${count} of ${familyName}, ${written.plans.toLocaleString("en-US")} plans, to ${written.paths.join(", ")}`
    );
    return;
  }
  if (parsed.command === "plan") {
    const { familyName, spec, count, planId, text, outDir, shapesFile } = parsed;
    const written = await writeFamilyPlan(
      familyName,
      spec,
      count,
      planId,
      text,
      outDir,
      writeCommand(args),
      shapesFile
    );
    console.log(
      `wrote plan ${planId} of ${familyName} under the text "${text}", with shard ${written.shard} of ${count}, to ${written.paths.join(", ")}`
    );
    return;
  }
  const { command, familyName, spec, outDir } = parsed;

  if (command === "count") {
    const res = countFamily(spec);
    console.log(`family ${familyName}: ${describeSpec(spec)}`);
    if (res.labelledCount !== undefined && res.labelledCount !== res.familyCount) {
      console.log(
        `  count: ${res.familyCount.toLocaleString("en-US")} plans (${res.labelledCount.toLocaleString("en-US")} labelled)`
      );
    } else {
      console.log(`  count: ${res.familyCount.toLocaleString("en-US")} plans`);
    }
    const fullSpec = fullBoundSpec(spec);
    const fullCount = fullBoundCount(spec);
    if (fullCount !== undefined) {
      console.log(
        `  full bound (${describeSpec(fullSpec)}): ${fullCount.toLocaleString("en-US")} labelled plans`
      );
    } else {
      console.log(
        `  full bound (${describeSpec(fullSpec)}): (beyond arithmetic enumeration of trees/graphs)`
      );
    }
    return;
  }

  const written = await writeFamily(familyName, spec, outDir, writeCommand(args));
  console.log(
    `wrote ${written.count.toLocaleString("en-US")} plans to ${written.path}` +
      (written.fullBoundCount !== undefined
        ? ` (full bound: ${written.fullBoundCount.toLocaleString("en-US")} labelled plans)`
        : "")
  );
}

if (import.meta.main) await main(process.argv.slice(2));
