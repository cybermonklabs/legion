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

function memo<K, V>(load: (key: K) => Promise<V>, limit = 24) {
  const cache = new Map<K, Promise<V>>();
  return (key: K) => {
    const existing = cache.get(key);
    if (existing) {
      cache.delete(key);
      cache.set(key, existing);
      return existing;
    }
    const pending = load(key);
    cache.set(key, pending);
    if (cache.size > limit) {
      const oldest = cache.keys().next();
      if (!oldest.done) cache.delete(oldest.value);
    }
    return pending;
  };
}

type Timeline = {
  event: string;
  created_at?: string;
  sha?: string;
  after_commit?: { sha: string };
  from?: string;
  committer?: { date?: string };
};

type PullDetails = Pull & {
  body: string | null;
  head: Pull["head"] & { repo?: { full_name?: string } | null };
};
type GitHubFormat = "object" | "pages" | "flattened" | "cached-pages" | "text";
export type GitHubAnswer<T> = { value: T } | { failure: { status: number; stderr: string } };
type TimedAnswer<T> = GitHubAnswer<T> & { at: string };
/** An item of GitHub's commit list: the `commit` object a branch answer holds. */
export type BranchCommit = { sha: string } & Record<string, unknown>;

export type CheckBlock = {
  id: string;
  type: string;
  attributes?: { name: string; value: string; kind: string }[];
};

export class SearchIndex {
  private readonly pulls = new Map<number, Pull>();
  private readonly openNumbers = new Set<number>();
  private page = 1;
  private oldest = Infinity;
  private exhausted = false;
  private sessionRead: Promise<void> = Promise.resolve();

  constructor(readonly sources: Sources) {}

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
      ({ event, created_at, sha, after_commit, committer }) => ({
        event,
        created_at,
        sha,
        after_commit: after_commit && { sha: after_commit.sha },
        committer: committer && { date: committer.date },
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
  readonly pull = memo((number: number) => this.sources.gh<PullDetails>(`pulls/${number}`));
  readonly pullNow = async (number: number) => {
    const { updated_at, body, head } = await this.pull(number);
    return { updated_at, body, headRepo: head?.repo?.full_name };
  };
  readonly verificationBlocks = memo((route: string) => this.sources.dispatch<CheckBlock[]>(route));

  private async readGitHubSnapshot(key: string): Promise<TimedAnswer<unknown>> {
    const [format, route = "", accept] = key.split("\0");
    const at = new Date().toISOString();
    try {
      let value: unknown;
      if (format === "text")
        value = await this.sources.githubRead(route, {
          headers: accept ? [`Accept: ${accept}`] : [],
        });
      else if (format === "pages") value = await this.sources.githubObjectPages(route);
      else if (format === "flattened")
        value = (await this.sources.githubObjectPages<unknown[]>(route)).flat();
      else if (format === "cached-pages") value = await this.sources.githubPages(route);
      else value = await this.sources.gh(route);
      return { at, value };
    } catch (error) {
      // githubRead has already used its retries. A missing compare representation
      // is a replayable refusal, not a reason to lose the rest of the search.
      if (format === "text" && error instanceof ReadFailure) {
        const { stderr } = error;
        const httpStatus = /\bHTTP ([45]\d\d)\b/.exec(stderr)?.[1];
        if (httpStatus?.startsWith("5") || githubStreamReset.test(stderr))
          return { at, failure: { status: httpStatus ? Number(httpStatus) : 502, stderr } };
      }
      const status =
        error instanceof Error && /\bHTTP (403|404|406|409|422)\b/.exec(error.message)?.[1];
      if (!status) throw error;
      return { at, failure: { status: Number(status), stderr: `gh: HTTP ${status}\n` } };
    }
  }

  private readonly policyReads = memo((key: string) => this.readGitHubSnapshot(key));
  private readonly headReads = memo((key: string) => this.readGitHubSnapshot(key));
  // A diff or patch can be large; keep one batch's worth of both.
  private readonly mediaReads = memo((key: string) => this.readGitHubSnapshot(key), 8);

  github<T>(route: string, format: GitHubFormat, accept = "") {
    const cache =
      format === "text"
        ? this.mediaReads
        : format === "object" || format === "flattened"
          ? this.policyReads
          : this.headReads;
    // The route, format and media type identify the wire shape selected by the caller.
    return cache(`${format}\0${route}\0${accept}`) as Promise<TimedAnswer<T>>;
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
  // The base branch's tip at the cut: its commit sha for the compare, and the whole item for the
  // branch answer, which GitHub serves with the tip at the time of the read.
  readonly baseAt = memo(async (key: string) => {
    const [base, cut] = key.split("\0");
    const commits = await this.sources.gh<BranchCommit[]>(
      `commits?sha=${encodeURIComponent(base ?? "")}&until=${encodeURIComponent(cut ?? "")}&per_page=1`
    );
    return commits[0];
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
