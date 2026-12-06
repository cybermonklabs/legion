import type { Handoff, HandoffSummary } from "@legion/contracts";
import type { Check } from "./own-work-search-model";
import {
  type Comment,
  githubStreamReset,
  type IssueComment,
  type Pull,
  ReadFailure,
  type Review,
  type Sources,
} from "./own-work-search-sources";

const pullPrefix = /^legion\/([A-Z][A-Z0-9]*-\d+)(?:-|$)/;
export const pullIssue = (pull: Pull) => pullPrefix.exec(pull.head.ref)?.[1];
export const historicalCheckPath = (issue: string) => `/api/v1/issues/${issue}/results`;
export const verificationBlocksPath = (issue: string) =>
  `/api/v1/issues/${issue}/artifacts/verification-md/blocks`;
export const verificationTextPath = (issue: string) =>
  `/api/v1/issues/${issue}/artifacts/verification-md/text`;
export const handoffListPath = (issue: string) => `/api/v1/issues/${issue}/handoffs`;
export const handoffPath = (id: string) => `/api/v1/handoffs/${id}`;
/** A branch's name as a path of GitHub's REST routes. */
export const branchPath = (branch: string) => branch.split("/").map(encodeURIComponent).join("/");

/** The pending loads of the newest `limit` keys: a key's callers share one load. */
function keyed<K, V>(limit = 24) {
  const cache = new Map<K, Promise<V>>();
  return (key: K, load: () => Promise<V>) => {
    const existing = cache.get(key);
    if (existing) {
      cache.delete(key);
      cache.set(key, existing);
      return existing;
    }
    const pending = load();
    cache.set(key, pending);
    if (cache.size > limit) {
      const oldest = cache.keys().next();
      if (!oldest.done) cache.delete(oldest.value);
    }
    return pending;
  };
}

function memo<K, V>(load: (key: K) => Promise<V>, limit = 24) {
  const cached = keyed<K, V>(limit);
  return (key: K) => cached(key, () => load(key));
}

/** Runs at most `limit` of the loads given it at once; a load past that waits, in the order given,
 * for one of them to settle. */
function bounded(limit: number) {
  let running = 0;
  const waiting: (() => void)[] = [];
  return async <T>(load: () => Promise<T>): Promise<T> => {
    if (running < limit) running++;
    else {
      const turn = Promise.withResolvers<void>();
      waiting.push(turn.resolve);
      await turn.promise;
    }
    try {
      return await load();
    } finally {
      // The slot passes straight to the next load waiting, if there is one.
      const next = waiting.shift();
      if (next) next();
      else running--;
    }
  };
}

export type Timeline = {
  event: string;
  created_at?: string;
  sha?: string;
  after_commit?: { sha: string };
  from?: string;
  committer?: { date?: string };
  dismissed_review?: { review_id?: number; state?: string };
};

/** A repository as a pull request names it, for its head and for its base. */
type PullRepo = { id: number; name: string; full_name: string; url: string };
export type PullDetails = Pull & {
  id: number;
  url: string;
  body: string | null;
  head: Pull["head"] & { repo?: PullRepo | null };
  base: Pull["base"] & { repo?: PullRepo | null };
};
export type GitHubAnswer<T> = { value: T } | { failure: { status: number; stderr: string } };
type GitHubReads = (
  key: string,
  load: () => Promise<GitHubAnswer<unknown>>
) => Promise<GitHubAnswer<unknown>>;
/** A rule of the rulesets that apply to a branch, as GitHub answers `rules/branches/<branch>`, with
 * whatever other fields GitHub gives it. */
export type Rule = { type: string; parameters?: unknown } & Record<string, unknown>;
/** GitHub's answer for a branch: its tip and its protection, as far as a case reads them, among
 * whatever other fields GitHub gives it. */
export type Protection = {
  commit?: unknown;
  protection?: { required_status_checks?: { checks?: unknown } };
} & Record<string, unknown>;
/** A base branch's policy as one read of it gave it, at `at`: GitHub's answers, or its refusals, to
 * the branch's rulesets (`rules/branches/<base>`, every page) and to the branch
 * (`branches/<base>`). The branch answer's commit, the branch's tip at the time of the read, holds
 * its sha alone: each case serves the branch's tip at its cut in its place. */
export type BasePolicy = {
  at: string;
  rules: GitHubAnswer<Rule[]>;
  branch: GitHubAnswer<Protection>;
};
/** An item of GitHub's commit list: the `commit` object a branch answer holds. */
export type BranchCommit = { sha: string } & Record<string, unknown>;
/** A change to a branch in GitHub's repository activity, with the commit it left the branch at. */
type BranchChange = { timestamp: string; activity_type: string; after: string };

export type CheckBlock = {
  id: string;
  type: string;
  attributes?: { name: string; value: string; kind: string }[];
};

/** The branch answer with its commit, the branch's tip at the time of the read, cut to its sha. */
function tipSha(branch: GitHubAnswer<Protection>): GitHubAnswer<Protection> {
  if (!("value" in branch)) return branch;
  const { commit } = branch.value;
  if (typeof commit !== "object" || commit === null || !("sha" in commit)) return branch;
  return { value: { ...branch.value, commit: { sha: commit.sha } } };
}

export class SearchIndex {
  private readonly pulls = new Map<number, Pull>();
  private readonly openNumbers = new Set<number>();
  private page = 1;
  private oldest = Infinity;
  private exhausted = false;
  private sessionRead: Promise<void> = Promise.resolve();
  /** Each base branch's policy, by branch: the record's entries this run was given, then the run's
   * one read of each other branch. */
  private readonly policies: Map<string, Promise<BasePolicy>>;

  /** `recordedPolicies` is the record's `## Base policy` section, whose answers the run serves for
   * each branch it holds. */
  constructor(
    readonly sources: Sources,
    readonly recordedPolicies: ReadonlyMap<string, BasePolicy> = new Map()
  ) {
    this.policies = new Map(
      [...recordedPolicies].map(([base, policy]) => [base, Promise.resolve(policy)])
    );
  }

  private indexPull({ number, html_url, updated_at, created_at, head, base }: Pull) {
    if (!this.pulls.has(number))
      this.pulls.set(number, {
        number,
        html_url,
        updated_at,
        created_at,
        head: { ref: head.ref, sha: head.sha },
        base: { ref: base.ref, sha: base.sha },
      });
  }

  async indexOpenPulls() {
    // Testing may leave GitHub's updated-time index unchanged.
    for (const pull of await this.sources.githubPages<Pull>("pulls?state=open&per_page=100")) {
      if (!pullIssue(pull)) continue;
      this.openNumbers.add(pull.number);
      this.indexPull(pull);
    }
  }

  async pullsInDay(day: { start: number; end: number }) {
    while (!this.exhausted && this.oldest >= day.start) {
      const items = await this.sources.gh<Pull[]>(
        `pulls?state=all&sort=updated&direction=desc&per_page=100&page=${this.page++}`
      );
      for (const pull of items) if (pullIssue(pull)) this.indexPull(pull);
      this.oldest = Math.min(...items.map((pull) => Date.parse(pull.updated_at)));
      this.exhausted = items.length < 100;
    }
    return [...this.pulls.values()].filter(
      (pull) =>
        (this.openNumbers.has(pull.number) || Date.parse(pull.updated_at) >= day.start) &&
        Date.parse(pull.created_at) < day.end
    );
  }

  readonly steps = memo((issue: string) => this.sources.steps(issue));
  readonly reviews = memo((number: number) =>
    this.sources.githubPages<Review>(`pulls/${number}/reviews?per_page=100`)
  );
  readonly comments = memo((number: number) =>
    this.sources.githubPages<Comment>(`pulls/${number}/comments?per_page=100`)
  );
  readonly timeline = memo(async (number: number) =>
    (await this.sources.githubPages<Timeline>(`issues/${number}/timeline?per_page=100`)).map(
      ({ event, created_at, sha, after_commit, committer, dismissed_review }) => ({
        event,
        created_at,
        sha,
        after_commit: after_commit && { sha: after_commit.sha },
        committer: committer && { date: committer.date },
        dismissed_review: dismissed_review && {
          review_id: dismissed_review.review_id,
          state: dismissed_review.state,
        },
      })
    )
  );
  // GitHub reports base_ref_changed in issue events, not in REST timeline.
  readonly issueEvents = memo((number: number) =>
    this.sources.githubPages<Timeline>(`issues/${number}/events?per_page=100`)
  );
  readonly issueComments = memo((number: number) =>
    this.sources.githubPages<IssueComment>(`issues/${number}/comments?per_page=100`)
  );
  // Each edit-history read starts its own `gh api graphql`. However many comments were edited
  // after the cut, and however many acts are read at once, at most 4 of these reads run.
  private readonly editReads = bounded(4);
  readonly reviewEdits = memo((number: number) =>
    this.editReads(() => this.sources.reviewEdits(number))
  );
  readonly commentEdits = memo((node: string) =>
    this.editReads(() => this.sources.commentEdits(node))
  );
  readonly reviewThreads = memo((number: number) =>
    this.editReads(() => this.sources.reviewThreads(number))
  );
  readonly pull = memo((number: number) => this.sources.gh<PullDetails>(`pulls/${number}`));
  readonly pullNow = async (number: number) => {
    const { updated_at, body, head } = await this.pull(number);
    return { updated_at, body, headRepo: head?.repo?.full_name };
  };
  readonly verificationBlocks = memo((route: string) => this.sources.dispatch<CheckBlock[]>(route));

  private readonly headReads: GitHubReads = keyed<string, GitHubAnswer<unknown>>();
  // A diff or patch can be large; keep one batch's worth of both.
  private readonly mediaReads: GitHubReads = keyed<string, GitHubAnswer<unknown>>(8);

  /** GitHub's answer to `read`. GitHub's refusal (HTTP 403, 404, 406, 409 or 422) is an answer,
   * which the case replays, and so is a media read's server error or reset stream. */
  private async answer<T>(read: () => Promise<T>, media = false): Promise<GitHubAnswer<T>> {
    try {
      return { value: await read() };
    } catch (error) {
      // githubRead has already used its retries. A missing compare representation
      // is a replayable refusal, not a reason to lose the rest of the search.
      if (media && error instanceof ReadFailure) {
        const { stderr } = error;
        const httpStatus = /\bHTTP ([45]\d\d)\b/.exec(stderr)?.[1];
        if (httpStatus?.startsWith("5") || githubStreamReset.test(stderr))
          return { failure: { status: httpStatus ? Number(httpStatus) : 502, stderr } };
      }
      const status =
        error instanceof Error && /\bHTTP (403|404|406|409|422)\b/.exec(error.message)?.[1];
      if (!status) throw error;
      return { failure: { status: Number(status), stderr: `gh: HTTP ${status}\n` } };
    }
  }

  /** GitHub's answer to `read`, read once for each key of `reads`; the key names the route and the
   * wire shape. */
  private once<T>(
    reads: GitHubReads,
    key: string,
    read: () => Promise<T>,
    media = false
  ): Promise<GitHubAnswer<T>> {
    // One key is one read, so its answer has that read's type.
    return reads(key, () => this.answer(read, media)) as Promise<GitHubAnswer<T>>;
  }

  /** The base branch's policy: the record's entry where the run was given one, else the run's one
   * read of the branch's rulesets (every page) and of the branch, made together from the time the
   * policy holds as `at`, and kept for the rest of the run, so that every case of the branch
   * serves that read. */
  basePolicy(base: string): Promise<BasePolicy> {
    const kept = this.policies.get(base);
    if (kept) return kept;
    const route = branchPath(base);
    const at = new Date().toISOString();
    const read = Promise.all([
      this.answer(async () =>
        (
          await this.sources.githubObjectPages<Rule[]>(`rules/branches/${route}?per_page=100`)
        ).flat()
      ),
      this.answer(() => this.sources.gh<Protection>(`branches/${route}`)),
    ]).then(([rules, branch]) => ({ at, rules, branch: tipSha(branch) }));
    this.policies.set(base, read);
    return read;
  }

  /** Every base branch's policy the run holds, by branch: the record's entries it was given and
   * each branch it read. A read that failed is left out. */
  async basePolicies(): Promise<Map<string, BasePolicy>> {
    const held = await Promise.allSettled(
      [...this.policies].map(async ([base, policy]) => [base, await policy] as const)
    );
    return new Map(held.flatMap((result) => (result.status === "fulfilled" ? [result.value] : [])));
  }

  // The historical branch tip and its REST commit route share the same immutable object read.
  private readonly commitObject = memo((sha: string) =>
    this.sources.gh<BranchCommit>(`commits/${sha}`)
  );

  /** One JSON answer, including a read in another repository named by its full REST path. */
  github<T>(route: string) {
    const commit = /^commits\/([0-9a-f]{40})$/.exec(route)?.[1];
    return this.once(this.headReads, `json\0${route}`, () =>
      commit ? (this.commitObject(commit) as Promise<T>) : this.sources.gh<T>(route)
    );
  }

  /** Every page as GitHub answers it, among the reads at a head. */
  githubObjectPages<T>(route: string) {
    return this.once(this.headReads, `pages\0${route}\0`, () =>
      this.sources.githubObjectPages<T>(route)
    );
  }

  /** The items of every page in one list, from the run's read cache, among the reads at a head. */
  githubPages<T>(route: string) {
    return this.once(this.headReads, `cached-pages\0${route}\0`, () =>
      this.sources.githubPages<T>(route)
    );
  }

  /** The text of one media type of the route. */
  githubMedia(route: string, accept: string) {
    return this.once(
      this.mediaReads,
      `text\0${route}\0${accept}`,
      () => this.sources.githubRead(route, { headers: [`Accept: ${accept}`] }),
      true
    );
  }
  readonly handoffs = memo((issue: string) =>
    this.sources.dispatch<HandoffSummary[] | null>(handoffListPath(issue))
  );
  readonly handoff = memo((id: string) => this.sources.dispatch<Handoff>(handoffPath(id)));
  // Keep only one full transcript read open even when several PRs are read together.
  readonly session = memo((id: string) => {
    const pending = this.sessionRead.then(() => this.sources.session(id));
    this.sessionRead = pending.then(
      () => undefined,
      () => undefined
    );
    return pending;
  }, 4);
  readonly compare = memo((range: string) => this.sources.compare(range));
  // Every change to the branch that GitHub's repository activity records, back to the branch's
  // creation: its creation, pushes, force pushes, merges and deletion.
  readonly activity = memo(async (branch: string) =>
    (
      await this.sources.githubPages<BranchChange>(
        `activity?ref=${encodeURIComponent(`refs/heads/${branch}`)}&per_page=100`
      )
    ).map(({ timestamp, activity_type, after }) => ({ timestamp, activity_type, after }))
  );
  // One commit, without its stats or files, as a branch answer's `commit` item holds it.
  private readonly branchCommit = memo(async (sha: string): Promise<BranchCommit> => {
    const { stats: _stats, files: _files, ...commit } = await this.commitObject(sha);
    return commit;
  });
  // The base branch's tip at the cut: its commit sha for the compare, and the whole item for the
  // branch answer, which GitHub serves with the tip at the time of the read. The tip is the commit
  // that the branch's newest change by the cut left it at. The branch's commit list, read now, does
  // not give it: a later merge into the branch can bring in a commit dated before the cut that was
  // not on the branch then. Undefined where the branch did not exist at the cut.
  readonly baseAt = memo(async (key: string): Promise<BranchCommit | undefined> => {
    const [base = "", cut = ""] = key.split("\0");
    const at = Date.parse(cut);
    let tip: BranchChange | undefined;
    let tipTime = -Infinity;
    // GitHub lists the newest change first: of two at one time, the first listed is the later.
    for (const change of await this.activity(base)) {
      const time = Date.parse(change.timestamp);
      if (time <= at && time > tipTime) {
        tip = change;
        tipTime = time;
      }
    }
    if (!tip || tip.activity_type === "branch_deletion") return undefined;
    return this.branchCommit(tip.after);
  });
  readonly issueAt = memo((key: string) => {
    const [issue, cut] = key.split("/");
    return this.sources.dispatch<{ resolved_repo?: string }>(
      `/api/v1/issues/${issue}?as_of=${encodeURIComponent(cut ?? "")}`
    );
  });
  readonly checksAt = memo(async (key: string) => {
    const [issue, cut] = key.split("/");
    const { checks } = await this.sources.dispatch<{ checks: Check[] }>(
      `${historicalCheckPath(issue ?? "")}?as_of=${encodeURIComponent(cut ?? "")}`
    );
    return checks ?? [];
  }, 8);
}
