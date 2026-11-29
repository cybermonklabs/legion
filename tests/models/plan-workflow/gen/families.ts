/**
 * Bounded families of plans for the plan-workflow Quint model (dispatch://INFRA-6542/spec#b-r-properties,
 * #b-r-coverage).
 *
 *   bun tests/models/plan-workflow/gen/families.ts count <family> [flags...]
 *     prints the count of plans in the family and in the full bound it lies in.
 *   bun tests/models/plan-workflow/gen/families.ts write <family> [flags...] [--out <dir>]
 *     writes plans/<family>.qnt (module `plans_<family>`, `pure val PLANS: List[Plan]`), refusing
 *     any family whose count exceeds 2,000 plans.
 *
 * Named families: ci_small, ci_struct, ci_sample, ci_shape_1232, ci_shape_1232_sample, sim12.
 * Custom specs may also be counted or written with flags directly (pass `--` or a family name
 * followed by overrides).
 */
import { mkdir, writeFile } from "node:fs/promises";
import { join } from "node:path";
import {
  type Plan,
  type Role,
  renderPlanValue,
  type Shape,
  type StepDef,
  shape,
  type TaskDef,
  withAddedParts,
} from "./plans";

export const PLANS_DIR = join(import.meta.dir, "..", "plans");

export const MAX_WRITE_PLANS = 2_000;

export type GroupsMode = "any" | "tr";
export type NeedsMode = "any" | "dag";
export type MergesMode = "any" | "none";
export type KeysMode = "partitions" | "fresh" | "patterns";
export type AttestsMode = "any" | "needs";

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

export interface NamedFamily {
  name: string;
  summary: string;
  spec: FamilySpec;
}

export const FAMILIES: Record<string, NamedFamily> = {
  ci_small: {
    name: "ci_small",
    summary:
      "first model's bound: tasks<=2, steps<=3, flat, all graphs/groups/merges/partitions/attests, canonical",
    spec: {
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
  },
  ci_struct: {
    name: "ci_struct",
    summary:
      "CI bound structured: tasks<=3, steps<=5, subowners<=1, tr groups, DAGs, key patterns, attests=needs, canonical",
    spec: {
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
  },
  ci_sample: {
    name: "ci_sample",
    summary:
      "uniform sample (300, seed 6542) from full CI bound tasks<=3, steps<=5, subowners<=1, canonicalised",
    spec: {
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
      seed: 6542,
    },
  },
  ci_shape_1232: {
    name: "ci_shape_1232",
    summary:
      "every canonical plan of INFRA-1232 normal shape (3,0,1,5,0,1,2) with tr groups, DAGs, key patterns, attests=needs",
    spec: {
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
    },
  },
  ci_shape_1232_sample: {
    name: "ci_shape_1232_sample",
    summary:
      "uniform sample (40, seed 6542) from INFRA-1232 normal shape (3,0,1,5,0,1,2) with tr groups, DAGs, key patterns, attests=needs, canonicalised",
    spec: {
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
      sample: 40,
      seed: 6542,
    },
  },
  sim12: {
    name: "sim12",
    summary:
      "simulator depth: up to 12 step tasks, 24 steps, 3 levels of sub-owners, tr groups, DAGs, key patterns, attests=needs, sample 200 seed 6542",
    spec: {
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
      sample: 200,
      seed: 6542,
    },
  },
};

export function parseRoleChar(ch: string): Role {
  if (ch === "I") return "Impl";
  if (ch === "T") return "Test";
  if (ch === "R") return "Review";
  if (ch === "O" || ch === "A") return "Other";
  throw new Error(`unknown role character "${ch}" (expected I, T, R, O, or A)`);
}

export function roleLabel(role: Role): string {
  if (role === "Impl") return "implementer";
  if (role === "Test") return "tester";
  if (role === "Review") return "reviewer";
  return "other";
}

export function parseAlphabet(roles: string): Role[] {
  const seen = new Set<string>();
  const out: Role[] = [];
  for (const ch of roles) {
    if (seen.has(ch)) throw new Error(`duplicate role character "${ch}" in --roles ${roles}`);
    seen.add(ch);
    out.push(parseRoleChar(ch));
  }
  if (out.length === 0) throw new Error("--roles cannot be empty");
  return out;
}

export function parseShape(text: string): Shape {
  const parts = text.split(",").map((s) => Number(s.trim()));
  if (parts.length !== 7 || parts.some((n) => !Number.isInteger(n) || n < 0)) {
    throw new Error(`--shape must be 7 non-negative integers T,P,D,S,K,G,C; got "${text}"`);
  }
  const [tasks, p, depth, steps, sharedKeys, separateMerges, longestChain] = parts;
  return { tasks, parts: p, depth, steps, sharedKeys, separateMerges, longestChain };
}

export function formatShape(s: Shape): string {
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

export class SplitMix64 {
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

export function bell(n: number): bigint {
  while (bellCache.length <= n) {
    const k = bellCache.length - 1;
    // Compute Bell numbers via Bell triangle on demand, or Stirling sum.
    let s = 0n;
    for (let j = 0; j <= k + 1; j++) s += stirling2(k + 1, j);
    bellCache.push(s);
  }
  return bellCache[n];
}

export function stirling2(n: number, k: number): bigint {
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

/**
 * Count restricted growth string (RGS) suffixes for ranking/unranking unrestricted set partitions
 * of `m` elements (`Bell(m)` total): `rgs[0] = 0`, and `rgs[i] in [0, maxPrefix + 1]`.
 */
const rgsSuffixCache = new Map<string, bigint>();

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

export function unrankPartition(m: number, idx: bigint): number[] {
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

export function allPartitions(m: number): number[][] {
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
export function compositions(m: number, n: number): number[][] {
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
 * flat top-level tasks, matching the first model's counter (`count_plans.py`) identically. Under
 * task renaming, sub-owners map only to sub-owners and step tasks only to step tasks, so the
 * symmetry group acting on this labelled space is `S_p x S_n`.
 */

export interface TreeShape {
  /** Number of sub-owner tasks (indices 0 .. numSubs - 1). */
  numSubs: number;
  /** Number of step tasks (indices numSubs .. numSubs + numStepTasks - 1). */
  numStepTasks: number;
  /** parent[t] for t in 0 .. numSubs + numStepTasks - 1 (-1 for top-level). */
  parent: number[];
  /** Sibling groups: list of task index arrays, one for top-level (-1) and one for each sub-owner 0..numSubs-1. */
  siblingGroups: number[][];
}

export function buildTreeShape(numSubs: number, parent: number[]): TreeShape {
  const numStepTasks = parent.length - numSubs;
  const groupsMap = new Map<number, number[]>();
  groupsMap.set(-1, []);
  for (let s = 0; s < numSubs; s++) groupsMap.set(s, []);
  for (let t = 0; t < parent.length; t++) {
    const arr = groupsMap.get(parent[t]);
    if (arr === undefined) throw new Error(`invalid parent ${parent[t]} for task ${t}`);
    arr.push(t);
  }
  const siblingGroups: number[][] = [];
  const top = groupsMap.get(-1) ?? [];
  if (top.length > 0) siblingGroups.push(top);
  for (let s = 0; s < numSubs; s++) {
    siblingGroups.push(groupsMap.get(s) ?? []);
  }
  return { numSubs, numStepTasks, parent, siblingGroups };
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
export function enumerateTrees(
  numSubs: number,
  numStepTasks: number,
  maxLevels: number
): TreeShape[] {
  if (numSubs === 0) {
    return [buildTreeShape(0, new Array(numStepTasks).fill(-1))];
  }
  if (numStepTasks === 0) return [];
  const out: TreeShape[] = [];
  const subParent = new Array<number>(numSubs).fill(-1);
  const subDepth = new Array<number>(numSubs).fill(1);

  function assignSubParents(s: number) {
    if (s === numSubs) {
      // Now assign parents for each step task in 0..numStepTasks-1
      const stepParent = new Array<number>(numStepTasks).fill(-1);
      const hasChild = new Array<boolean>(numSubs).fill(false);
      for (let i = 0; i < numSubs; i++) {
        if (subParent[i] !== -1) hasChild[subParent[i]] = true;
      }
      // Count how many sub-owners still need at least one step task
      let missing = 0;
      for (let i = 0; i < numSubs; i++) if (!hasChild[i]) missing++;
      if (missing > numStepTasks) return;

      const childCount = new Array<number>(numSubs).fill(0);
      for (let i = 0; i < numSubs; i++) if (subParent[i] !== -1) childCount[subParent[i]]++;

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
          childCount[p]++;
          assignSteps(k + 1, remMissing - (wasEmpty ? 1 : 0));
          childCount[p]--;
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
        if (subDepth[j] < maxLevels) {
          subParent[s] = j;
          subDepth[s] = subDepth[j] + 1;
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

/**
 * Returns adjacency bitmask representation of all directed graphs (or DAGs) on k vertices.
 * Bit `i * k + j` is 1 iff vertex `i` needs vertex `j`.
 */
const dagCache = new Map<string, number[]>();

export function isDag(k: number, mask: number): boolean {
  // Kahn's algorithm
  const indeg = new Array<number>(k).fill(0);
  for (let i = 0; i < k; i++) {
    for (let j = 0; j < k; j++) {
      if ((mask >> (i * k + j)) & 1) {
        if (i === j) return false;
        indeg[i]++; // edge j -> i (i needs j, so j must come before i)
      }
    }
  }
  const queue: number[] = [];
  for (let i = 0; i < k; i++) if (indeg[i] === 0) queue.push(i);
  let visited = 0;
  while (visited < queue.length) {
    const u = queue[visited++];
    for (let v = 0; v < k; v++) {
      if ((mask >> (v * k + u)) & 1) {
        indeg[v]--;
        if (indeg[v] === 0) queue.push(v);
      }
    }
  }
  return visited === k;
}

export function enumerateGraphs(k: number, mode: NeedsMode): number[] {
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

export interface RoleSeqInfo {
  roles: Role[];
  hasImpl: boolean;
  hasAttest: boolean;
  /** Number of valid group join patterns for this role sequence under the groups mode. */
  groupCount: number;
  /** Bitmasks of joins: bit i (0 <= i < len-1) = 1 iff step i+1 joins step i. */
  groupMasks: number[];
}

/**
 * Allowed join bitmasks for a sequence of roles.
 * - `any`: every bit i in 0..len-2 may be 0 or 1.
 * - `tr`: a join group of size >= 2 must start with Test or Review, and every following
 *   step in that joined group must be Test, Review, or Other.
 *   Equivalently: bit i (joining step i+1 to step i's group) can be 1 iff:
 *   - step i+1 is in {Test, Review, Other}, AND
 *   - the start of step i's group is in {Test, Review}.
 */
export function allowedGroupMasks(roles: Role[], mode: GroupsMode): number[] {
  const len = roles.length;
  if (len <= 1) return [0];
  if (mode === "any") {
    const n = 1 << (len - 1);
    const out: number[] = [];
    for (let m = 0; m < n; m++) out.push(m);
    return out;
  }
  const isTR = (r: Role) => r === "Test" || r === "Review";
  const isTRO = (r: Role) => r === "Test" || r === "Review" || r === "Other";
  const out: number[] = [];
  function rec(i: number, mask: number, groupStart: Role) {
    if (i === len) {
      out.push(mask);
      return;
    }
    // Option 0: start new group at step i
    rec(i + 1, mask, roles[i]);
    // Option 1: join step i to current group (only if groupStart is T/R and roles[i] is T/R/O)
    if (isTR(groupStart) && isTRO(roles[i])) {
      rec(i + 1, mask | (1 << (i - 1)), groupStart);
    }
  }
  rec(1, 0, roles[0]);
  return out;
}

export function groupMaskToPos(len: number, mask: number): number[] {
  const pos: number[] = [0];
  for (let i = 1; i < len; i++) {
    pos.push(((mask >> (i - 1)) & 1) === 1 ? pos[i - 1] : pos[i - 1] + 1);
  }
  return pos;
}

export function enumerateRoleSeqs(
  len: number,
  alphabet: Role[],
  groupsMode: GroupsMode
): RoleSeqInfo[] {
  const out: RoleSeqInfo[] = [];
  const cur: Role[] = [];
  function rec(i: number) {
    if (i === len) {
      const roles = [...cur];
      const hasImpl = roles.includes("Impl");
      const hasAttest = roles.includes("Test") || roles.includes("Review");
      const groupMasks = allowedGroupMasks(roles, groupsMode);
      out.push({ roles, hasImpl, hasAttest, groupCount: groupMasks.length, groupMasks });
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
export function countTaskRoleGroupPairs(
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
  let dp = new Array<bigint>(8).fill(0n);
  // First step (starts a new group)
  dp[(0 << 2) | (1 << 1) | 0] += nI;
  dp[(1 << 2) | (0 << 1) | 1] += nTR;
  dp[(0 << 2) | (0 << 1) | 0] += nO;
  for (let step = 1; step < len; step++) {
    const next = new Array<bigint>(8).fill(0n);
    for (let st = 0; st < 8; st++) {
      const c = dp[st];
      if (c === 0n) continue;
      const gTR = (st >> 2) & 1;
      const hasI = (st >> 1) & 1;
      const hasA = st & 1;
      // Start new group with I, T/R, or O
      next[(0 << 2) | (1 << 1) | hasA] += c * nI;
      next[(1 << 2) | (hasI << 1) | 1] += c * nTR;
      next[(0 << 2) | (hasI << 1) | hasA] += c * nO;
      // Join current group (allowed only when gTR === 1, with T/R or O; keeps gTR = 1)
      if (gTR === 1) {
        next[(1 << 2) | (hasI << 1) | 1] += c * nTR;
        next[(1 << 2) | (hasI << 1) | hasA] += c * nO;
      }
    }
    dp = next;
  }
  let other = 0n;
  let attOnly = 0n;
  for (let st = 0; st < 8; st++) {
    const hasI = (st >> 1) & 1;
    const hasA = st & 1;
    if (hasI === 0 && hasA === 1) attOnly += dp[st];
    else other += dp[st];
  }
  return { other, attOnly };
}

// ---------------------------------------------------------------------------
// Agent key assignment (partitions | fresh | patterns)
// ---------------------------------------------------------------------------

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
 * For `patterns`:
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
export function stepOwnerAgent(tasks: TaskDef[], taskIdx: number): number {
  const parent = tasks[taskIdx].parent;
  return parent === -1 ? 0 : tasks[parent].subAgent;
}

function implTaskInBase(steps: StepDef[], taskIdx: number): boolean {
  return steps.some((s) => s.task === taskIdx && s.role === "Impl");
}

function targetsInBase(tasks: TaskDef[], steps: StepDef[], s: StepDef): number[] {
  if (s.role !== "Test" && s.role !== "Review") return [];
  if (implTaskInBase(steps, s.task)) return [s.task];
  const d = tasks[s.task];
  const src = d.hasAttests ? d.attests : d.needs;
  return src.filter((j) => implTaskInBase(steps, j) || tasks[j].sub);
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
    if (i === hi) out[i] = out[lo];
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
  for (let i = 0; i < m; i++) {
    if (steps[i].role !== "Impl") continue;
    for (let j = i + 1; j < m; j++) {
      if (steps[j].role === "Impl" && steps[j].task !== steps[i].task) {
        add(assignPairShared(m, i, j, firstFree));
      }
    }
  }

  // 2b. An attesting step keyed to an Impl step of a task it attests
  for (let i = 0; i < m; i++) {
    const s = steps[i];
    if (s.role !== "Test" && s.role !== "Review") continue;
    const targs = targetsInBase(tasks, steps, s);
    if (targs.length === 0) continue;
    const targSet = new Set(targs);
    for (let j = 0; j < m; j++) {
      if (steps[j].role === "Impl" && targSet.has(steps[j].task)) {
        add(assignPairShared(m, i, j, firstFree));
      }
    }
  }

  // 2c. A Review key shared by two Review steps of two tasks
  for (let i = 0; i < m; i++) {
    if (steps[i].role !== "Review") continue;
    for (let j = i + 1; j < m; j++) {
      if (steps[j].role === "Review" && steps[j].task !== steps[i].task) {
        add(assignPairShared(m, i, j, firstFree));
      }
    }
  }

  // 2d. An Other step keyed `owner`
  for (let i = 0; i < m; i++) {
    if (steps[i].role === "Other") {
      add(assignOwner(m, i, stepOwnerAgent(tasks, steps[i].task), firstFree));
    }
  }

  return out;
}

export function keyAssignments(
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
  const maxAgent = Math.max(
    0,
    ...copiedTasks.map((d) => d.subAgent),
    ...copiedSteps.map((s) => s.agent)
  );
  return withAddedParts(
    { name, tasks: copiedTasks, steps: copiedSteps, addedFor: [] },
    maxAgent + 1
  );
}

export function emptyPlan(name = "p0"): Plan {
  return { name, tasks: [], steps: [], addedFor: [] };
}

/**
 * Strip R24 added parts so canonicalisation operates on the base plan (and re-applies added parts
 * deterministically afterwards).
 */
function basePart(p: Plan): { tasks: TaskDef[]; steps: StepDef[] } {
  const keepIdx: number[] = [];
  const oldToNew = new Map<number, number>();
  for (let i = 0; i < p.tasks.length; i++) {
    if (!p.tasks[i].added) {
      oldToNew.set(i, keepIdx.length);
      keepIdx.push(i);
    }
  }
  const tasks: TaskDef[] = keepIdx.map((old) => {
    const d = p.tasks[old];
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
  for (let old = 0; old < n; old++) inv[perm[old]] = old;

  // Map old sub-owner agent id -> new sub-owner agent id
  const oldSubAgentToNew = new Map<number, number>();
  let nextSub = 1;
  const newTasks: TaskDef[] = new Array(n);
  for (let nw = 0; nw < n; nw++) {
    const old = inv[nw];
    const d = tasks[old];
    const newSubAgent = d.sub ? nextSub++ : -1;
    if (d.sub) oldSubAgentToNew.set(d.subAgent, newSubAgent);
    newTasks[nw] = {
      id: `t${nw}`,
      parent: d.parent === -1 ? -1 : perm[d.parent],
      sub: d.sub,
      subAgent: newSubAgent,
      needs: d.needs.map((j) => perm[j]).sort((a, b) => a - b),
      merges: d.merges,
      attests: d.attests.map((j) => perm[j]).sort((a, b) => a - b),
      hasAttests: d.hasAttests,
      added: false,
    };
  }

  // Group steps by old task index (preserving order within each task)
  const stepsByOldTask: StepDef[][] = Array.from({ length: n }, () => []);
  for (const s of steps) stepsByOldTask[s.task].push(s);

  const nonOwnerMap = new Map<number, number>();
  let nextAgent = nextSub;
  const newSteps: StepDef[] = [];
  for (let nw = 0; nw < n; nw++) {
    const old = inv[nw];
    for (const s of stepsByOldTask[old]) {
      let agent: number;
      if (s.agent === 0) {
        agent = 0;
      } else {
        const subMapped = oldSubAgentToNew.get(s.agent);
        if (subMapped !== undefined) {
          agent = subMapped;
        } else {
          const hit = nonOwnerMap.get(s.agent);
          if (hit !== undefined) {
            agent = hit;
          } else {
            agent = nextAgent++;
            nonOwnerMap.set(s.agent, agent);
          }
        }
      }
      newSteps.push({
        task: nw,
        role: s.role,
        agent,
        pos: s.pos,
        label: s.label || roleLabel(s.role),
      });
    }
  }

  // Encode compactly as a comparable string (fixed-width ints so lexicographic = numeric)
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
 * Canonicalise a plan under renaming of tasks (least encoding).
 * For small task counts (n <= 8), explores all valid task permutations (pruned by task
 * invariants: `sub`, step count, role/pos sequence, in/out degrees, depth).
 * For larger plans (e.g. sim12 with up to 18 tasks), uses refinement by structural signature
 * and searches permutations within each equivalence class (bounded by backtracking if classes
 * are large, which is exact on every tree with small symmetry classes).
 */
export function canonicalise(p: Plan): { plan: Plan; key: string } {
  const { tasks, steps } = basePart(p);
  const n = tasks.length;
  if (n === 0) {
    return { plan: emptyPlan(p.name), key: "0||" };
  }

  // Group steps per task to compute permutation-invariant task signatures
  const stepsByTask: StepDef[][] = Array.from({ length: n }, () => []);
  for (const s of steps) stepsByTask[s.task].push(s);

  const depthOf = (t: number): number => {
    let d = 0;
    let cur = tasks[t].parent;
    const seen = new Set<number>([t]);
    while (cur !== -1 && !seen.has(cur)) {
      seen.add(cur);
      d++;
      cur = tasks[cur].parent;
    }
    return d;
  };

  // For n <= 7 (n! <= 5040), check every permutation directly for guaranteed exact least encoding.
  // For n > 7 (sim12), refine tasks by isomorphism-invariant signature (Weisfeiler-Leman) and
  // search permutations within small equivalence buckets.
  if (n <= 7) {
    let bestKey: string | undefined;
    let bestTasks: TaskDef[] = tasks;
    let bestSteps: StepDef[] = steps;

    // Generate all permutations of 0..n-1 via Heap's algorithm
    const perm = Array.from({ length: n }, (_, i) => i);
    const tryPerm = () => {
      const res = permuteBasePlan(tasks, steps, perm);
      if (bestKey === undefined || res.key < bestKey) {
        bestKey = res.key;
        bestTasks = res.tasks;
        bestSteps = res.steps;
      }
    };
    tryPerm();
    const c = new Array<number>(n).fill(0);
    let i = 0;
    while (i < n) {
      if (c[i] < i) {
        const swapIdx = i % 2 === 0 ? 0 : c[i];
        const tmp = perm[swapIdx];
        perm[swapIdx] = perm[i];
        perm[i] = tmp;
        tryPerm();
        c[i]++;
        i = 0;
      } else {
        c[i] = 0;
        i++;
      }
    }
    return { plan: finalizePlan(p.name, bestTasks, bestSteps), key: bestKey ?? "" };
  }

  // Weisfeiler-Leman colour refinement for n > 7 (sim12)
  const indeg = new Array<number>(n).fill(0);
  const childCount = new Array<number>(n).fill(0);
  for (let t = 0; t < n; t++) {
    for (const j of tasks[t].needs) indeg[j]++;
    if (tasks[t].parent !== -1) childCount[tasks[t].parent]++;
  }
  let color = tasks.map((d, t) => {
    const seq = stepsByTask[t].map((s) => `${ROLE_CODE[s.role]}:${s.pos}`).join(",");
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
  for (let t = 0; t < n; t++) {
    const g = groups.get(color[t]) ?? [];
    g.push(t);
    groups.set(color[t], g);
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
        for (let pos = 0; pos < n; pos++) perm[order[pos]] = pos;
        const res = permuteBasePlan(tasks, steps, perm);
        if (bestKey === undefined || res.key < bestKey) {
          bestKey = res.key;
          bestTasks = res.tasks;
          bestSteps = res.steps;
        }
        return;
      }
      const b = buckets[bIdx];
      const used = new Array<boolean>(b.length).fill(false);
      const recElem = (k: number) => {
        if (k === b.length) {
          recBucket(bIdx + 1);
          return;
        }
        for (let i = 0; i < b.length; i++) {
          if (used[i]) continue;
          used[i] = true;
          order.push(b[i]);
          recElem(k + 1);
          order.pop();
          used[i] = false;
        }
      };
      recElem(0);
    };
    recBucket(0);
    return { plan: finalizePlan(p.name, bestTasks, bestSteps), key: bestKey ?? "" };
  }
  // Fallback for large symmetry buckets: use refined order directly
  const order = buckets.flat();
  const perm = new Array<number>(n);
  for (let pos = 0; pos < n; pos++) perm[order[pos]] = pos;
  const res = permuteBasePlan(tasks, steps, perm);
  return { plan: finalizePlan(p.name, res.tasks, res.steps), key: res.key };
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
 * Matches `count_plans.py` exactly when `subowners = 0` and options are all `any`/`partitions`:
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
  const alphabet = parseAlphabet(spec.roles);
  // Precompute (other, attOnly) for each possible task length 1..spec.steps
  const rgCache = new Map<number, { other: bigint; attOnly: bigint }>();
  for (let l = 1; l <= spec.steps; l++) {
    rgCache.set(l, countTaskRoleGroupPairs(l, alphabet, spec.groups));
  }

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
              const sibs = tree.siblingGroups[gIdx];
              const k = sibs.length;
              const graphs = sibGraphs[gIdx];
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
                  const taskId = sibs[i];
                  if (taskId < p) {
                    // Sub-owner task: no steps, no roles, no attests choice
                    continue;
                  }
                  const len = lens[taskId - p];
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
// ---------------------------------------------------------------------------
// Exact arithmetic / Burnside counter (labelled and canonical, with optional shape)
// ---------------------------------------------------------------------------

function allPermutations(k: number): number[][] {
  if (k === 0) return [[]];
  const out: number[][] = [];
  const a = Array.from({ length: k }, (_, i) => i);
  const c = new Array<number>(k).fill(0);
  out.push([...a]);
  let i = 0;
  while (i < k) {
    if (c[i] < i) {
      const s = i % 2 === 0 ? 0 : c[i];
      const tmp = a[s];
      a[s] = a[i];
      a[i] = tmp;
      out.push([...a]);
      c[i]++;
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
      cur = perm[cur];
    }
    cycles.push(cyc);
  }
  return cycles;
}

function permPower(perm: number[], exp: number): number[] {
  const n = perm.length;
  let cur = Array.from({ length: n }, (_, i) => i);
  for (let e = 0; e < exp; e++) {
    cur = cur.map((x) => perm[x]);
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
      const b = rgs[s];
      const target = rgs[stepPerm[s]];
      const prev = blockMap[b];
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
        const b = rgs[s];
        if (b > maxB) maxB = b;
        blockTaskMask[b] |= 1 << stepTask[s];
      }
      let shared = 0;
      for (let b = 0; b <= maxB; b++) {
        const mask = blockTaskMask[b];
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
  const alphabet = parseAlphabet(spec.roles);
  const rgCache = new Map<number, { other: bigint; attOnly: bigint }>();
  const roleSeqCache = new Map<number, RoleSeqInfo[]>();
  for (let l = 1; l <= spec.steps; l++) {
    rgCache.set(l, countTaskRoleGroupPairs(l, alphabet, spec.groups));
    if (spec.keys === "patterns") {
      roleSeqCache.set(l, enumerateRoleSeqs(l, alphabet, spec.groups));
    }
  }
  const wantShape = spec.shape;
  const wantShared = wantShape?.sharedKeys;

  const emptyMatches =
    wantShape === undefined ||
    shapeEquals(
      {
        tasks: 0,
        parts: 0,
        depth: 0,
        steps: 0,
        sharedKeys: 0,
        separateMerges: 0,
        longestChain: 0,
      },
      wantShape
    );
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
          const perm = perms[permIdx];
          const isIdentity = permIdx === 0;
          const stepElems = Array.from({ length: n }, (_, i) => p + i);
          const stepCycles = cyclesOf(perm, stepElems);
          const cycleOfTask = new Int32Array(p + n).fill(-1);
          const cycleLenOfTask = new Int32Array(p + n).fill(0);
          for (let q = 0; q < stepCycles.length; q++) {
            for (const t of stepCycles[q]) {
              cycleOfTask[t] = q;
              cycleLenOfTask[t] = stepCycles[q].length;
            }
          }

          // Compositions fixed by perm (constant on each step cycle)
          const fixedComps = allComps.filter((lens) => {
            for (const cyc of stepCycles) {
              const l0 = lens[cyc[0] - p];
              for (let k = 1; k < cyc.length; k++) {
                if (lens[cyc[k] - p] !== l0) return false;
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
              off += lens[i];
            }
            const stepPerm = new Array<number>(m);
            const stepTask = new Array<number>(m);
            for (let i = 0; i < n; i++) {
              const targetI = perm[p + i] - p;
              for (let r = 0; r < lens[i]; r++) {
                const s = offsets[i] + r;
                stepTask[s] = p + i;
                stepPerm[s] = offsets[targetI] + r;
              }
            }
            return countFixedPartitions(m, stepPerm, stepTask, wantShared);
          });

          // Trees fixed by perm
          const fixedTrees = trees.filter((tree) => {
            for (let t = 0; t < p + n; t++) {
              const pt = tree.parent[t];
              const mappedPt = pt === -1 ? -1 : perm[pt];
              if (tree.parent[perm[t]] !== mappedPt) return false;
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
              for (let idx = 0; idx < sibs.length; idx++) posInSib.set(sibs[idx], idx);
              const localPerm: number[] = [];
              for (const t of sibs) {
                const mapped = posInSib.get(perm[t]);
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
                      for (let j = 0; j < k; j++) {
                        const a = (mask >> (i * k + j)) & 1;
                        const b = (mask >> (localPerm[i] * k + localPerm[j])) & 1;
                        if (a !== b) return false;
                      }
                    }
                    return true;
                  });
              sibGraphs.push(fixedG);
            }

            let graphTuples: number[][] = [[]];
            if (allGroupsSelfMapped) {
              for (const gs of sibGraphs) {
                const next: number[][] = [];
                for (const tup of graphTuples) for (const g of gs) next.push([...tup, g]);
                graphTuples = next;
              }
            } else {
              // General fallback when perm swaps sibling groups (p >= 2)
              const rawSibGraphs = tree.siblingGroups.map((g) =>
                enumerateGraphs(g.length, spec.needs)
              );
              for (const gs of rawSibGraphs) {
                const next: number[][] = [];
                for (const tup of graphTuples) for (const g of gs) next.push([...tup, g]);
                graphTuples = next;
              }
              graphTuples = graphTuples.filter((gTuple) => {
                const adj: boolean[][] = Array.from({ length: p + n }, () =>
                  new Array<boolean>(p + n).fill(false)
                );
                for (let gIdx = 0; gIdx < tree.siblingGroups.length; gIdx++) {
                  const sibs = tree.siblingGroups[gIdx];
                  const k = sibs.length;
                  const mask = gTuple[gIdx];
                  for (let i = 0; i < k; i++) {
                    for (let j = 0; j < k; j++) {
                      if ((mask >> (i * k + j)) & 1) adj[sibs[i]][sibs[j]] = true;
                    }
                  }
                }
                for (let u = 0; u < p + n; u++) {
                  for (let v = 0; v < p + n; v++) {
                    if (adj[u][v] !== adj[perm[u]][perm[v]]) return false;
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

              const needsByTask: number[][] = Array.from({ length: p + n }, () => []);
              const neededSet = new Set<number>();
              for (let gIdx = 0; gIdx < tree.siblingGroups.length; gIdx++) {
                const sibs = tree.siblingGroups[gIdx];
                const k = sibs.length;
                const mask = gTuple[gIdx];
                for (let i = 0; i < k; i++) {
                  for (let j = 0; j < k; j++) {
                    if ((mask >> (i * k + j)) & 1) {
                      needsByTask[sibs[i]].push(sibs[j]);
                      neededSet.add(sibs[j]);
                    }
                  }
                }
              }
              const usedTasks = [...neededSet].sort((a, b) => a - b);
              let implicitTopMerges = 0;
              for (let t = 0; t < p + n; t++) {
                if (tree.parent[t] === -1 && !neededSet.has(t)) implicitTopMerges++;
              }

              // Count fixed merge subsets
              let mergesFactor = 0n;
              if (spec.merges === "none") {
                mergesFactor =
                  wantShape === undefined || implicitTopMerges === wantShape.separateMerges
                    ? 1n
                    : 0n;
              } else {
                const usedCycles = cyclesOf(perm, usedTasks);
                if (wantShape === undefined) {
                  mergesFactor = 1n << BigInt(usedCycles.length);
                } else {
                  const target = wantShape.separateMerges - implicitTopMerges;
                  if (target >= 0) {
                    const limit = 1 << usedCycles.length;
                    let cnt = 0n;
                    for (let mm = 0; mm < limit; mm++) {
                      let sum = 0;
                      for (let b = 0; b < usedCycles.length; b++) {
                        if ((mm >> b) & 1) sum += usedCycles[b].length;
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
                const u = cyc[0];
                const pPow = permPower(perm, cyc.length);
                return cyclesOf(pPow, needsByTask[u]).length;
              });

              for (let cIdx = 0; cIdx < fixedComps.length; cIdx++) {
                const lens = fixedComps[cIdx];
                const keyCount = compKeyCounts[cIdx];
                if (keyCount === 0n) continue;

                if (spec.keys !== "patterns") {
                  let prod = 1n;
                  for (let q = 0; q < stepCycles.length; q++) {
                    const lq = lens[stepCycles[q][0] - p];
                    const { other, attOnly } = rgCache.get(lq) ?? { other: 0n, attOnly: 0n };
                    if (spec.attests === "any") {
                      prod *= other + attOnly * (1n << BigInt(attOrbitCount[q]));
                    } else {
                      prod *= other + attOnly;
                    }
                  }
                  permTotal += prod * mergesFactor * keyCount;
                } else {
                  // Keys === "patterns": recurse over one RoleSeqInfo per step-task cycle
                  const cycSeqLists = stepCycles.map(
                    (cyc) => roleSeqCache.get(lens[cyc[0] - p]) ?? []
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
                        const cyc = stepCycles[idx];
                        const seq = chosenByCyc[idx];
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
                        const seq = chosenByCyc[idx];
                        if (seq.hasImpl || !seq.hasAttest) continue;
                        const cyc = stepCycles[idx];
                        const orbits = attOrbitCount[idx];
                        const choices = spec.attests === "needs" ? 1n : 1n << BigInt(orbits);
                        attChoicesProd *= choices;

                        if (allowShared1 && cyc.length === 1) {
                          const u = cyc[0];
                          // Only targets j that are ALSO fixed points (length-1 cycles) can be fixed by perm
                          let fixedImplInNeeds = 0;
                          for (const j of needsByTask[u]) {
                            if (cycleLenOfTask[j] === 1) fixedImplInNeeds += implCountOfTask[j];
                          }
                          if (fixedImplInNeeds > 0) {
                            const crossAll = BigInt(attCountOfTask[u] * fixedImplInNeeds);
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
                    for (const seq of cycSeqLists[q]) {
                      chosenByCyc[q] = seq;
                      recCyc(q + 1, groupProd * BigInt(seq.groupCount));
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
    const k = tree.siblingGroups[gIdx].length;
    const mask = graphTuple[gIdx];
    // Check if cyclic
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
        if (dp[u] > 0) return dp[u];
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
  for (let t = 0; t < tree.parent.length; t++) {
    let d = 1;
    let cur = tree.parent[t];
    while (cur !== -1) {
      d++;
      cur = tree.parent[cur];
    }
    if (d > maxD) maxD = d;
  }
  return maxD;
}

// ---------------------------------------------------------------------------
// Full enumerator (with optional shape filter and canonicalisation)
// ---------------------------------------------------------------------------

export interface EnumerateResult {
  labelledCount: bigint;
  plans: Plan[];
}

/**
 * Enumerate every plan matching `spec` (with optional `shape` filter and `canonical` dedup).
 * Uses structural pre-filtering on `shape` (tasks, parts, depth, steps, longestChain,
 * separateMerges, sharedKeys) so shape-constrained families enumerate quickly without
 * materialising plans that cannot match.
 */
export function enumeratePlans(spec: FamilySpec): EnumerateResult {
  const alphabet = parseAlphabet(spec.roles);
  const roleSeqCache = new Map<number, RoleSeqInfo[]>();
  for (let l = 1; l <= spec.steps; l++) {
    roleSeqCache.set(l, enumerateRoleSeqs(l, alphabet, spec.groups));
  }

  const seenCanonical = new Set<string>();
  const keyedPlans: { key: string; plan: Plan }[] = [];
  let labelledCount = 0n;

  const emitPlan = (p: Plan) => {
    if (spec.shape !== undefined && !shapeEquals(shape(p), spec.shape)) return;
    labelledCount++;
    if (spec.canonical) {
      const c = canonicalise(p);
      if (!seenCanonical.has(c.key)) {
        seenCanonical.add(c.key);
        keyedPlans.push({ key: c.key, plan: c.plan });
      }
    } else {
      const b = basePart(p);
      const idPerm = Array.from({ length: b.tasks.length }, (_, i) => i);
      const key = permuteBasePlan(b.tasks, b.steps, idPerm).key;
      keyedPlans.push({ key, plan: p });
    }
  };

  // Empty plan
  const emp = emptyPlan("p0");
  if (
    spec.shape === undefined ||
    shapeEquals(
      {
        tasks: 0,
        parts: 0,
        depth: 0,
        steps: 0,
        sharedKeys: 0,
        separateMerges: 0,
        longestChain: 0,
      },
      spec.shape
    )
  ) {
    emitPlan(emp);
  }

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
        const graphTuples: number[][] = [[]];
        for (const gs of sibGraphs) {
          const next: number[][] = [];
          for (const tup of graphTuples) {
            for (const g of gs) next.push([...tup, g]);
          }
          graphTuples.length = 0;
          graphTuples.push(...next);
        }

        for (const gTuple of graphTuples) {
          if (
            spec.shape !== undefined &&
            longestChainOfMasks(tree, gTuple) !== spec.shape.longestChain
          ) {
            continue;
          }

          // Compute needs and which tasks are needed by a sibling
          const needsByTask: number[][] = Array.from({ length: p + n }, () => []);
          const neededTaskSet = new Set<number>();
          for (let gIdx = 0; gIdx < tree.siblingGroups.length; gIdx++) {
            const sibs = tree.siblingGroups[gIdx];
            const k = sibs.length;
            const mask = gTuple[gIdx];
            for (let i = 0; i < k; i++) {
              for (let j = 0; j < k; j++) {
                if ((mask >> (i * k + j)) & 1) {
                  needsByTask[sibs[i]].push(sibs[j]);
                  neededTaskSet.add(sibs[j]);
                }
              }
            }
          }
          const usedTasks = [...neededTaskSet].sort((a, b) => a - b);
          // Count top-level tasks that are NOT needed by any task (always mergeBy)
          let implicitTopMerges = 0;
          for (let t = 0; t < p + n; t++) {
            if (tree.parent[t] === -1 && !neededTaskSet.has(t)) implicitTopMerges++;
          }
          // Enumerate merge bit subsets on `usedTasks`
          const mergeLimit = spec.merges === "any" ? 1 << usedTasks.length : 1;
          const validMergeMasks: number[] = [];
          for (let mm = 0; mm < mergeLimit; mm++) {
            if (spec.shape !== undefined) {
              // Count bits set in mm + implicitTopMerges
              let bits = 0;
              for (let b = 0; b < usedTasks.length; b++) if ((mm >> b) & 1) bits++;
              if (bits + implicitTopMerges !== spec.shape.separateMerges) continue;
            }
            validMergeMasks.push(mm);
          }
          if (validMergeMasks.length === 0) continue;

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
                    if (!chosenSeqs[i].hasImpl && chosenSeqs[i].hasAttest) attOnlyIdx.push(i);
                  }
                  const attMasks = new Array<number>(attOnlyIdx.length).fill(0);

                  const recAttests = (aPos: number) => {
                    if (aPos === attOnlyIdx.length) {
                      // Build base tasks (without merges yet; merges vary per validMergeMasks)
                      // First enumerate group masks for each step task
                      const chosenGroups = new Array<number>(n).fill(0);
                      const recGroups = (gPos: number) => {
                        if (gPos === n) {
                          // Build steps template (agents filled per key assignment)
                          const baseSteps: StepDef[] = [];
                          for (let i = 0; i < n; i++) {
                            const seq = chosenSeqs[i];
                            const positions = groupMaskToPos(seq.roles.length, chosenGroups[i]);
                            for (let s = 0; s < seq.roles.length; s++) {
                              baseSteps.push({
                                task: p + i,
                                role: seq.roles[s],
                                agent: p + 1 + baseSteps.length,
                                pos: positions[s],
                                label: roleLabel(seq.roles[s]),
                              });
                            }
                          }
                          // Build base tasks template (with merges = false temporarily for keyAssignments,
                          // since keyAssignments does not depend on merges)
                          const attestsByTask = new Map<
                            number,
                            { attests: number[]; hasAttests: boolean }
                          >();
                          for (let k = 0; k < attOnlyIdx.length; k++) {
                            const taskId = p + attOnlyIdx[k];
                            if (spec.attests === "needs") {
                              attestsByTask.set(taskId, { attests: [], hasAttests: false });
                            } else {
                              const needs = needsByTask[taskId];
                              const mask = attMasks[k];
                              const sub: number[] = [];
                              for (let b = 0; b < needs.length; b++) {
                                if ((mask >> b) & 1) sub.push(needs[b]);
                              }
                              // Match count_plans.py: 2^|needs| distinct attests subsets.
                              // When sub === needs, hasAttests = false (or true with same targets);
                              // use hasAttests = (sub.length !== needs.length) so default needs stays clean
                              // and every subset produces a distinct TaskDef.
                              const isAll = sub.length === needs.length;
                              attestsByTask.set(taskId, {
                                attests: isAll ? [] : sub,
                                hasAttests: !isAll,
                              });
                            }
                          }
                          const templateTasks: TaskDef[] = Array.from({ length: p + n }, (_, t) => {
                            const isSub = t < p;
                            const att = attestsByTask.get(t);
                            return {
                              id: isSub ? `s${t}` : `t${t - p}`,
                              parent: tree.parent[t],
                              sub: isSub,
                              subAgent: isSub ? t + 1 : -1,
                              needs: needsByTask[t],
                              merges: false,
                              attests: att?.attests ?? [],
                              hasAttests: att?.hasAttests ?? false,
                              added: false,
                            };
                          });

                          const keyList = keyAssignments(templateTasks, baseSteps, p, spec.keys);
                          for (const agents of keyList) {
                            // Fast sharedKeys pre-filter
                            if (spec.shape !== undefined) {
                              const byAgent = new Map<number, Set<number>>();
                              for (let s = 0; s < baseSteps.length; s++) {
                                const a = agents[s];
                                let set = byAgent.get(a);
                                if (set === undefined) {
                                  set = new Set();
                                  byAgent.set(a, set);
                                }
                                set.add(baseSteps[s].task);
                              }
                              let shared = 0;
                              for (const set of byAgent.values()) if (set.size > 1) shared++;
                              if (shared !== spec.shape.sharedKeys) continue;
                            }

                            const stepsWithAgents = baseSteps.map((s, idx) => ({
                              ...s,
                              agent: agents[idx],
                            }));

                            for (const mm of validMergeMasks) {
                              const mergeSet = new Set<number>();
                              for (let b = 0; b < usedTasks.length; b++) {
                                if ((mm >> b) & 1) mergeSet.add(usedTasks[b]);
                              }
                              const tasksWithMerges = templateTasks.map((d, t) => ({
                                ...d,
                                merges: mergeSet.has(t),
                              }));
                              const plan = finalizePlan("p", tasksWithMerges, stepsWithAgents);
                              emitPlan(plan);
                            }
                          }
                          return;
                        }
                        for (const gm of chosenSeqs[gPos].groupMasks) {
                          chosenGroups[gPos] = gm;
                          recGroups(gPos + 1);
                        }
                      };
                      recGroups(0);
                      return;
                    }
                    const taskId = p + attOnlyIdx[aPos];
                    const choices = spec.attests === "needs" ? 1 : 1 << needsByTask[taskId].length;
                    for (let mask = 0; mask < choices; mask++) {
                      attMasks[aPos] = mask;
                      recAttests(aPos + 1);
                    }
                  };
                  recAttests(0);
                  return;
                }
                for (const seq of seqLists[tIdx]) {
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

/**
 * Exact uniform random sampler for small/medium bounds (e.g. ci_sample: tasks<=3, steps<=5, subowners<=1).
 * Precomputes exact bucket weights (tree, composition, sibling-group graphs) using BigInt,
 * draws each plan uniformly from the exact labelled space, then canonicalises and deduplicates.
 */
interface SampleBucket {
  weight: bigint;
  p: number;
  n: number;
  m: number;
  tree: TreeShape;
  lens: number[];
  gTuple: number[];
  usedTasks: number[];
}

function buildExactSampleTable(spec: FamilySpec): { total: bigint; buckets: SampleBucket[] } {
  const alphabet = parseAlphabet(spec.roles);
  const rgCache = new Map<number, { other: bigint; attOnly: bigint }>();
  for (let l = 1; l <= spec.steps; l++) {
    rgCache.set(l, countTaskRoleGroupPairs(l, alphabet, spec.groups));
  }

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
          const graphTuples: number[][] = [[]];
          for (const gs of sibGraphs) {
            const next: number[][] = [];
            for (const tup of graphTuples) for (const g of gs) next.push([...tup, g]);
            graphTuples.length = 0;
            graphTuples.push(...next);
          }

          for (const gTuple of graphTuples) {
            const neededSet = new Set<number>();
            const outdeg = new Array<number>(p + n).fill(0);
            for (let gIdx = 0; gIdx < tree.siblingGroups.length; gIdx++) {
              const sibs = tree.siblingGroups[gIdx];
              const k = sibs.length;
              const mask = gTuple[gIdx];
              for (let i = 0; i < k; i++) {
                for (let j = 0; j < k; j++) {
                  if ((mask >> (i * k + j)) & 1) {
                    neededSet.add(sibs[j]);
                    outdeg[sibs[i]]++;
                  }
                }
              }
            }
            const usedTasks = [...neededSet].sort((a, b) => a - b);
            const mergesFactor = spec.merges === "any" ? 1n << BigInt(usedTasks.length) : 1n;

            for (const lens of comps) {
              let taskProd = 1n;
              for (let i = 0; i < n; i++) {
                const { other, attOnly } = rgCache.get(lens[i]) ?? { other: 0n, attOnly: 0n };
                if (spec.attests === "any") {
                  taskProd *= other + attOnly * (1n << BigInt(outdeg[p + i]));
                } else {
                  taskProd *= other + attOnly;
                }
              }
              const weight = taskProd * mergesFactor * keyFactor;
              if (weight > 0n) {
                buckets.push({ weight, p, n, m, tree, lens, gTuple, usedTasks });
                total += weight;
              }
            }
          }
        }
      }
    }
  }
  return { total, buckets };
}

function sampleFromExactTable(
  spec: FamilySpec,
  table: { total: bigint; buckets: SampleBucket[] },
  rng: SplitMix64
): Plan {
  const alphabet = parseAlphabet(spec.roles);
  const roleSeqCache = new Map<number, RoleSeqInfo[]>();
  for (let l = 1; l <= spec.steps; l++) {
    roleSeqCache.set(l, enumerateRoleSeqs(l, alphabet, spec.groups));
  }

  let pick = rng.nextBigInt(table.total);
  if (pick === 0n) return emptyPlan("p");
  pick -= 1n;

  // Binary search or scan buckets
  let bucket = table.buckets[0];
  for (const b of table.buckets) {
    if (pick < b.weight) {
      bucket = b;
      break;
    }
    pick -= b.weight;
  }

  const { p, n, m, tree, lens, gTuple, usedTasks } = bucket;
  const needsByTask: number[][] = Array.from({ length: p + n }, () => []);
  for (let gIdx = 0; gIdx < tree.siblingGroups.length; gIdx++) {
    const sibs = tree.siblingGroups[gIdx];
    const k = sibs.length;
    const mask = gTuple[gIdx];
    for (let i = 0; i < k; i++) {
      for (let j = 0; j < k; j++) {
        if ((mask >> (i * k + j)) & 1) needsByTask[sibs[i]].push(sibs[j]);
      }
    }
  }

  // Uniformly sample merge bits
  const mergeSet = new Set<number>();
  if (spec.merges === "any") {
    for (const u of usedTasks) {
      if (rng.nextInt(2) === 1) mergeSet.add(u);
    }
  }

  // Uniformly sample (roleSeq, groupMask, attests) for each step task
  const tasks: TaskDef[] = Array.from({ length: p + n }, (_, t) => ({
    id: t < p ? `s${t}` : `t${t - p}`,
    parent: tree.parent[t],
    sub: t < p,
    subAgent: t < p ? t + 1 : -1,
    needs: needsByTask[t],
    merges: mergeSet.has(t),
    attests: [],
    hasAttests: false,
    added: false,
  }));
  const steps: StepDef[] = [];

  for (let i = 0; i < n; i++) {
    const taskId = p + i;
    const seqs = roleSeqCache.get(lens[i]) ?? [];
    const outdeg = needsByTask[taskId].length;
    const weights = seqs.map((seq) => {
      const attFactor =
        spec.attests === "any" && !seq.hasImpl && seq.hasAttest ? 1n << BigInt(outdeg) : 1n;
      return BigInt(seq.groupCount) * attFactor;
    });
    const sumW = weights.reduce((a, b) => a + b, 0n);
    let r = rng.nextBigInt(sumW);
    let chosen = seqs[0];
    for (let idx = 0; idx < seqs.length; idx++) {
      if (r < weights[idx]) {
        chosen = seqs[idx];
        break;
      }
      r -= weights[idx];
    }
    const gm = chosen.groupMasks[rng.nextInt(chosen.groupMasks.length)];
    const positions = groupMaskToPos(chosen.roles.length, gm);
    for (let s = 0; s < chosen.roles.length; s++) {
      steps.push({
        task: taskId,
        role: chosen.roles[s],
        agent: p + 1 + steps.length,
        pos: positions[s],
        label: roleLabel(chosen.roles[s]),
      });
    }
    if (spec.attests === "any" && !chosen.hasImpl && chosen.hasAttest) {
      const sub: number[] = [];
      for (const j of needsByTask[taskId]) {
        if (rng.nextInt(2) === 1) sub.push(j);
      }
      const isAll = sub.length === needsByTask[taskId].length;
      tasks[taskId].attests = isAll ? [] : sub;
      tasks[taskId].hasAttests = !isAll;
    }
  }

  // Uniformly sample agent keys
  let agents: number[];
  const firstFree = p + 1;
  if (spec.keys === "partitions") {
    const rgs = unrankPartition(m, rng.nextBigInt(bell(m)));
    agents = rgs.map((b) => firstFree + b);
  } else if (spec.keys === "fresh") {
    agents = freshAgents(m, firstFree);
  } else {
    const pats = patternAssignments(tasks, steps, p);
    agents = pats[rng.nextInt(pats.length)];
  }
  const finalSteps = steps.map((s, idx) => ({ ...s, agent: agents[idx] }));
  return finalizePlan("p", tasks, finalSteps);
}

/**
 * Structured random sampler for large bounds such as `sim12` (12 tasks, 24 steps, 3 levels of
 * sub-owners), where enumerating all trees and sibling graphs is intractable.
 *
 * Guarantees every drawn plan lies inside the bound AND exercises the full depth (for `sim12`,
 * draws 3-level sub-owner hierarchies, DAGs, tr-groups, merges, and key patterns).
 */
function sampleLargePlan(spec: FamilySpec, rng: SplitMix64): Plan {
  const alphabet = parseAlphabet(spec.roles);
  const n = spec.tasks;
  const m = spec.steps;
  const maxLevels = spec.levels;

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
        if (subDepth[j] < maxLevels) candidates.push(j);
      }
      const par = candidates[rng.nextInt(candidates.length)];
      subParent[s] = par;
      subDepth[s] = par === -1 ? 1 : subDepth[par] + 1;
    }
  }

  // Assign each of the `n` step tasks to a parent in {-1, 0..p-1}, guaranteeing every leaf sub-owner
  // gets at least one step task (and every sub-owner gets at least one child).
  const stepParent = new Array<number>(n).fill(-1);
  const hasChild = new Array<boolean>(p).fill(false);
  for (let s = 0; s < p; s++) if (subParent[s] !== -1) hasChild[subParent[s]] = true;
  const needStep: number[] = [];
  for (let s = 0; s < p; s++) if (!hasChild[s]) needStep.push(s);

  // Shuffle step task indices to assign required leaf sub-owner children first
  const stepOrder = Array.from({ length: n }, (_, i) => i);
  for (let i = n - 1; i > 0; i--) {
    const j = rng.nextInt(i + 1);
    const tmp = stepOrder[i];
    stepOrder[i] = stepOrder[j];
    stepOrder[j] = tmp;
  }
  for (let i = 0; i < needStep.length && i < n; i++) {
    stepParent[stepOrder[i]] = needStep[i];
  }
  for (let i = needStep.length; i < n; i++) {
    const choice = rng.nextInt(p + 1) - 1; // -1..p-1
    stepParent[stepOrder[i]] = choice;
  }

  const tree = buildTreeShape(p, [...subParent, ...stepParent]);

  // Random composition of `m` steps into `n` step tasks (each >= 1, sum = m)
  const lens = new Array<number>(n).fill(1);
  let extra = m - n;
  while (extra > 0) {
    lens[rng.nextInt(n)]++;
    extra--;
  }

  // Random needs DAG (or directed graph) within each sibling group
  const needsByTask: number[][] = Array.from({ length: p + n }, () => []);
  const neededSet = new Set<number>();
  for (const sibs of tree.siblingGroups) {
    const k = sibs.length;
    if (spec.needs === "dag") {
      // Pick a random topological order of sibs; edge only from later -> earlier
      const topo = [...sibs];
      for (let i = k - 1; i > 0; i--) {
        const j = rng.nextInt(i + 1);
        const tmp = topo[i];
        topo[i] = topo[j];
        topo[j] = tmp;
      }
      // Edge density ~ 1 / max(2, k/2) so DAGs are neither empty nor cliques
      const denom = Math.max(2, Math.min(4, k));
      for (let i = 1; i < k; i++) {
        for (let j = 0; j < i; j++) {
          if (rng.nextInt(denom) === 0) {
            needsByTask[topo[i]].push(topo[j]);
            neededSet.add(topo[j]);
          }
        }
      }
    } else {
      for (let i = 0; i < k; i++) {
        for (let j = 0; j < k; j++) {
          if (rng.nextInt(3) === 0) {
            needsByTask[sibs[i]].push(sibs[j]);
            neededSet.add(sibs[j]);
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

  const tasks: TaskDef[] = Array.from({ length: p + n }, (_, t) => ({
    id: t < p ? `s${t}` : `t${t - p}`,
    parent: tree.parent[t],
    sub: t < p,
    subAgent: t < p ? t + 1 : -1,
    needs: needsByTask[t].sort((a, b) => a - b),
    merges: mergeSet.has(t),
    attests: [],
    hasAttests: false,
    added: false,
  }));

  const steps: StepDef[] = [];
  for (let i = 0; i < n; i++) {
    const taskId = p + i;
    const len = lens[i];
    const roles: Role[] = [];
    for (let s = 0; s < len; s++) roles.push(alphabet[rng.nextInt(alphabet.length)]);
    const masks = allowedGroupMasks(roles, spec.groups);
    const gm = masks[rng.nextInt(masks.length)];
    const positions = groupMaskToPos(len, gm);
    for (let s = 0; s < len; s++) {
      steps.push({
        task: taskId,
        role: roles[s],
        agent: p + 1 + steps.length,
        pos: positions[s],
        label: roleLabel(roles[s]),
      });
    }
    const hasImpl = roles.includes("Impl");
    const hasAttest = roles.includes("Test") || roles.includes("Review");
    if (spec.attests === "any" && !hasImpl && hasAttest) {
      const sub = needsByTask[taskId].filter(() => rng.nextInt(2) === 1);
      const isAll = sub.length === needsByTask[taskId].length;
      tasks[taskId].attests = isAll ? [] : sub;
      tasks[taskId].hasAttests = !isAll;
    }
  }

  let agents: number[];
  const firstFree = p + 1;
  if (spec.keys === "partitions") {
    const rgs = unrankPartition(m, rng.nextBigInt(bell(m)));
    agents = rgs.map((b) => firstFree + b);
  } else if (spec.keys === "fresh") {
    agents = freshAgents(m, firstFree);
  } else {
    const pats = patternAssignments(tasks, steps, p);
    agents = pats[rng.nextInt(pats.length)];
  }
  const finalSteps = steps.map((s, idx) => ({ ...s, agent: agents[idx] }));
  return finalizePlan("p", tasks, finalSteps);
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
  const alphabet = parseAlphabet(spec.roles);
  const roleSeqCache = new Map<number, RoleSeqInfo[]>();
  for (let l = 1; l <= spec.steps; l++) {
    roleSeqCache.set(l, enumerateRoleSeqs(l, alphabet, spec.groups));
  }
  const wantShape = spec.shape;
  const buckets: ShapeBucket[] = [];
  let total = 0n;

  const emptyMatches =
    wantShape === undefined ||
    shapeEquals(
      {
        tasks: 0,
        parts: 0,
        depth: 0,
        steps: 0,
        sharedKeys: 0,
        separateMerges: 0,
        longestChain: 0,
      },
      wantShape
    );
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
        let graphTuples: number[][] = [[]];
        for (const gs of sibGraphs) {
          const next: number[][] = [];
          for (const tup of graphTuples) for (const g of gs) next.push([...tup, g]);
          graphTuples = next;
        }

        for (const gTuple of graphTuples) {
          if (
            wantShape !== undefined &&
            longestChainOfMasks(tree, gTuple) !== wantShape.longestChain
          ) {
            continue;
          }
          const needsByTask: number[][] = Array.from({ length: p + n }, () => []);
          const neededTaskSet = new Set<number>();
          for (let gIdx = 0; gIdx < tree.siblingGroups.length; gIdx++) {
            const sibs = tree.siblingGroups[gIdx];
            const k = sibs.length;
            const mask = gTuple[gIdx];
            for (let i = 0; i < k; i++) {
              for (let j = 0; j < k; j++) {
                if ((mask >> (i * k + j)) & 1) {
                  needsByTask[sibs[i]].push(sibs[j]);
                  neededTaskSet.add(sibs[j]);
                }
              }
            }
          }
          const usedTasks = [...neededTaskSet].sort((a, b) => a - b);
          let implicitTopMerges = 0;
          for (let t = 0; t < p + n; t++) {
            if (tree.parent[t] === -1 && !neededTaskSet.has(t)) implicitTopMerges++;
          }
          const mergeLimit = spec.merges === "any" ? 1 << usedTasks.length : 1;
          const validMergeMasks: number[] = [];
          for (let mm = 0; mm < mergeLimit; mm++) {
            if (wantShape !== undefined) {
              let bits = 0;
              for (let b = 0; b < usedTasks.length; b++) if ((mm >> b) & 1) bits++;
              if (bits + implicitTopMerges !== wantShape.separateMerges) continue;
            }
            validMergeMasks.push(mm);
          }
          if (validMergeMasks.length === 0) continue;

          for (let m = minM; m <= maxM; m++) {
            for (const lens of compositions(m, n)) {
              const seqLists = lens.map((l) => roleSeqCache.get(l) ?? []);
              const chosenSeqs: RoleSeqInfo[] = new Array(n);

              const recRoles = (tIdx: number, groupProd: bigint) => {
                if (tIdx === n) {
                  const attOnlyIdx: number[] = [];
                  for (let i = 0; i < n; i++) {
                    if (!chosenSeqs[i].hasImpl && chosenSeqs[i].hasAttest) attOnlyIdx.push(i);
                  }
                  const attMasks = new Array<number>(attOnlyIdx.length).fill(0);
                  const baseSteps: StepDef[] = [];
                  for (let i = 0; i < n; i++) {
                    for (const role of chosenSeqs[i].roles) {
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
                      const attestsByTask = new Map<
                        number,
                        { attests: number[]; hasAttests: boolean }
                      >();
                      for (let k = 0; k < attOnlyIdx.length; k++) {
                        const taskId = p + attOnlyIdx[k];
                        if (spec.attests === "needs") {
                          attestsByTask.set(taskId, { attests: [], hasAttests: false });
                        } else {
                          const needs = needsByTask[taskId];
                          const mask = attMasks[k];
                          const sub: number[] = [];
                          for (let b = 0; b < needs.length; b++) {
                            if ((mask >> b) & 1) sub.push(needs[b]);
                          }
                          const isAll = sub.length === needs.length;
                          attestsByTask.set(taskId, {
                            attests: isAll ? [] : sub,
                            hasAttests: !isAll,
                          });
                        }
                      }
                      const templateTasks: TaskDef[] = Array.from({ length: p + n }, (_, t) => {
                        const isSub = t < p;
                        const att = attestsByTask.get(t);
                        return {
                          id: isSub ? `s${t}` : `t${t - p}`,
                          parent: tree.parent[t],
                          sub: isSub,
                          subAgent: isSub ? t + 1 : -1,
                          needs: needsByTask[t],
                          merges: false,
                          attests: att?.attests ?? [],
                          hasAttests: att?.hasAttests ?? false,
                          added: false,
                        };
                      });

                      const allKeys = keyAssignments(templateTasks, baseSteps, p, spec.keys);
                      const validKeys =
                        wantShape === undefined
                          ? allKeys
                          : allKeys.filter((agents) => {
                              const byAgent = new Map<number, Set<number>>();
                              for (let s = 0; s < baseSteps.length; s++) {
                                const a = agents[s];
                                let set = byAgent.get(a);
                                if (set === undefined) {
                                  set = new Set();
                                  byAgent.set(a, set);
                                }
                                set.add(baseSteps[s].task);
                              }
                              let shared = 0;
                              for (const set of byAgent.values()) if (set.size > 1) shared++;
                              return shared === wantShape.sharedKeys;
                            });
                      if (validKeys.length === 0) return;

                      const weight =
                        BigInt(validMergeMasks.length) * groupProd * BigInt(validKeys.length);
                      total += weight;
                      buckets.push({
                        prefixEnd: total,
                        p,
                        usedTasks,
                        validMergeMasks,
                        templateTasks,
                        chosenSeqs: [...chosenSeqs],
                        validKeys,
                      });
                      return;
                    }
                    const taskId = p + attOnlyIdx[aPos];
                    const choices = spec.attests === "needs" ? 1 : 1 << needsByTask[taskId].length;
                    for (let mask = 0; mask < choices; mask++) {
                      attMasks[aPos] = mask;
                      recAttests(aPos + 1);
                    }
                  };
                  recAttests(0);
                  return;
                }
                for (const seq of seqLists[tIdx]) {
                  chosenSeqs[tIdx] = seq;
                  recRoles(tIdx + 1, groupProd * BigInt(seq.groupCount));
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
    if (table.buckets[mid].prefixEnd > pick) hi = mid;
    else lo = mid + 1;
  }
  const b = table.buckets[lo];
  if (b.templateTasks.length === 0) return emptyPlan("p");

  const mm = b.validMergeMasks[rng.nextInt(b.validMergeMasks.length)];
  const mergeSet = new Set<number>();
  for (let bit = 0; bit < b.usedTasks.length; bit++) {
    if ((mm >> bit) & 1) mergeSet.add(b.usedTasks[bit]);
  }
  const tasks = b.templateTasks.map((d, t) => ({ ...d, merges: mergeSet.has(t) }));
  const agents = b.validKeys[rng.nextInt(b.validKeys.length)];
  const steps: StepDef[] = [];
  for (let i = 0; i < b.chosenSeqs.length; i++) {
    const seq = b.chosenSeqs[i];
    const gm = seq.groupMasks[rng.nextInt(seq.groupMasks.length)];
    const positions = groupMaskToPos(seq.roles.length, gm);
    for (let s = 0; s < seq.roles.length; s++) {
      steps.push({
        task: b.p + i,
        role: seq.roles[s],
        agent: agents[steps.length],
        pos: positions[s],
        label: roleLabel(seq.roles[s]),
      });
    }
  }
  return finalizePlan("p", tasks, steps);
}

export function samplePlans(spec: FamilySpec): Plan[] {
  if (spec.sample === undefined) throw new Error("samplePlans requires --sample K");
  const k = spec.sample;
  const seed = spec.seed ?? 6542;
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
      const c = canonicalise(drawn);
      if (!seen.has(c.key)) {
        seen.add(c.key);
        plans.push(c.plan);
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

export interface CountSummary {
  familyCount: bigint;
  labelledCount?: bigint;
  fullBoundCount: bigint;
  exact: boolean;
}

export function describeSpec(spec: FamilySpec): string {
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
  if (spec.sample !== undefined) parts.push(`sample=${spec.sample} seed=${spec.seed ?? 6542}`);
  if (spec.canonical) parts.push("canonical");
  return parts.join(", ");
}

export function generateFamily(spec: FamilySpec): {
  plans: Plan[];
  count: bigint;
  labelledCount?: bigint;
} {
  if (spec.sample !== undefined) {
    const plans = samplePlans(spec);
    return { plans, count: BigInt(plans.length) };
  }
  const res = enumeratePlans(spec);
  return { plans: res.plans, count: BigInt(res.plans.length), labelledCount: res.labelledCount };
}

/**
 * Count a family without necessarily materialising all plans (uses exact arithmetic whenever
 * possible; falls back to enumeration for canonical or shape-filtered small families, and to
 * sampling for sampled families).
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

export function renderFamilyModule(
  familyName: string,
  command: string,
  spec: FamilySpec,
  plans: Plan[],
  fullBoundCount?: bigint
): string {
  const lines = [
    "// Generated by tests/models/plan-workflow/gen/families.ts; do not edit.",
    `// Command: ${command}`,
    `// Family: ${familyName} (${describeSpec(spec)})`,
    `// Count: ${plans.length.toLocaleString("en-US")} plans${
      fullBoundCount !== undefined
        ? ` (full bound: ${fullBoundCount.toLocaleString("en-US")} labelled plans)`
        : ""
    }`,
    `module plans_${familyName} {`,
    `  import plan_form.* from "../plan_form"`,
    "",
  ];
  for (let i = 0; i < plans.length; i++) {
    lines.push(`  pure val p${i}: Plan = ${renderPlanValue(plans[i], "  ")}`);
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
// CLI flag parsing and subcommands
// ---------------------------------------------------------------------------

export function parseArgs(args: string[]): {
  command: "count" | "write";
  familyName: string;
  spec: FamilySpec;
  outDir: string;
} {
  const [command, first, ...rest] = args;
  if (command !== "count" && command !== "write") {
    throw new Error("usage: families.ts count|write <family> [options...]");
  }
  let familyName: string;
  let spec: FamilySpec;
  let flagArgs: string[];
  if (first !== undefined && !first.startsWith("--")) {
    const named = FAMILIES[first];
    if (named === undefined) {
      throw new Error(`unknown family "${first}" (known: ${Object.keys(FAMILIES).join(", ")})`);
    }
    familyName = named.name;
    spec = { ...named.spec };
    flagArgs = rest;
  } else {
    familyName = "custom";
    spec = {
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
      canonical: false,
    };
    flagArgs = first === undefined ? [] : [first, ...rest];
  }

  let outDir = PLANS_DIR;
  for (let i = 0; i < flagArgs.length; i++) {
    const flag = flagArgs[i];
    const nextVal = () => {
      if (i + 1 >= flagArgs.length) throw new Error(`missing value for ${flag}`);
      return flagArgs[++i];
    };
    if (flag === "--tasks") spec.tasks = Number(nextVal());
    else if (flag === "--steps") spec.steps = Number(nextVal());
    else if (flag === "--subowners") spec.subowners = Number(nextVal());
    else if (flag === "--levels") spec.levels = Number(nextVal());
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
    else if (flag === "--no-shape") spec.shape = undefined;
    else if (flag === "--sample") spec.sample = Number(nextVal());
    else if (flag === "--seed") spec.seed = Number(nextVal());
    else if (flag === "--out") outDir = nextVal();
    else throw new Error(`unknown option "${flag}"`);
  }

  return { command, familyName, spec, outDir };
}

export async function writeFamily(
  familyName: string,
  spec: FamilySpec,
  outDir: string,
  command: string
): Promise<{ path: string; count: number; fullBoundCount?: bigint }> {
  const res = countFamily(spec);
  if (res.familyCount > BigInt(MAX_WRITE_PLANS)) {
    throw new Error(
      `refusing to write ${familyName}: ${res.familyCount.toLocaleString("en-US")} plans exceeds limit of ${MAX_WRITE_PLANS.toLocaleString("en-US")}`
    );
  }
  const plans = res.plans ?? generateFamily(spec).plans;
  const fullBoundCount =
    spec.tasks <= 4 && spec.subowners <= 2 && spec.levels <= 1
      ? countLabelledExact(fullBoundSpec(spec))
      : undefined;
  const text = renderFamilyModule(familyName, command, spec, plans, fullBoundCount);
  await mkdir(outDir, { recursive: true });
  const filePath = join(outDir, `${familyName}.qnt`);
  await writeFile(filePath, text);
  return { path: filePath, count: plans.length, fullBoundCount };
}

async function main(args: string[]) {
  const { command, familyName, spec, outDir } = parseArgs(args);
  const fullSpec = fullBoundSpec(spec);
  const canCountFull = fullSpec.tasks <= 4 && fullSpec.subowners <= 2 && fullSpec.levels <= 1;
  const fullCount = canCountFull ? countLabelledExact(fullSpec) : undefined;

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

  const cmdLine = `bun tests/models/plan-workflow/gen/families.ts write ${familyName}`;
  const written = await writeFamily(familyName, spec, outDir, cmdLine);
  console.log(
    `wrote ${written.count.toLocaleString("en-US")} plans to ${written.path}` +
      (written.fullBoundCount !== undefined
        ? ` (full bound: ${written.fullBoundCount.toLocaleString("en-US")} labelled plans)`
        : "")
  );
}

if (import.meta.main) await main(process.argv.slice(2));
