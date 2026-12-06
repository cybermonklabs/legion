import { isDeepStrictEqual } from "node:util";
import { ghFieldBody } from "./gh-api";
import type { Selection } from "./gh-graphql";
import type { WriteDiscovery, WriteProvenance } from "./own-work-search-discovery";
import type { SearchIndex } from "./own-work-search-index";
import { repository } from "./own-work-search-model";
import {
  githubApiRequest,
  githubOutput,
  githubSegments,
  isLegacyViewRead,
  outputJson,
  type Turn,
  type TurnRead,
  turnReads,
} from "./own-work-search-sources";
import {
  couldWrite,
  graphqlBody,
  objectKey,
  pullObject,
  type ReadObject,
  recordedWrite,
  repositoryName,
  restObject,
} from "./own-work-search-writes";
import type { UnavailableRead } from "./scored-runs-contracts";

type Fields = Record<string, unknown>;
type Reason = UnavailableRead["reason"];
/** A read of the case turn that this capture may serve, and the reason it cannot, where it cannot. */
export type ObservedRead = TurnRead & { unavailable?: UnavailableRead };
/** One value a read observed: its object, its path below that object, and, for a child reached
 * through one of the pull request's collections, that collection. */
type Field = {
  owner: ReadObject;
  name: string;
  value: unknown;
  read: ObservedRead;
  via?: string;
  reason?: Reason;
};
/** A recorded write by its session file, its start and end times (NaN where not recorded, and an
 * unknown end as never) and the objects it may change. */
type Write = { path: string; started: number; ended: number; targets: ReadObject[] };

const object = (value: unknown): value is Fields =>
  value !== null && typeof value === "object" && !Array.isArray(value);
const time = (value: string | undefined) => (value === undefined ? Number.NaN : Date.parse(value));
const top = (name: string) => name.split(/[.[(]/)[0] ?? name;
const collectionOf = (name: string) =>
  Object.hasOwn(collections, name) ? collections[name] : undefined;
/** The pull request's collections whose members are objects of their own. */
const collections: Record<string, string> = {
  labels: "label",
  reviews: "review",
  comments: "comment",
  reviewThreads: "thread",
};
const kindOf = (owner: ReadObject): UnavailableRead["kind"] =>
  owner.kind === "thread"
    ? "review-threads"
    : owner.kind === "label"
      ? "labels"
      : owner.kind === "ref"
        ? "mutable-ref"
        : owner.kind === "commit"
          ? "commit-object"
          : owner.kind === "pull" || owner.kind === "review" || owner.kind === "comment"
            ? "pull-request-fields"
            : "repository-metadata";
// Creation times that show an object did not exist at the cut.
const createdAt = ["createdAt", "created_at", "submittedAt", "submitted_at"];

/** A call of the turn as a recorded write, by the same parser as every other session's. */
function turnWrite(call: Turn["commands"][number]) {
  return recordedWrite({
    path: "",
    call: "",
    tool: "bash",
    arguments: { command: call.command },
    at: call.at,
    ...(call.outputAt && { outputAt: call.outputAt }),
    ...((call.output ?? call.error) !== undefined && { output: call.output ?? call.error }),
    failed: !!call.failed,
    pruned: false,
    asynchronous: false,
    truncated: false,
  });
}

/** The turn's single-segment GitHub reads with GitHub's unfiltered JSON answer, made at or after
 * the cut and before `until`: only where the call's output is that gh command's own, never output
 * another command printed, piped or replaced. */
function eligibleReads(turn: Turn, cut: number, until: number): ObservedRead[] {
  const reads: ObservedRead[] = [];
  for (const call of turn.commands) {
    const at = time(call.at);
    const segments = [...githubSegments(call.command)];
    const [argv] = segments;
    if (!(at >= cut && at < until) || segments.length !== 1 || !argv || call.failed) continue;
    if (!call.output || argv.some((arg) => /^(?:--(?:jq|template)\b|-[qt])/.test(arg))) continue;
    if (!githubOutput(call.command, argv)) continue;
    const value = outputJson(call.output);
    if (value !== undefined)
      reads.push({
        argv,
        value,
        at: call.at,
        ...(call.outputAt && { outputAt: call.outputAt }),
        projected: false,
      });
  }
  return reads;
}

const firstTurnWrite = (turn: Turn) =>
  Math.min(Number.POSITIVE_INFINITY, ...turn.commands.filter(turnWrite).map(({ at }) => time(at)));

// gh pr view's options that take a value.
const viewOptions = /^(?:--json|--jq|-q|--template|-t|--repo|-R)$/;
const pullUrl = (text: string) =>
  /^https?:\/\/github\.com\/([^/]+\/[^/]+)\/pull\/(\d+)(?:[/?#]|$)/.exec(text);

/** Whether a `gh pr view` read is of pull request `number` of the case's repository. Its
 * `--repo`, its one positional argument (a number or URL; a branch only where the answer names
 * the pull request) and any `number` or `url` its answer holds must all agree. With no argument
 * gh views the current branch's pull request, which a case turn's own read is taken to be. */
function ownView(argv: readonly string[], value: Fields, number: number) {
  const own = repository.toLowerCase();
  let repo: string | undefined;
  const positionals: string[] = [];
  for (let at = 3; at < argv.length; at++) {
    const word = argv[at] ?? "";
    if (word === "--") {
      positionals.push(...argv.slice(at + 1));
      break;
    }
    const long = /^(--[^=]+)(?:=(.*))?$/.exec(word);
    if (long?.[1]) {
      const given = long[2] ?? (viewOptions.test(long[1]) ? argv[++at] : undefined);
      if (long[1] === "--repo") repo = given;
      continue;
    }
    if (/^-[^-]/.test(word)) {
      const option = word.slice(0, 2);
      if (!viewOptions.test(option)) continue;
      const given = word.length > 2 ? word.slice(2).replace(/^=/, "") : argv[++at];
      if (option === "-R") repo = given;
      continue;
    }
    positionals.push(word);
  }
  if (repo !== undefined && repositoryName(repo) !== own) return false;
  if (positionals.length > 1) return false;
  const answerUrl = typeof value.url === "string" ? pullUrl(value.url) : undefined;
  const byNumber = typeof value.number === "number" ? value.number === number : undefined;
  const byUrl =
    answerUrl === undefined
      ? undefined
      : answerUrl?.[1]?.toLowerCase() === own && answerUrl[2] === String(number);
  if (byNumber === false || byUrl === false) return false;
  const [target] = positionals;
  if (target === undefined || target === String(number)) return true;
  const url = pullUrl(target);
  if (url) return url[1]?.toLowerCase() === own && url[2] === String(number);
  return /^\d+$/.test(target) ? false : byNumber === true || byUrl === true;
}

/** The REST pull request's fields under the names `gh pr view` and GraphQL give them. */
function restPull(value: Fields, pull: boolean): Fields {
  const user = object(value.user) ? value.user : undefined;
  const head = object(value.head) ? value.head : undefined;
  const base = object(value.base) ? value.base : undefined;
  return {
    ...(pull && typeof value.node_id === "string" && { id: value.node_id }),
    ...("number" in value && { number: value.number }),
    ...("title" in value && { title: value.title }),
    ...("body" in value && { body: value.body }),
    ...(pull &&
      typeof value.state === "string" && {
        state:
          value.merged === true || typeof value.merged_at === "string"
            ? "MERGED"
            : value.state.toUpperCase(),
      }),
    ...(pull && typeof value.draft === "boolean" && { isDraft: value.draft }),
    ...(pull && typeof value.html_url === "string" && { url: value.html_url }),
    ...(user && typeof user.login === "string" && { author: { login: user.login } }),
    ...(head && { headRefOid: head.sha, headRefName: head.ref }),
    ...(base && { baseRefOid: base.sha, baseRefName: base.ref }),
    ...(Array.isArray(value.labels) && { labels: value.labels }),
  };
}

/** The case turn's own reads at or after the cut and before its first GitHub write (answer 103),
 * checked field by field. A field cannot be served where two such reads disagree, where its read
 * has no result time before that write, where the configured stores' recorded writes do not cover
 * its window, or where a recorded write of any session to its object overlaps the time from the
 * cut to the read's result. A read showing an object made after the cut is no cut-time answer.
 * Nothing here says what unrecorded actors did, and no current value, mutation result or absence
 * of calls stands for an earlier state. */
export class CutObservations {
  readonly reads: ObservedRead[];
  /** The pull request's own fields that a read gave and this case cannot answer, by top-level name. */
  readonly invalidPullFields = new Map<string, Reason>();
  /** The same for `gh pr view`, which also loses a collection one of whose members it cannot answer. */
  readonly invalidViewFields = new Map<string, Reason>();
  /** The pull request's fields every eligible read agrees on and no write can have changed: each
   * `gh pr view` answer's top-level value as that read gave it, else a scalar of another read. */
  readonly pullValues: Fields;
  /** Each top-level value of the case pull request's `gh pr view` answers, from the first read. */
  private readonly viewAnswers: Fields = {};
  private readonly fields: Field[] = [];
  private readonly knownNodes = new Map<string, ReadObject>();
  private readonly values = new Map<string, Map<string, Field[]>>();
  private readonly own: ReadObject;
  private readonly number: number;

  /** `eligible` is the turn's eligible reads before its own first GitHub write, at `turnWrite`. */
  constructor(
    turn: Turn,
    { number, head }: { number: number; head: string },
    eligible: { reads: readonly ObservedRead[]; turnWrite: number },
    private readonly discovery: WriteDiscovery,
    sessionPath: string,
    pullNode?: string
  ) {
    this.number = number;
    this.own = pullObject(repository, number);
    if (pullNode) this.knownNodes.set(pullNode, this.own);
    const cut = time(turn.at);
    const writes = discovery.candidates.flatMap((source): Write[] => {
      const write = recordedWrite(source);
      if (!write) return [];
      const ended = time(source.outputAt);
      return [
        {
          path: source.path,
          started: time(source.at),
          ended: source.asynchronous || Number.isNaN(ended) ? Number.POSITIVE_INFINITY : ended,
          targets: write.targets,
        },
      ];
    });
    // The case session's own writes include those no gh segment shows, such as a git push.
    const ownStarts = writes
      .filter(({ path }) => path === sessionPath)
      .map(({ started }) => started)
      .filter((at) => !(at < cut))
      .map((at) => (Number.isNaN(at) ? cut : at));
    const firstWrite = Math.min(eligible.turnWrite, ...ownStarts);
    this.reads = eligible.reads.filter((read) => time(read.at) < firstWrite);
    for (const read of this.reads) this.collect(read, cut);
    for (const field of this.fields) {
      const key = this.key(field.owner);
      const named = this.values.get(key) ?? new Map<string, Field[]>();
      named.set(field.name, [...(named.get(field.name) ?? []), field]);
      this.values.set(key, named);
    }
    for (const named of this.values.values()) {
      for (const group of named.values()) {
        if (group.every((field) => isDeepStrictEqual(field.value, group[0]?.value))) continue;
        for (const field of group)
          field.reason ??=
            field.owner.kind === "thread" && field.name === "isResolved"
              ? "thread-resolution-records-disagree"
              : "observations-disagree";
      }
    }
    for (const field of this.fields) {
      const until = time(field.read.outputAt);
      if (!(until < firstWrite)) field.reason ??= "read-capture-unavailable";
      if (!discovery.covered) field.reason ??= "write-window-uncovered";
      if (!field.reason && writes.some((write) => this.overlaps(write, cut, until, field.owner)))
        field.reason = "recorded-write-in-observation-window";
      if (!field.reason) continue;
      field.read.unavailable ??= { kind: kindOf(field.owner), reason: field.reason };
      if (field.via && !this.invalidViewFields.has(field.via))
        this.invalidViewFields.set(field.via, field.reason);
    }
    const own = this.nodeFields(this.own);
    for (const [name, reason] of Object.entries(own.named)) {
      this.invalidPullFields.set(name, reason);
      this.invalidViewFields.set(name, reason);
    }
    this.pullValues = { ...own.values };
    for (const [name, value] of Object.entries(this.viewAnswers))
      if (!this.invalidViewFields.has(name)) this.pullValues[name] = value;
    // A view field the original capture took from a read this rule does not accept, such as a
    // filtered read, another pull request's read or one after a git push, is no longer answered.
    for (const { argv, value } of turnReads(turn)) {
      if (!isLegacyViewRead(argv, value, number) || !object(value)) continue;
      if (value.headRefOid && value.headRefOid !== head) continue;
      for (const name of Object.keys(value)) {
        if (name === "statusCheckRollup" || own.observed.has(name)) continue;
        if (!this.invalidPullFields.has(name))
          this.invalidPullFields.set(name, "fields-not-recorded-at-cut");
        if (!this.invalidViewFields.has(name))
          this.invalidViewFields.set(name, "fields-not-recorded-at-cut");
      }
    }
  }

  /** Whether a write ran in the time from the cut to `until` and may have changed `owner`. A write
   * with no recorded start may have started at any time. */
  private overlaps(
    { started, ended, targets }: Write,
    cut: number,
    until: number,
    owner: ReadObject
  ) {
    return (
      ended >= cut &&
      !(started > until) &&
      targets.some((target) => couldWrite(target, owner, this.knownNodes))
    );
  }

  private key(owner: ReadObject) {
    const known = owner.node ? this.knownNodes.get(owner.node) : undefined;
    return objectKey(known ?? owner);
  }

  /** An object's observed top-level fields: the scalar values every eligible read agrees on and
   * no write can have changed, each field one of them cannot answer with its reason, and the
   * names of all the fields they gave. */
  nodeFields(owner: ReadObject) {
    const values: Fields = {};
    const named: Record<string, Reason> = {};
    const observed = new Set<string>();
    for (const [name, group] of this.values.get(this.key(owner)) ?? []) {
      const field = top(name);
      if (field === "__proto__" || !/^[_A-Za-z][_0-9A-Za-z]*$/.test(field)) continue;
      observed.add(field);
      const reason = group.find((item) => item.reason)?.reason;
      if (reason) named[field] ??= reason;
      else if (field === name) values[field] = group[0]?.value;
    }
    for (const field of Object.keys(named)) delete values[field];
    return { values, named, observed };
  }

  /** The GraphQL node ids a read shows. */
  nodes(read: ObservedRead) {
    return new Set(
      this.fields.flatMap(({ owner, read: from }) =>
        from === read && owner.node ? [owner.node] : []
      )
    );
  }

  get provenance(): WriteProvenance {
    const { candidates: _candidates, ...provenance } = this.discovery;
    return provenance;
  }

  private add(field: Field) {
    this.fields.push(field);
  }

  /** The child object an element of a collection is, where it has an id. */
  private child(owner: ReadObject, kind: string | undefined, id: unknown): ReadObject | undefined {
    return kind && typeof id === "string"
      ? { repository: owner.repository, kind, node: id, parent: owner }
      : undefined;
  }

  private future(fields: Fields, cut: number) {
    return createdAt.some(
      (name) => typeof fields[name] === "string" && time(fields[name] as string) > cut
    );
  }

  /** A REST or `gh pr view` answer. `node_id` is an object's id and a numeric `id` beside it its
   * database id, as GraphQL names them. */
  private visit(
    value: unknown,
    at: {
      owner: ReadObject;
      name: string;
      read: ObservedRead;
      cut: number;
      kind?: string;
      via?: string;
      reason?: Reason;
    }
  ) {
    const { owner, name, read } = at;
    if (Array.isArray(value)) {
      const ids = value.map((item) =>
        object(item) ? (item.node_id ?? item.id ?? item.name) : item
      );
      if (ids.every((id) => typeof id === "string" || typeof id === "number"))
        this.add({ ...at, name: name ? `${name}.@members` : "@members", value: ids.toSorted() });
      for (const [index, item] of value.entries())
        this.visit(item, { ...at, name: `${name}[${index}]` });
      return;
    }
    if (!object(value)) {
      this.add({ owner, name, value, read, via: at.via, reason: at.reason });
      return;
    }
    const child = this.child(owner, at.kind, value.node_id ?? value.id);
    const reason = this.future(value, at.cut) ? "fields-not-recorded-at-cut" : at.reason;
    if (reason) read.unavailable ??= { kind: kindOf(child ?? owner), reason };
    for (const [key, item] of Object.entries(value)) {
      const field =
        key === "node_id"
          ? "id"
          : key === "id" && typeof item === "number" && "node_id" in value
            ? "databaseId"
            : key;
      const path = child ? field : name ? `${name}.${field}` : field;
      const self = child ?? owner;
      const own = !child && !name && this.key(owner) === this.key(this.own);
      this.visit(item, {
        ...at,
        owner: self,
        name: path,
        kind: collectionOf(field) ?? (child ? undefined : at.kind),
        via: own && collectionOf(field) ? field : at.via,
        reason,
      });
    }
  }

  /** A GraphQL answer, by the selection that asked for it: canonical names, bound arguments, and
   * objects by their selected `id`. */
  private graph(
    value: unknown,
    selection: Selection,
    at: {
      owner: ReadObject;
      name: string;
      read: ObservedRead;
      cut: number;
      kind?: string;
      via?: string;
      reason?: Reason;
    }
  ) {
    const { owner, name, read } = at;
    const idKey = selection.find((field) => field.name === "id" && !field.fields)?.key;
    if (Array.isArray(value)) {
      const ids = value.map((item) => (object(item) && idKey ? item[idKey] : undefined));
      if (idKey && ids.every((id) => typeof id === "string"))
        this.add({ ...at, name: `${name}.@members`, value: ids.toSorted() });
      for (const [index, item] of value.entries())
        this.graph(item, selection, { ...at, name: `${name}[${index}]` });
      return;
    }
    if (!object(value)) {
      this.add({ owner, name, value, read, via: at.via, reason: at.reason });
      return;
    }
    const id = idKey ? value[idKey] : undefined;
    const child = this.child(owner, at.kind, id);
    if (
      !child &&
      !name &&
      typeof id === "string" &&
      (owner.kind === "pull" || owner.kind === "repository")
    )
      this.knownNodes.set(id, owner);
    const scalars = Object.fromEntries(
      selection
        .filter((field) => !field.fields && Object.hasOwn(value, field.key))
        .map((field) => [field.name, value[field.key]])
    );
    const reason = this.future(scalars, at.cut) ? "fields-not-recorded-at-cut" : at.reason;
    const self = child ?? owner;
    if (reason) read.unavailable ??= { kind: kindOf(self), reason };
    for (const field of selection) {
      if (!Object.hasOwn(value, field.key) || field.name === "statusCheckRollup") continue;
      const item = value[field.key];
      const args = field.arguments;
      if (
        field.name === "repository" &&
        typeof args?.owner === "string" &&
        typeof args.name === "string"
      ) {
        const repo = `${args.owner}/${args.name}`.toLowerCase();
        this.graph(item, field.fields ?? [], {
          ...at,
          owner: { kind: "repository", repository: repo },
          name: "",
          kind: undefined,
          via: undefined,
          reason,
        });
        continue;
      }
      if ((field.name === "pullRequest" || field.name === "issue") && args?.number !== undefined) {
        const pull = { repository: self.repository, kind: "pull", id: String(args.number) };
        this.graph(item, field.fields ?? [], {
          ...at,
          owner: pull,
          name: "",
          kind: undefined,
          via: undefined,
          reason,
        });
        continue;
      }
      if (field.name === "node" && typeof args?.id === "string") {
        const known = this.knownNodes.get(args.id);
        const kind =
          known?.kind ??
          (field.fields?.some(({ name: child }) => child === "isResolved") ? "thread" : "unknown");
        this.graph(item, field.fields ?? [], {
          ...at,
          owner: known ?? { kind, node: args.id },
          name: "",
          kind: undefined,
          via: undefined,
          reason,
        });
        continue;
      }
      const segment = args ? `${field.name}(${JSON.stringify(args)})` : field.name;
      const path = child ? segment : name ? `${name}.${segment}` : segment;
      const own = !child && !name && this.key(owner) === this.key(this.own);
      const kind = collectionOf(field.name) ?? (child ? undefined : at.kind);
      const next = {
        ...at,
        owner: self,
        name: path,
        kind,
        via: own && collectionOf(field.name) ? field.name : at.via,
        reason,
      };
      if (field.fields) this.graph(item, field.fields, next);
      else this.add({ owner: self, name: path, value: item, read, via: next.via, reason });
    }
  }

  private collect(read: ObservedRead, cut: number) {
    const api = githubApiRequest(read.argv);
    if (api?.endpoint === "graphql") {
      const body = api.input ? undefined : ghFieldBody(api);
      const operation = body && graphqlBody(body);
      if (operation?.kind !== "query" || !object(read.value)) return;
      this.graph(read.value.data, operation.fields, {
        owner: { kind: "unknown" },
        name: "",
        read,
        cut,
      });
      return;
    }
    if (read.argv[1] === "pr" && read.argv[2] === "view" && object(read.value)) {
      if (!ownView(read.argv, read.value, this.number)) return;
      if (typeof read.value.id === "string") this.knownNodes.set(read.value.id, this.own);
      const { statusCheckRollup: _checks, ...fields } = read.value;
      for (const [name, value] of Object.entries(fields))
        if (name !== "__proto__" && !Object.hasOwn(this.viewAnswers, name))
          this.viewAnswers[name] = value;
      this.visit(fields, { owner: this.own, name: "", read, cut });
      return;
    }
    if (api?.method !== "GET" || api.input) return;
    const endpoint = api.endpoint
      .replace(/^\//, "")
      .replace(/^repos\/\{owner\}\/\{repo\}(?=\/|$)/, `repos/${repository}`);
    const owner = restObject(endpoint);
    const sub = /^repos\/[^/]+\/[^/]+\/(pulls|issues)\/\d+(?:\/([a-z_]+))?(?:\?|$)/.exec(endpoint);
    if (owner.kind === "pull" && sub && !sub[2] && object(read.value)) {
      if (sub[1] === "pulls" && typeof read.value.node_id === "string")
        this.knownNodes.set(read.value.node_id, owner);
      this.visit(restPull(read.value, sub[1] === "pulls"), { owner, name: "", read, cut });
    } else if (owner.kind === "pull" && sub?.[2]) {
      // REST lists keep their own names, apart from the GraphQL collections.
      const kind = { comments: "comment", reviews: "review", labels: "label" }[sub[2]];
      this.visit(read.value, { owner, name: `rest:${sub[2]}`, read, cut, kind });
    } else this.visit(read.value, { owner, name: "", read, cut });
  }
}

/** Shared by discovery preparation and capture: changing eligibility cannot leave the prepass
 * preparing a different window from the one observationsAtCut actually asks for. */
export function observationWindow(turn: Turn) {
  const cut = time(turn.at);
  const turnWrite = firstTurnWrite(turn);
  const reads = eligibleReads(turn, cut, turnWrite);
  const until = Math.max(
    cut,
    ...reads.map((read) => time(read.outputAt ?? read.at)).filter(Number.isFinite)
  );
  return {
    reads,
    turnWrite,
    window: reads.length ? { from: turn.at, until: new Date(until).toISOString() } : undefined,
  };
}

/** The case turn's observations, with one recorded-write discovery over the time from the cut to
 * its last eligible read's result. */
export async function observationsAtCut(
  index: SearchIndex,
  facts: { turn: Turn; pull: { number: number }; head: string; sessionPath: string },
  pullNode?: string
) {
  const { turn, pull, head, sessionPath } = facts;
  const { reads, turnWrite, window } = observationWindow(turn);
  const discovery: WriteDiscovery = window
    ? await index.sources.recordedWrites(window)
    : { source: "configured-session-store-corpus", covered: true, reads: [], candidates: [] };
  return new CutObservations(
    turn,
    { number: pull.number, head },
    { reads, turnWrite },
    discovery,
    sessionPath,
    pullNode
  );
}
