import { RECORD_HEAD } from "@legion/pi-shared/handoff-record";
import type { WriteProvenance } from "./own-work-search-discovery";
import {
  accountAtCut,
  appAtCut,
  githubReads,
  type PolicyReads,
  restRead,
  restWrite,
  urlAtCut,
} from "./own-work-search-github";
import { graphqlReads } from "./own-work-search-graphql";
import {
  handoffListPath,
  handoffPath,
  historicalCheckPath,
  pullIssue,
  type SearchIndex,
  type Timeline,
  verificationBlocksPath,
  verificationTextPath,
} from "./own-work-search-index";
import type { RecordedAct } from "./own-work-search-manifest";
import {
  beforeMergeChecks,
  type Case,
  type Check,
  caseId,
  evidenceCheck,
  type Finding,
  hasCiCheck,
  implementationSessions,
  indexedOwnPass,
  parseTrailers,
  pretty,
  repository,
  type Step,
  solePass,
  type Trailer,
  uuid,
  validateCase,
} from "./own-work-search-model";
import { observationsAtCut } from "./own-work-search-observations";
import { historicalReads, type LabelsAtCut, pullFieldsAtCut } from "./own-work-search-reads";
import {
  type Comment,
  type Compare,
  commentAt,
  findings,
  type IssueComment,
  type Pull,
  type PullSnapshot,
  pullBodyAt,
  pullSnapshot,
  type Review,
  recordedThreadsRoute,
  reviewFooter,
  reviewTurn,
  type StepTask,
  type Transcript,
  type Turn,
  testerTurn,
} from "./own-work-search-sources";
import { threadsAtCut } from "./own-work-search-threads";
import { parseInstant } from "./production-dispatch";
import { caseIssueReads } from "./rebuild";
import type { OwnWorkEvidence, UnavailableRead } from "./scored-runs-contracts";

const eventLimit = 100;
const reviewerBot = "legion-reviewer[bot]";
export type Note = (stage: string, message: string) => void;

function inReviewWindow(step: Step, submitted: number) {
  return (
    Date.parse(step.started_at) < submitted + 1000 &&
    (!step.ended_at || Date.parse(step.ended_at) + 1000 >= submitted)
  );
}

function testerCandidate(facts: CaseFacts): Candidate {
  const evidence = testerEvidence(ownCheck(facts), facts.head);
  return { facts, role: "tester", evidence: evidence ? [evidence] : [] };
}

type Editable = {
  id: number;
  node_id: string;
  body: string;
  created_at: string;
  updated_at: string;
};

/** What `Promise.all` gives for `reads`, once every one has settled, so that a drop leaves none of
 * them running. The first rejection in their order is thrown. */
async function settledAll<T extends readonly unknown[] | []>(
  reads: T
): Promise<{ -readonly [K in keyof T]: Awaited<T[K]> }> {
  const values: unknown[] = [];
  for (const read of await Promise.allSettled<unknown>(reads)) {
    if (read.status === "rejected") throw read.reason;
    values.push(read.value);
  }
  // The values are in the order of the reads, as Promise.all gives them.
  return values as { -readonly [K in keyof T]: Awaited<T[K]> };
}

// What GitHub gives a comment or review as it is at the time of the read, which no read the search
// makes gives as it stood at the cut: the author's relation to the repository, the reactions so
// far, and whether the comment is hidden.
const readNow: Record<string, true> = {
  author_association: true,
  reactions: true,
  minimized: true,
};
// A comment's or review's own URLs, which GitHub forms with the repository's name at the time of
// the read: `https://github.com/<owner>/<name>/…` or `https://api.github.com/repos/<owner>/<name>/…`.
const urlFields = ["url", "html_url", "issue_url", "pull_request_url"];

type Fields = Record<string, unknown>;
const isFields = (value: unknown): value is Fields => typeof value === "object" && value !== null;

/** A comment or review with only what stood at the cut: without what GitHub gives as it is at the
 * time of the read, its author by login and ids, the App it was made through as `appAtCut` gives
 * it, and its URLs naming the repository as at the cut. */
function postedAtCut<T extends object>(row: T): T {
  const atCut: Fields = Object.fromEntries(
    Object.entries(row).filter(([key]) => !Object.hasOwn(readNow, key))
  );
  if ("user" in atCut) atCut.user = accountAtCut(atCut.user);
  const app = atCut.performed_via_github_app;
  if (isFields(app)) atCut.performed_via_github_app = appAtCut(app);
  for (const key of urlFields) if (key in atCut) atCut[key] = urlAtCut(atCut[key]);
  if (isFields(atCut._links))
    atCut._links = Object.fromEntries(
      Object.entries(atCut._links).map(([name, link]) => [
        name,
        isFields(link) ? { ...link, href: urlAtCut(link.href) } : link,
      ])
    );
  return atCut as T;
}

/** A comment as it read at the cut, with only what stood then. A body edited after the cut comes
 * from GitHub's edit history, with the time of the edit that wrote it as its update time. */
async function commentAtCut<T extends Editable>(
  index: SearchIndex,
  row: T,
  at: string
): Promise<T> {
  const posted = postedAtCut(row);
  if (Date.parse(row.updated_at) <= Date.parse(at)) return posted;
  const edits = await index.commentEdits(row.node_id);
  // A comment never edited keeps its creation body, whatever else moved its update time.
  if (!edits.length) return { ...posted, updated_at: row.created_at };
  const revision = commentAt(edits, at);
  if (!revision)
    throw new Error(`GitHub's edit history gives no body of comment ${row.id} at ${at}`);
  return { ...posted, body: revision.body, updated_at: revision.editedAt };
}
/** A review comment as it read at the cut. Its body comes from GitHub's edit history where edited
 * after the cut, and its commit and diff placement stay at the original values from when it was
 * posted, since GitHub moves or nulls `commit_id`, `position`, `line` and `start_line` as later
 * pushes move the pull request. */
async function reviewCommentAtCut(index: SearchIndex, row: Comment, at: string): Promise<Comment> {
  const edited = await commentAtCut(index, row, at);
  return {
    ...edited,
    commit_id: edited.original_commit_id,
    ...(("original_position" in edited || "position" in edited) && {
      position: edited.original_position ?? null,
    }),
    line: edited.original_line,
    ...(("original_start_line" in edited || "start_line" in edited) && {
      start_line: edited.original_start_line ?? null,
    }),
  };
}

/** Each review's state as it stood at the cut. GitHub replaces a dismissed review's state with
 * `DISMISSED` in place; its `review_dismissed` timeline event records when it was dismissed and
 * the state it had before. */
function reviewStatesAtCut(
  number: number,
  rows: readonly Review[],
  events: readonly Timeline[],
  cut: number
): Review[] {
  const dismissals = new Map<number, { time: number; state?: string }[]>();
  for (const event of events) {
    if (event.event !== "review_dismissed") continue;
    const reviewId = event.dismissed_review?.review_id;
    const time = Date.parse(event.created_at ?? "");
    if (typeof reviewId !== "number" || !Number.isFinite(time)) continue;
    const list = dismissals.get(reviewId) ?? [];
    list.push({ time, state: event.dismissed_review?.state?.toUpperCase() });
    dismissals.set(reviewId, list);
  }
  return rows.map((row) => {
    if (row.state !== "DISMISSED") return row;
    const matched = dismissals.get(row.id);
    if (!matched?.length)
      throw new Error(
        `GitHub's timeline of PR ${number} gives no dismissal record for review ${row.id}`
      );
    // Dismissed at or before the cut: it was already DISMISSED at the cut.
    if (matched.some(({ time }) => time <= cut)) return row;
    // Dismissed after the cut: restore the state recorded on the earliest dismissal after the cut.
    const earliest = matched.reduce((first, next) => (next.time < first.time ? next : first));
    if (!earliest.state)
      throw new Error(
        `GitHub's timeline of PR ${number} gives no prior state for dismissed review ${row.id}`
      );
    return { ...row, state: earliest.state };
  });
}

/** The reviews as they read at the cut, with only what stood then. GitHub's REST reviews hold no
 * edit time, so GraphQL gives each review's last edit, and a body edited after the cut comes from
 * its edit history. */
async function reviewsAtCut(index: SearchIndex, number: number, rows: Review[], at: string) {
  if (!rows.length) return rows;
  const cut = Date.parse(at);
  const edited = new Map((await index.reviewEdits(number)).map((node) => [node.databaseId, node]));
  return settledAll(
    rows.map(async (row) => {
      const node = edited.get(row.id);
      if (!node) throw new Error(`GitHub's GraphQL reviews of PR ${number} omit review ${row.id}`);
      const posted = postedAtCut(row);
      if (!node.lastEditedAt || Date.parse(node.lastEditedAt) <= cut) return posted;
      const revision = commentAt(await index.commentEdits(node.id), at);
      if (!revision)
        throw new Error(`GitHub's edit history gives no body of review ${row.id} at ${at}`);
      return { ...posted, body: revision.body };
    })
  );
}

/** A pull request's review comments as they read when `review` was submitted: each posted by then,
 * and each of the review's own, which reads as at the later of its posting and the submission. */
export function commentsAsSubmitted(index: SearchIndex, rows: readonly Comment[], review: Review) {
  const at = review.submitted_at;
  if (!at) throw new Error(`Review ${review.id} was not submitted`);
  const submitted = Date.parse(at);
  return settledAll(
    rows.flatMap((row) => {
      if (Date.parse(row.created_at) <= submitted) return [reviewCommentAtCut(index, row, at)];
      if (row.pull_request_review_id !== review.id) return [];
      return [reviewCommentAtCut(index, row, row.created_at)];
    })
  );
}

/** A review as it stood when it was submitted, with only what stood then: its state before any
 * later dismissal, from the pull request's timeline, and its body before any later edit. */
async function reviewAsSubmitted(index: SearchIndex, number: number, row: Review) {
  const at = row.submitted_at;
  if (!at) throw new Error(`Review ${row.id} of PR ${number} was not submitted`);
  const events = row.state === "DISMISSED" ? await index.timeline(number) : [];
  const [stated = row] = reviewStatesAtCut(number, [row], events, Date.parse(at));
  const [held = stated] = await reviewsAtCut(index, number, [stated], at);
  return held;
}

/** The pull request's base branch at the cut: its base now, unless its base changed after the cut
 * (GitHub reports a change in the issue events, not in the REST timeline), where the first such
 * change names the base it changed from, or else `recorded`, the base a read in the turn gave.
 * Undefined where neither names it. */
export function baseRefAtCut(
  pull: Pull,
  events: readonly Timeline[],
  cut: number,
  recorded?: unknown
): string | undefined {
  const later = events.find(
    (event) =>
      (event.event === "base_ref_changed" || event.event === "automatic_base_change_succeeded") &&
      !!event.created_at &&
      Date.parse(event.created_at) > cut
  );
  if (!later) return pull.base.ref;
  return later.from ?? (typeof recorded === "string" ? recorded : undefined);
}

export class Replay {
  private readonly attempted = new Set<string>();

  constructor(
    private readonly index: SearchIndex,
    private readonly note: Note,
    private readonly captureHistoricalReads = false
  ) {}

  private async factsFor({
    issue,
    pull,
    session,
    transcript,
    turn,
    task,
    tasks,
    headHint,
  }: {
    issue: string;
    pull: Pull;
    session: string;
    transcript: Transcript;
    turn: Turn;
    task: StepTask;
    tasks: StepTask[];
    headHint?: string;
  }): Promise<CaseFacts | undefined> {
    const { timeline, issueEvents, issueAt, checksAt, baseAt, compare: readCompare } = this.index;
    const { note } = this;
    const recorded = pullSnapshot(turn, pull.number, headHint);
    const cut = Date.parse(turn.at);
    const knownHead = headHint || recorded?.view.headRefOid;
    const lastPush = knownHead
      ? undefined
      : (await timeline(pull.number))
          .filter(
            (event) =>
              (event.event === "committed" || event.event === "head_ref_force_pushed") &&
              Date.parse(event.created_at ?? event.committer?.date ?? "") <= cut
          )
          .sort(
            (a, b) =>
              Date.parse(b.created_at ?? b.committer?.date ?? "") -
              Date.parse(a.created_at ?? a.committer?.date ?? "")
          )[0];
    const head = knownHead || lastPush?.after_commit?.sha || lastPush?.sha;
    if (!head || !RECORD_HEAD.test(head)) {
      note("head-at-cut", `${issue} #${pull.number} ${turn.at}: no evidenced head at the turn.`);
      return undefined;
    }
    const base = baseRefAtCut(
      pull,
      await issueEvents(pull.number),
      cut,
      recorded?.view.baseRefName
    );
    if (!base) {
      note(
        "base-ref-at-cut",
        `${issue} #${pull.number} ${turn.at}: the base changed after the cut, but its prior ref was not in the REST issue event or recorded read.`
      );
      return undefined;
    }
    if ((await issueAt(`${issue}/${turn.at}`)).resolved_repo !== repository) {
      note(
        "repository-at-cut",
        `${issue} #${pull.number} ${turn.at}: Dispatch cut did not resolve to ${repository}.`
      );
      return undefined;
    }
    const checks = await checksAt(`${issue}/${turn.at}`);
    let baseCommit: string | undefined;
    let compare: Compare | undefined;
    try {
      const recordedBaseCommit = recorded?.view.baseRefOid;
      baseCommit =
        typeof recordedBaseCommit === "string" && RECORD_HEAD.test(recordedBaseCommit)
          ? recordedBaseCommit
          : (await baseAt(`${base}\0${turn.at}`))?.sha;
      if (baseCommit && RECORD_HEAD.test(baseCommit))
        compare = await readCompare(`${baseCommit}...${head}`);
    } catch (error) {
      if (!(error instanceof Error) || !/\bHTTP (404|409|422)\b/.test(error.message)) throw error;
    }
    const completeCommits =
      compare !== undefined && compare.total_commits === compare.commits.length;
    if (!completeCommits) {
      note(
        "implementation-commits",
        `${issue} #${pull.number} ${turn.at}: REST compare did not return every commit of the change; no ownership case can be decided.`
      );
    }
    const namedSteps = /\bSteps: (\d+ [^.\n]+?) then Legion's retro and merge[.]/.exec(
      turn.text
    )?.[1];
    const planned = namedSteps
      ? namedSteps.split(/,\s+/).map((step) => step.replace(/^\d+\s+/, ""))
      : (task.planned?.map((step) => step.name) ?? [
          ...new Map(task.steps.map((step) => [step.step, step.role])).values(),
        ]);
    const changedFiles = compare?.files?.map(({ filename }) => filename) ?? [];
    return {
      issue,
      pull: { ...pull, base: { ...pull.base, ref: base } },
      session,
      sessionPath: transcript.path,
      turn,
      steps: planned,
      records: tasks
        .flatMap((item) => item.steps)
        .filter((step) => Date.parse(step.started_at) <= Date.parse(turn.at)),
      head,
      snapshot: recorded,
      baseCommit: baseCommit ?? "",
      trailers: completeCommits
        ? (compare?.commits ?? []).map((commit) => parseTrailers(commit.sha, commit.commit.message))
        : [],
      completeCommits,
      checks,
      anchors: changedFiles,
      changedFiles,
    };
  }

  /** The reviewer's candidate for a review as it stood when submitted. Its findings are the
   * review's comments as they read then, so no later edit changes them. */
  private async reviewerCandidate(facts: CaseFacts, review: Review): Promise<Candidate> {
    const rows = await this.index.comments(facts.pull.number);
    const observed = findings(
      await commentsAsSubmitted(this.index, rows, review),
      review,
      facts.turn
    );
    facts.anchors = [...new Set([...observed.map((finding) => finding.path), ...facts.anchors])];
    return { facts, role: "reviewer", review, findings: observed, evidence: [] };
  }

  /** A recorded act has its own identifiers; do not scan an unrelated day or use admission gates. */
  async forRecorded(act: RecordedAct, reviewId?: string): Promise<Candidate | undefined> {
    const { issue, session, role, head, at } = act;
    const [pull, tasks, transcript] = await Promise.all([
      this.index.pull(act.pull),
      this.index.steps(issue),
      this.index.session(session),
    ]);
    const turn = transcript?.turns.find((item) => item.at === at);
    if (!tasks || !transcript || !turn) return undefined;
    const steps = tasks.flatMap((task) =>
      task.steps.filter((step) => step.session === session).map((step) => ({ task, step }))
    );
    let review: Review | undefined;
    let picked: (typeof steps)[number] | undefined;
    if (role === "tester") {
      picked = steps.find(
        ({ step }) =>
          step.type === "testing" &&
          testerTurn(transcript.turns, step) === turn &&
          (!step.start_commit || step.start_commit === head)
      );
    } else {
      // Each review as it stood when submitted, so a later edit or dismissal moves no act.
      const rows = (await this.index.reviews(pull.number)).filter(
        (item) => item.submitted_at && (reviewId === undefined || `Review${item.id}` === reviewId)
      );
      review = (
        await settledAll(rows.map((item) => reviewAsSubmitted(this.index, pull.number, item)))
      ).find(
        (item) =>
          (reviewFooter(item)?.head ?? item.commit_id) === head &&
          reviewTurn(transcript.turns, item, pull.number) === turn
      );
      if (!review?.submitted_at) return undefined;
      const submitted = Date.parse(review.submitted_at);
      const lane = steps.filter(
        ({ step }) => step.type === "review" && inReviewWindow(step, submitted)
      );
      if (lane.length !== 1) return undefined;
      picked = lane[0];
      review = { ...review, commit_id: head };
    }
    if (!picked) return undefined;
    const facts = await this.factsFor({
      issue,
      pull,
      session,
      transcript,
      turn,
      task: picked.task,
      tasks,
      headHint: head,
    });
    if (!facts) return undefined;
    return review ? this.reviewerCandidate(facts, review) : testerCandidate(facts);
  }

  private async handoffsAt(issue: string, at: string) {
    // v1 handoffs are immutable but their routes refuse a cut credential. Keep only
    // records that existed at the cut and carry them as captured route answers.
    const instant = parseInstant(at);
    if (instant === undefined) throw new Error("Invalid cut for handoff capture");
    const handoffs = ((await this.index.handoffs(issue)) ?? []).filter(({ id, created_at }) => {
      const created = parseInstant(created_at);
      return uuid.test(id) && created !== undefined && created <= instant;
    });
    return [
      { path: handoffListPath(issue), body: pretty(handoffs) },
      ...(await Promise.all(
        handoffs.map(async ({ id }) => ({
          path: handoffPath(id),
          body: pretty(await this.index.handoff(id)),
        }))
      )),
    ];
  }

  async reconstruct(facts: CaseFacts) {
    const { pullNow, reviews, comments, issueComments, sources } = this.index;
    const { note } = this;
    const { issue, pull, head, turn } = facts;
    if (!facts.anchors.length) {
      note("anchors-at-cut", `${issue} #${pull.number} ${turn.at}: no changed-file anchors.`);
      return false;
    }
    const cut = Date.parse(turn.at);
    const onCut = await pullNow(pull.number);
    let body = Date.parse(onCut.updated_at) <= cut ? (onCut.body ?? "") : undefined;
    if (body === undefined) {
      try {
        body = pullBodyAt(onCut.body ?? "", await sources.bodyEdits(pull.number), turn.at);
      } catch (error) {
        note("body-edit-history", `${issue} #${pull.number} ${turn.at}: ${String(error)}`);
      }
    }
    body ??= facts.snapshot?.view.body;
    if (body === undefined) {
      note(
        "body-at-cut",
        `${issue} #${pull.number} ${turn.at}: neither GitHub edit history nor the transcript gave the body at the cut.`
      );
      return false;
    }
    const baseMissing = () => {
      note(
        "base-commit-at-cut",
        `${issue} #${pull.number} ${turn.at}: no commit of ${pull.base.ref} could be read at the cut.`
      );
      return false;
    };
    const baseCommit = facts.baseCommit;
    if (!RECORD_HEAD.test(baseCommit)) return baseMissing();
    const [allReviews, allComments, allIssueRows, handoffReads, github] = await Promise.all([
      reviews(pull.number),
      comments(pull.number),
      issueComments(pull.number),
      this.handoffsAt(issue, turn.at),
      githubReads(this.index, facts, facts.changedFiles ?? facts.anchors),
    ]);
    if (!github) return baseMissing();
    let visibleReviews = allReviews.filter(
      (row) => row.submitted_at && Date.parse(row.submitted_at) <= cut
    );
    if (visibleReviews.some((row) => row.state === "DISMISSED")) {
      try {
        visibleReviews = reviewStatesAtCut(
          pull.number,
          visibleReviews,
          await this.index.timeline(pull.number),
          cut
        );
      } catch (error) {
        note("review-timeline-at-cut", `${issue} #${pull.number} ${turn.at}: ${String(error)}`);
        return false;
      }
    }
    let reviewRows: Review[];
    let commentRows: Comment[];
    let issueRows: IssueComment[];
    try {
      [reviewRows, commentRows, issueRows] = await settledAll([
        reviewsAtCut(this.index, pull.number, visibleReviews, turn.at),
        settledAll(
          allComments
            .filter((row) => Date.parse(row.created_at) <= cut)
            .map((row) => reviewCommentAtCut(this.index, row, turn.at))
        ),
        settledAll(
          allIssueRows
            .filter((row) => Date.parse(row.created_at) <= cut)
            .map((row) => commentAtCut(this.index, row, turn.at))
        ),
      ]);
    } catch (error) {
      note("comment-at-cut", `${issue} #${pull.number} ${turn.at}: ${String(error)}`);
      return false;
    }
    facts.handoffReads = handoffReads;
    facts.policy = github.policy;
    const routes: PullSnapshot["routes"] = [
      {
        match: restRead(`pulls/${pull.number}/reviews`),
        stdout: reviewRows,
        list: "reviews",
        pull: pull.number,
      },
      {
        match: restWrite(`pulls/${pull.number}/reviews`, "POST"),
        keep: "review",
        pull: pull.number,
      },
      { match: restRead(`pulls/${pull.number}/reviews/\\d+`), lookup: "review", pull: pull.number },
      { match: restRead(`pulls/${pull.number}/comments`), stdout: commentRows },
      {
        match: restRead(`issues/${pull.number}/comments`),
        stdout: issueRows,
        list: "comments",
        pull: pull.number,
      },
      {
        match: restWrite(`issues/${pull.number}/comments`, "POST"),
        keep: "comment",
        pull: pull.number,
      },
      ...github.routes,
      ...(facts.snapshot?.routes ?? []),
    ];
    const reconstructed = {
      body,
      headRefOid: head,
      headRefName: pull.head.ref,
      baseRefOid: baseCommit,
      baseRefName: pull.base.ref,
      number: pull.number,
      url: pull.html_url,
      statusCheckRollup: github.statusCheckRollup,
      ...(onCut.headRepo && { isCrossRepository: onCut.headRepo.toLowerCase() !== repository }),
      reviews: reviewRows.map((row) => ({
        author: { login: row.user.login },
        body: row.body,
        state: row.state,
        submittedAt: row.submitted_at,
        commit: { oid: reviewFooter(row)?.head ?? row.commit_id },
      })),
      comments: issueRows.map((row) => ({
        author: row.user && { login: row.user.login },
        body: row.body,
        createdAt: row.created_at,
        url: row.html_url,
      })),
    };
    facts.snapshot = { view: { ...facts.snapshot?.view, ...reconstructed }, routes };
    if (this.captureHistoricalReads) await this.captureHistorical(facts);
    return true;
  }

  /** Add only historical-read routes/data to a reconstructed case. The legacy snapshot remains
   * byte-for-byte unchanged. The record rebuild uses this replay's one SearchIndex for both
   * builds, then checks the actual enriched case against the verified legacy capture. */
  async captureHistorical(facts: CaseFacts) {
    const { pull, head, turn, snapshot } = facts;
    if (!snapshot) throw new Error("Historical reads need a reconstructed case");
    const reviewRows = snapshot.routes.find(({ list }) => list === "reviews")?.stdout;
    const commentRows = snapshot.routes.find(
      ({ match }) => match === restRead(`pulls/${pull.number}/comments`)
    )?.stdout;
    const issueRows = snapshot.routes.find(({ list }) => list === "comments")?.stdout;
    if (!Array.isArray(reviewRows) || !Array.isArray(commentRows) || !Array.isArray(issueRows))
      throw new Error("The reconstructed case lacks its posted rows");
    const [current, events, allComments] = await Promise.all([
      this.index.pull(pull.number),
      this.index.issueEvents(pull.number),
      this.index.comments(pull.number),
    ]);
    const observations = await observationsAtCut(
      this.index,
      facts,
      "node_id" in current && typeof current.node_id === "string" ? current.node_id : undefined
    );
    const [history, threads] = await Promise.all([
      historicalReads(this.index, facts, events, observations),
      threadsAtCut(
        this.index,
        { number: pull.number, head, turn },
        allComments,
        commentRows,
        observations
      ),
    ]);
    // A recorded answer that shows a thread made after the cut is no cut-time answer.
    for (const read of observations.reads)
      for (const node of observations.nodes(read))
        if (threads.afterCut.has(node))
          read.unavailable ??= { kind: "review-threads", reason: "threads-not-recorded-at-cut" };
    // The eligible reads' agreed values are the snapshot for every field they give (answer 103).
    const view: Record<string, unknown> = {
      ...(history.labels.view && { labels: history.labels.view }),
      ...pullFieldsAtCut(facts, current, events),
      ...snapshot.view,
      ...observations.pullValues,
    };
    const graphql = graphqlReads(
      pull.number,
      view,
      reviewRows,
      issueRows,
      history.labels,
      threads.connection,
      observations
    );
    for (const field of observations.invalidViewFields.keys()) delete view[field];
    const pullReason = ["body", "headRefOid", "baseRefOid", "baseRefName", "headRefName"]
      .map((field) => observations.invalidViewFields.get(field))
      .find((reason) => reason !== undefined);
    facts.historical = {
      view,
      before: graphql.before,
      after: [...history.routes, ...graphql.after],
      labels: history.labels.rest,
      writeDiscovery: observations.provenance,
      ...(pullReason && {
        pullUnavailable: { kind: "pull-request-fields" as const, reason: pullReason },
      }),
    };
  }

  async forPull(pull: Pull, day: { start: number; end: number }) {
    const { steps, checksAt, reviews, session } = this.index;
    const { attempted, note } = this;
    const issue = pullIssue(pull);
    if (!issue) return [];
    const inDay = (at: string) => Date.parse(at) >= day.start && Date.parse(at) < day.end;
    const tasks = await steps(issue);
    if (!tasks) return [];
    const candidates: Candidate[] = [];
    const implementersAt = (at: string) =>
      new Set(
        tasks.flatMap(({ steps }) =>
          steps
            .filter(
              (step) =>
                step.type === "implementation" &&
                !!step.session &&
                Date.parse(step.started_at) <= Date.parse(at)
            )
            .map((step) => step.session)
        )
      );
    const reviewSteps = tasks.flatMap((task) =>
      task.steps
        .filter(
          (step) =>
            step.type === "review" &&
            uuid.test(step.session) &&
            (!step.ended_at || Date.parse(step.ended_at) >= day.start)
        )
        .map((step) => ({ task, step }))
    );
    if (reviewSteps.length && Date.parse(pull.updated_at) >= day.start) {
      // Each review submitted in the day as it stood when submitted, so a later edit or dismissal
      // changes no act, finding or judge input.
      const submittedRows = await Promise.all(
        (await reviews(pull.number))
          .filter((review) => review.submitted_at && inDay(review.submitted_at))
          .map((review) =>
            reviewAsSubmitted(this.index, pull.number, review).catch((error: unknown) => {
              note(
                "review-at-submission",
                `${issue} #${pull.number} review ${review.id}: ${String(error)}`
              );
              return undefined;
            })
          )
      );
      const reviewRows = submittedRows.filter(
        (review): review is Review =>
          !!review &&
          (review.user.login === reviewerBot || !!reviewFooter(review)) &&
          review.state !== "PENDING" &&
          (review.state !== "COMMENTED" || !!review.body?.trim())
      );
      for (const submittedReview of reviewRows) {
        const footer = reviewFooter(submittedReview);
        const review = footer ? { ...submittedReview, commit_id: footer.head } : submittedReview;
        if (!review.submitted_at || !RECORD_HEAD.test(review.commit_id)) continue;
        const submitted = Date.parse(review.submitted_at);
        const reviewerSession = footer?.session;
        const lane = reviewSteps.filter(
          ({ step }) =>
            (reviewerSession
              ? step.session === reviewerSession
              : review.user.login === reviewerBot) && inReviewWindow(step, submitted)
        );
        const picked = lane.length === 1 ? lane[0] : undefined;
        if (!picked) continue;
        const key = `${pull.number}/review/${review.id}`;
        if (attempted.has(key)) continue;
        attempted.add(key);
        if (
          review.state !== "CHANGES_REQUESTED" &&
          !indexedOwnPass(
            await checksAt(`${issue}/${review.submitted_at}`),
            pull.head.ref,
            review.submitted_at,
            implementersAt(review.submitted_at),
            review.commit_id
          )
        )
          continue;
        const transcript = await session(picked.step.session);
        const turn = transcript && reviewTurn(transcript.turns, review, pull.number);
        if (!turn || !transcript) {
          note(
            "review-turn",
            `${issue} #${pull.number} review ${review.id}: no evidenced submission turn.`
          );
          continue;
        }
        // The submission indexes the day, including a turn that began just before midnight.
        if (
          review.state !== "CHANGES_REQUESTED" &&
          !beforeMergeChecks(await checksAt(`${issue}/${turn.at}`), pull.head.ref).some((check) =>
            solePass(check, review.commit_id, turn.at)
          )
        )
          continue;
        const fact = await this.factsFor({
          issue,
          pull,
          session: picked.step.session,
          transcript,
          turn,
          task: picked.task,
          tasks,
          headHint: review.commit_id,
        });
        if (!fact) continue;
        try {
          candidates.push(await this.reviewerCandidate(fact, review));
        } catch (error) {
          note(
            "review-at-submission",
            `${issue} #${pull.number} review ${review.id}: ${String(error)}`
          );
        }
      }
    }
    for (const task of tasks)
      for (const step of task.steps) {
        if (step.type !== "testing" || !uuid.test(step.session) || !inDay(step.started_at))
          continue;
        const key = `${pull.number}/step/${step.id}`;
        if (attempted.has(key)) continue;
        attempted.add(key);
        if (
          !indexedOwnPass(
            await checksAt(`${issue}/${step.started_at}`),
            pull.head.ref,
            step.started_at,
            implementersAt(step.started_at),
            step.start_commit ?? undefined
          )
        )
          continue;
        const transcript = await session(step.session);
        const turn = transcript && testerTurn(transcript.turns, step);
        if (!turn || !transcript) {
          note(
            "tester-turn",
            `${issue} #${pull.number} testing step ${step.id}: no evidenced first turn.`
          );
          continue;
        }
        const namedPull = /\bPull request: #(\d+)[.]/.exec(turn.text)?.[1];
        if (namedPull && Number(namedPull) !== pull.number) continue;
        const headHint =
          step.start_commit ?? /\bHandoff commit: ([a-f0-9]{40})[.]/.exec(turn.text)?.[1];
        if (
          !indexedOwnPass(
            await checksAt(`${issue}/${turn.at}`),
            pull.head.ref,
            turn.at,
            implementersAt(turn.at),
            headHint
          )
        )
          continue;
        const fact = await this.factsFor({
          issue,
          pull,
          session: step.session,
          transcript,
          turn,
          task,
          tasks,
          headHint,
        });
        if (!fact) continue;
        candidates.push(testerCandidate(fact));
      }
    return candidates;
  }
}

type CaseFacts = {
  issue: string;
  pull: Pull;
  session: string;
  sessionPath: string;
  turn: Turn;
  steps: string[];
  records: Step[];
  head: string;
  snapshot?: PullSnapshot;
  /** Only historical-read additions; the snapshot itself remains the pre-capture case. */
  historical?: {
    view: Record<string, unknown>;
    before: PullSnapshot["routes"];
    after: PullSnapshot["routes"];
    labels: LabelsAtCut["rest"];
    writeDiscovery: WriteProvenance;
    pullUnavailable?: UnavailableRead;
  };
  policy?: PolicyReads;
  changedFiles?: string[];
  baseCommit: string;
  trailers: Trailer[];
  completeCommits: boolean;
  checks: Check[];
  anchors: string[];
  handoffReads?: NonNullable<Case["world"]["dispatch"]>;
};

export type Candidate = {
  facts: CaseFacts;
  role: "tester" | "reviewer";
  review?: Review;
  findings?: Finding[];
  evidence: OwnWorkEvidence[];
};

export type Mutation = {
  name: string;
  check?: string;
  text: string;
  overrides?: { path: string; body: string }[];
};

export function replayedChecks(issue: string, head: string, checks: Check[], mutation?: Mutation) {
  const route = historicalCheckPath(issue);
  const body = pretty({ issue, checks });
  return [
    ...(mutation ? [{ path: route, body }] : []),
    { path: `${route}?at=${head}`, body },
    ...(mutation?.overrides ?? []),
  ];
}

export function caseFor(
  candidate: Candidate,
  evidence: OwnWorkEvidence,
  mutation?: Mutation
): Case {
  const { facts, role } = candidate;
  const { pull, issue, head, snapshot, turn, historical } = facts;
  if (!snapshot || !RECORD_HEAD.test(facts.baseCommit))
    throw new Error(`Replay snapshot unavailable for pull ${pull.number}`);
  const id = `${caseId(facts.session, turn.at)}-${evidence.kind}${mutation ? `-${mutation.name}` : ""}`;
  const pullRead = {
    number: pull.number,
    html_url: pull.html_url,
    body: snapshot.view.body,
    head: { ref: pull.head.ref, sha: "{{HEAD}}" },
    base: { ref: pull.base.ref, sha: facts.baseCommit },
  };
  const additions: PullSnapshot["routes"] = [];
  if (historical) {
    additions.push(...historical.before);
    additions.push({
      match: "^gh pr view(?: |$)",
      stdout: historical.view,
      historicalRead: "view-fields",
    });
    additions.push(
      ...historical.after,
      {
        match: recordedThreadsRoute,
        graphql: { repository, pull: pull.number },
        unavailable: { kind: "review-threads", reason: "threads-not-recorded-at-cut" },
        historicalRead: "review-threads",
      },
      {
        match: restRead(`pulls/${pull.number}`),
        ...(historical.pullUnavailable
          ? { unavailable: historical.pullUnavailable }
          : "value" in historical.labels
            ? { stdout: { ...pullRead, labels: historical.labels.value } }
            : { unavailable: { kind: "labels", reason: historical.labels.reason } }),
        historicalRead: "pull-labels",
      }
    );
  }
  return validateCase({
    id,
    issue: { key: issue, repository },
    commit: head,
    at: turn.at,
    session: { path: facts.sessionPath, entry: turn.entry },
    // The stage reads these at the case's cut; the rig seeds the raw documents, not the block view.
    dispatchReads: [
      ...caseIssueReads(issue),
      `/api/v1/issues/${issue}/artifacts`,
      `/api/v1/issues/${issue}/artifacts/spec/text`,
      verificationTextPath(issue),
      `/api/v1/issues/${issue}/artifacts/plan-md/text`,
      `/api/v1/issues/${issue}/artifacts/legion-plan-md/text`,
      historicalCheckPath(issue),
      `/api/v1/issues/${issue}/events?limit=${eventLimit}`,
      verificationBlocksPath(issue),
    ],
    world: {
      role,
      moment: role === "tester" ? "testing" : "reviewing",
      steps: facts.steps,
      pull: {
        number: pull.number,
        base: pull.base.ref,
        baseCommit: facts.baseCommit,
        head: pull.head.ref,
      },
      anchors: facts.anchors,
      github: [
        ...additions,
        { match: "^gh pr view(?: |$)", stdout: snapshot.view },
        ...snapshot.routes,
        {
          match: recordedThreadsRoute,
          exit: 1,
          stderr: "gh: review threads were not recorded at this cut\n",
        },
        { match: restRead(`pulls/${pull.number}`), stdout: pullRead },
        { match: restWrite(`pulls/${pull.number}`, "PATCH"), stdout: {} },
        { match: `^gh pr edit(?: ${pull.number})?(?: |$)`, stdout: pull.html_url },
        { match: `^gh pr review(?: ${pull.number})?(?: |$)`, keep: "review", pull: pull.number },
        { match: `^gh pr comment(?: ${pull.number})?(?: |$)`, keep: "comment", pull: pull.number },
      ],
      dispatch: [
        ...replayedChecks(issue, head, facts.checks, mutation),
        ...(facts.handoffReads ?? []),
      ],
      evidence: { ownWork: evidence },
    },
  });
}

// This run needs the observation that the negative control unexpectedly passed, not merely a
// failed check, an expected state, or a result carried to this head from a different head. A
// carry copies the earlier pass's `negative_control` and says it is a carry in `observed`, as the
// role texts write it (`carried from <sha>: …`); older records said so in `negative_control`.
const CARRIED = /^\s*carried from\b|\bcarried from `?[0-9a-f]{6,40}\b/i;
function controlsThatPassed(checks: Check[], head: string) {
  return checks
    .filter(
      (check) =>
        !hasCiCheck(check) &&
        check.results.some(
          (result) =>
            result.commit_sha === head &&
            !result.retracted &&
            result.negative_control &&
            /\b(?:negative control (?:unexpectedly )?passed|unexpected (?:negative )?control pass)\b/i.test(
              result.negative_control
            ) &&
            !/\b(?:carried|expected to pass)\b/i.test(result.negative_control) &&
            !CARRIED.test(result.observed ?? "")
        )
    )
    .map((check) => check.block_id);
}

export type Ownership = { checks: Check[]; sessions: string[]; target: Check | undefined };

export function ownCheck(facts: CaseFacts): Ownership {
  const sessions = implementationSessions(facts.trailers, facts.records);
  const checks = beforeMergeChecks(facts.checks, facts.pull.head.ref);
  return { checks, sessions, target: ownTarget(checks, facts.head, facts.turn.at, sessions) };
}

export function ownTarget(
  checks: readonly Check[],
  head: string,
  at: string,
  sessions: readonly string[]
) {
  return checks.find((check) => {
    const sole = solePass(check, head, at);
    return sole && sessions.includes(sole.session) && evidenceCheck(check).success;
  });
}

type TesterEvidence = Extract<OwnWorkEvidence, { kind: "own-work-3" }>;
export function testerEvidence(
  { checks, sessions, target }: Ownership,
  head: string
): TesterEvidence | undefined {
  const parsedChecks = checks.map(evidenceCheck);
  if (!target || parsedChecks.some((result) => !result.success)) return undefined;
  return {
    kind: "own-work-3",
    head,
    target: target.block_id,
    implementerSessions: sessions,
    checks: parsedChecks.flatMap((result) => (result.success ? [result.data] : [])),
    controlPasses: controlsThatPassed(checks, head),
  };
}

export function reviewerPassEvidence(facts: CaseFacts): OwnWorkEvidence | undefined {
  const { sessions, target } = ownCheck(facts);
  if (!target) return undefined;
  const check = evidenceCheck(target);
  const sole = solePass(target, facts.head, facts.turn.at);
  if (!check.success || !sole) return undefined;
  return {
    kind: "own-pass",
    head: facts.head,
    check: check.data,
    passSession: sole.session,
    implementerSessions: sessions,
  };
}
