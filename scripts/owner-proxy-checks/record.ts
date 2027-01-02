import {
  closeSync,
  fsyncSync,
  ftruncateSync,
  openSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import { resolve } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import { parseArgs } from "node:util";
import { DispatchRecorder } from "./record-dispatch.ts";
import {
  type DeploymentHistoryEvidence,
  GitHubRecorder,
  itemKey,
  reviewPartitions,
} from "./record-github.ts";
import {
  type Cursor,
  compareTime,
  dispatchAsks,
  dispatchIdentity,
  dispatchKinds,
  dispatchLog,
  type EvidenceItem,
  type GitHubConfig,
  githubHistory,
  githubLists,
  type HistoryEvent,
  type Kind,
  object,
  parseReadConfig,
  type Row,
  recordTime,
  required,
  type Source,
  SourceError,
  time,
} from "./record-model.ts";

const pollMs = 5_000;
const header = '{"type":"recorder","version":1}\n';
const commit = '{"type":"commit"}\n';

type RecordOutput = Pick<typeof console, "log" | "error">;

class Journal {
  rows: Row[] = [];
  private fd: number;

  constructor(
    path: string,
    readonly output: RecordOutput
  ) {
    this.fd = openSync(path, "a+", 0o600);
    try {
      const raw = readFileSync(this.fd, "utf8");
      if (raw === "") {
        writeFileSync(this.fd, header);
        fsyncSync(this.fd);
        return;
      }
      if (!raw.startsWith(header)) throw new SourceError("output is not a recorder journal");
      const committed = raw.lastIndexOf(`\n${commit}`);
      const bytes = raw.slice(0, committed < 0 ? header.length : committed + 1 + commit.length);
      this.rows = bytes
        .slice(header.length)
        .split("\n")
        .filter((line) => line !== "" && line !== commit.trim())
        .map((line) => object(JSON.parse(line), "evidence row"));
      if (bytes.length !== raw.length) {
        ftruncateSync(this.fd, Buffer.byteLength(bytes));
        fsyncSync(this.fd);
      }
    } catch (error) {
      closeSync(this.fd);
      throw error;
    }
  }

  append(...records: (Row | HistoryEvent)[]): void {
    writeFileSync(this.fd, records.map((row) => `${JSON.stringify(row)}\n`).join("") + commit);
    fsyncSync(this.fd);
    this.rows.push(...(records as Row[]));
    for (const row of records as Row[]) {
      if (row.type === "read" || row.type === "coverage" || row.type === "snapshot") {
        const { items: _items, ...summary } = row;
        this.output.log(JSON.stringify(summary));
      }
    }
  }

  close(): void {
    closeSync(this.fd);
  }
}

function stringList(value: unknown, label: string): string[] {
  if (!Array.isArray(value)) throw new SourceError(`${label} must be a list`);
  const list = value.map((name) => required(name, label).toLowerCase());
  if (
    list.some((name) => !/^[a-z0-9][a-z0-9_.-]*\/[a-z0-9][a-z0-9_.-]*$/.test(name)) ||
    new Set(list).size !== list.length
  ) {
    throw new SourceError(`${label} requires distinct owner/name pairs`);
  }
  return list;
}

function diagnostic(
  source: Source,
  scope: string,
  transport: string,
  status: string,
  count: number,
  extra: Row = {}
): Row {
  return {
    type: "read",
    source,
    scope,
    transport,
    status,
    count,
    observed_at: recordTime(),
    ...extra,
  };
}

function diagnosticError(error: unknown): string {
  return error instanceof SourceError ? error.message : "unexpected recorder failure";
}

async function capture<T>(
  journal: Journal,
  source: Source,
  scope: string,
  transport: string,
  run: () => Promise<T>
): Promise<T | undefined> {
  try {
    return await run();
  } catch (error) {
    const reason = diagnosticError(error);
    journal.append(diagnostic(source, scope, transport, "unreadable", 0, { reason }));
    journal.output.error(`${source} ${transport}: ${reason}`);
    return undefined;
  }
}

function snapshotRow(
  source: Source,
  scope: string,
  transport: string,
  kind: Kind,
  phase: string,
  label: string,
  items: EvidenceItem[],
  observed_at: string,
  as_of?: string
): Row {
  return {
    type: "snapshot",
    source,
    scope,
    transport,
    kind,
    phase,
    label,
    observed_at,
    ...(as_of === undefined ? {} : { as_of }),
    items,
    count: items.length,
    ref: `${source}:${scope}:${kind}:${phase}:${label}:${observed_at}`,
  };
}

function snapshotItems(snapshot: Row | undefined): EvidenceItem[] {
  const items = (snapshot?.items as EvidenceItem[] | undefined) ?? [];
  return snapshot?.kind === "code_owner_reviews" ? items.flatMap(reviewPartitions) : items;
}

class Recorder {
  private dispatch: DispatchRecorder;
  private github: GitHubRecorder;
  private fingerprint: string;
  private cursor: Cursor = {
    dispatch: 0,
    dispatch_at: null,
    github: 0,
    github_offset: 0,
    github_stream: null,
    github_through: null,
  };
  private start: string | null = null;
  private end: string | null = null;
  private snapshotEnd = false;
  private events: HistoryEvent[] = [];
  private dispatchActive = new Map<string, EvidenceItem>();
  private githubActive = new Map<string, EvidenceItem>();
  private githubSeen = new Set<string>();
  private deploymentDiscoveryErrors = new Map<string, string>();
  private deploymentHistory: DeploymentHistoryEvidence[] = [];
  private readableSources: Record<Source, boolean> = { dispatch: false, github: false };

  constructor(
    private journal: Journal,
    private dispatchOwner: string,
    private config: GitHubConfig,
    dispatchConfig: ConstructorParameters<typeof DispatchRecorder>[0]
  ) {
    this.dispatch = new DispatchRecorder(dispatchConfig);
    this.github = new GitHubRecorder(config);
    this.fingerprint = String(Bun.hash(JSON.stringify({ dispatchConfig, config })));
    for (const row of journal.rows) {
      if (row.type === "window" && row.phase === "start") {
        if (row.config !== this.fingerprint)
          throw new SourceError("configuration differs from the open recording window");
        this.start = required(row.observed_at, "start of evidence window");
      }
      if (row.type === "window" && row.phase === "end")
        this.end = required(row.observed_at, "end of evidence window");
      if (row.type === "window" && row.phase === "end-snapshots") this.snapshotEnd = true;
      if (row.type === "checkpoint") this.cursor = row.cursor as Cursor;
      if (row.type === "snapshot" && row.phase === "start") this.seed(row);
      if (row.type === "event") this.include(row as unknown as HistoryEvent);
    }
  }

  private seed(row: Row): void {
    const waiting = row.source === "dispatch" ? this.dispatchActive : this.githubActive;
    for (const item of snapshotItems(row)) waiting.set(itemKey(item), item);
  }

  private include(event: HistoryEvent): void {
    const waiting = event.source === "dispatch" ? this.dispatchActive : this.githubActive;
    const items = event.kind === "code_owner_reviews" ? reviewPartitions(event) : [event];
    if (!event.unmatched) {
      for (const item of items) {
        const key = itemKey(item);
        if (item.action === "arrival") waiting.set(key, item);
        else waiting.delete(key);
      }
    }
    if (event.source === "github") {
      this.githubSeen.add(`${event.event_id}\n${itemKey(event)}`);
      if (event.kind === "code_owner_reviews")
        this.githubSeen.add(`${event.event_id}\n${event.item}`);
      if (event.source_ref) this.githubSeen.add(event.source_ref);
    }
    this.events.push(...items);
  }

  async checkIdentities() {
    const dispatch = await capture(
      this.journal,
      "dispatch",
      this.dispatchOwner,
      dispatchIdentity,
      async () => {
        await this.dispatch.checkIdentity();
        return true;
      }
    );
    const github = await capture(this.journal, "github", this.config.owner, "/user", async () => {
      await this.github.checkIdentity();
      return true;
    });
    for (const [source, valid, scope, transport] of [
      ["dispatch", dispatch, this.dispatchOwner, dispatchIdentity],
      ["github", github, this.config.owner, "/user"],
    ] as const) {
      if (valid) this.journal.append(diagnostic(source, scope, transport, "ok", 1));
    }
    return { dispatch: dispatch === true, github: github === true };
  }

  async snapshots(
    phase: string,
    label: string,
    authorized: { dispatch: boolean; github: boolean },
    dispatchCut?: string
  ): Promise<Row[]> {
    const evidence: Row[] = [];
    if (authorized.dispatch) {
      const inbox = await capture(
        this.journal,
        "dispatch",
        this.dispatchOwner,
        dispatchAsks,
        async () => this.dispatch.waiting(dispatchCut)
      );
      if (inbox !== undefined) {
        const observed_at = recordTime();
        for (const kind of dispatchKinds)
          evidence.push(
            snapshotRow(
              "dispatch",
              this.dispatchOwner,
              dispatchAsks,
              kind,
              phase,
              label,
              inbox[kind] ?? [],
              observed_at,
              dispatchCut
            )
          );
      }
    }
    if (authorized.github) {
      for (const { scope, kind } of this.githubPopulations()) {
        const waiting = await capture(this.journal, "github", scope, githubLists, async () =>
          this.github.waiting(scope, kind)
        );
        if (waiting !== undefined)
          evidence.push(
            snapshotRow("github", scope, githubLists, kind, phase, label, waiting, recordTime())
          );
      }
    }
    return evidence;
  }

  private githubPopulations() {
    return [
      ...this.config.repositories.map((scope) => ({ scope, kind: "code_owner_reviews" as const })),
      ...this.config.deploy_repositories.map((scope) => ({ scope, kind: "deployments" as const })),
    ];
  }

  get snapshotCount(): number {
    return dispatchKinds.length + this.githubPopulations().length;
  }

  async open(authorized: { dispatch: boolean; github: boolean }): Promise<boolean> {
    if (this.start !== null) return true;
    const at = recordTime();
    const anchor = authorized.dispatch
      ? await capture(this.journal, "dispatch", this.dispatchOwner, dispatchLog, async () => ({
          event: await this.dispatch.anchor(at),
        }))
      : undefined;
    const snapshots = await this.snapshots("start", "start", authorized, at);
    if (anchor === undefined || snapshots.length !== this.snapshotCount) {
      if (snapshots.length > 0)
        this.journal.append(...snapshots.map((snapshot) => ({ ...snapshot, phase: "attempt" })));
      return false;
    }
    this.start = at;
    this.cursor.dispatch = anchor.event?.id ?? 0;
    this.cursor.dispatch_at = anchor.event?.at ?? null;
    for (const row of snapshots) this.seed(row);
    this.journal.append(
      { type: "window", phase: "start", observed_at: at, config: this.fingerprint },
      ...snapshots,
      diagnostic(
        "dispatch",
        this.dispatchOwner,
        dispatchLog,
        anchor.event === undefined ? "unknown" : "ok",
        anchor.event === undefined ? 0 : 1,
        { cursor: this.cursor.dispatch, horizon: this.cursor.dispatch_at }
      ),
      { type: "checkpoint", cursor: this.cursor }
    );
    return true;
  }

  async poll(authorized: { dispatch: boolean; github: boolean }): Promise<boolean> {
    if (this.start === null) throw new SourceError("recording window has no start baseline");
    const start = this.start;
    const dispatch = authorized.dispatch
      ? await capture(this.journal, "dispatch", this.dispatchOwner, dispatchLog, async () =>
          this.dispatch.poll(this.cursor, this.dispatchActive, start, this.end)
        )
      : undefined;
    if (dispatch !== undefined) {
      this.cursor.dispatch = dispatch.after;
      this.cursor.dispatch_at = dispatch.through;
      for (const event of dispatch.events) this.include(event);
      this.journal.append(
        ...dispatch.events,
        ...dispatch.reviews,
        diagnostic(
          "dispatch",
          this.dispatchOwner,
          dispatchLog,
          dispatch.count === 0 ? (dispatch.after === 0 ? "unknown" : "idle") : "ok",
          dispatch.count,
          {
            cursor: dispatch.after,
            horizon: dispatch.through,
            matched: dispatch.events.length + dispatch.reviews.length,
          }
        ),
        { type: "checkpoint", cursor: this.cursor }
      );
    }
    const deploymentSnapshots = this.journal.rows
      .filter(
        (row) =>
          row.type === "snapshot" &&
          row.kind === "deployments" &&
          (row.phase === "start" || row.phase === "end")
      )
      .flatMap(snapshotItems);
    const priorDeploymentEvidence =
      this.end === null
        ? []
        : this.journal.rows.filter(
            (row) =>
              row.type === "deployment_completion" ||
              row.type === "deployment_history" ||
              row.type === "deployment_other_request"
          );
    const scope = [...new Set(this.githubPopulations().map(({ scope }) => scope))].join(",");
    const github = authorized.github
      ? await capture(this.journal, "github", scope, githubHistory, async () =>
          this.github.poll(
            this.cursor,
            this.githubActive,
            this.githubSeen,
            start,
            this.end,
            this.events,
            deploymentSnapshots,
            priorDeploymentEvidence
          )
        )
      : undefined;
    if (github === null) {
      this.journal.append(
        diagnostic("github", scope, githubHistory, "unknown", 0, {
          reason: "GitHub App delivery journal was not configured",
        })
      );
    } else if (github !== undefined) {
      const { offset, seq, stream, through } = github.state;
      this.cursor.github = seq;
      this.cursor.github_offset = offset;
      this.cursor.github_stream = stream;
      this.cursor.github_through = through;
      this.deploymentDiscoveryErrors = github.discoveryErrors;
      this.deploymentHistory = github.deploymentHistory;
      for (const event of github.events) this.include(event);
      this.journal.append(
        ...github.events,
        ...github.deploymentCompletions,
        ...github.deploymentOtherRequests,
        ...github.deploymentHistory,
        diagnostic(
          "github",
          scope,
          githubHistory,
          github.count === 0 ? (through === null ? "unknown" : "idle") : "ok",
          github.count,
          {
            cursor: seq,
            horizon: through,
            matched: github.events.length,
          }
        ),
        { type: "checkpoint", cursor: this.cursor }
      );
    }
    this.readableSources = { dispatch: dispatch !== undefined, github: github != null };
    return dispatch !== undefined && github !== undefined;
  }

  async finish(authorized: { dispatch: boolean; github: boolean }): Promise<number> {
    if (!this.snapshotEnd) {
      const snapshots = await this.snapshots("end", "end", authorized);
      this.snapshotEnd = snapshots.length === this.snapshotCount;
      if (!this.snapshotEnd) {
        this.journal.append(...snapshots.map((snapshot) => ({ ...snapshot, phase: "attempt" })));
        return 1;
      }
      this.end ??= recordTime();
      this.journal.append(
        ...snapshots,
        { type: "window", phase: "end", observed_at: this.end },
        { type: "window", phase: "end-snapshots", observed_at: this.end }
      );
    }
    const end = required(this.end, "end of evidence window");
    const readable = await this.poll(authorized);
    const deploymentReviewers = new Map<string, string[]>();
    const reviewerReadErrors = new Map<string, string>();
    if (authorized.github) {
      for (const repo of this.config.deploy_repositories) {
        try {
          deploymentReviewers.set(repo, await this.github.deploymentReviewerTargets(repo));
        } catch (error) {
          if (!(error instanceof SourceError)) throw error;
          reviewerReadErrors.set(repo, error.message);
        }
      }
    }
    const populations = [
      ...dispatchKinds.map((kind) => ({
        source: "dispatch" as const,
        kind,
        scope: this.dispatchOwner,
        transport: dispatchLog,
        horizon: this.cursor.dispatch_at,
      })),
      ...this.githubPopulations().map(({ scope, kind }) => ({
        source: "github" as const,
        kind,
        scope,
        transport: githubHistory,
        horizon: this.cursor.github_through,
      })),
    ];
    const coverage = populations.map((population) => {
      const events = this.events.filter(
        (row) => row.kind === population.kind && row.scope === population.scope
      );
      const arrivals = new Map<string, Set<string>>();
      const exercisedTargets = new Set<string>();
      let controls = 0;
      for (const event of events) {
        if (event.unmatched) continue;
        const key = itemKey(event);
        if (event.action === "arrival") {
          const targets = arrivals.get(key) ?? new Set<string>();
          if (event.target !== null) {
            const members = event.kind === "deployments" ? event.target.split(",") : [event.target];
            for (const member of members) targets.add(member);
          }
          arrivals.set(key, targets);
        } else {
          const targets = arrivals.get(key);
          if (targets === undefined) continue;
          arrivals.delete(key);
          if (
            event.kind === "code_owner_reviews" &&
            event.source_type !== "pull_request_review.submitted"
          )
            continue;
          controls += 1;
          for (const target of targets) exercisedTargets.add(target);
        }
      }
      const snapshots = this.journal.rows.filter(
        (row) =>
          row.type === "snapshot" && row.kind === population.kind && row.scope === population.scope
      );
      const first = snapshots.find((row) => row.phase === "start");
      const last = snapshots.filter((row) => row.phase === "end").at(-1);
      const waiting = new Set(snapshotItems(first).map(itemKey));
      const observedAt = last ? time(last.observed_at, "end baseline time") : end;
      for (const event of events) {
        if (event.unmatched || compareTime(event.source_at, observedAt) > 0) continue;
        const key = itemKey(event);
        if (event.action === "arrival") waiting.add(key);
        else waiting.delete(key);
      }
      const observedWaiting = new Set(snapshotItems(last).map(itemKey));
      const displayItems = (keys: string[]) =>
        population.kind === "code_owner_reviews"
          ? [...new Set(keys.map((key) => key.split("\n")[0] ?? key))]
          : keys;
      const missingFromHistory = displayItems(
        [...observedWaiting].filter((key) => !waiting.has(key))
      );
      const missingFromSnapshot = displayItems(
        [...waiting].filter((key) => !observedWaiting.has(key))
      );
      const reasons = [];
      if (!this.readableSources[population.source]) reasons.push("source was unreadable at finish");
      if (events.length === 0) reasons.push("no eligible source events");
      if (controls === 0) reasons.push("no matched arrival and close in the window");
      if (population.kind === "code_owner_reviews") {
        const org = population.scope.split("/")[0];
        const targets = [
          this.config.owner,
          ...this.config.teams.filter((team) => team.startsWith(`${org}/`)),
        ];
        for (const target of targets) {
          if (!exercisedTargets.has(target))
            reasons.push(`no matched review request and close for ${target}`);
        }
      }
      if (population.kind === "deployments") {
        const discoveryError = this.deploymentDiscoveryErrors.get(population.scope);
        if (discoveryError !== undefined) reasons.push(discoveryError);
        const reviewerReadError = reviewerReadErrors.get(population.scope);
        if (reviewerReadError !== undefined) reasons.push(reviewerReadError);
        for (const target of deploymentReviewers.get(population.scope) ?? []) {
          if (!exercisedTargets.has(target))
            reasons.push(`no matched deployment request and close for ${target}`);
        }
        for (const row of this.deploymentHistory) {
          if (row.scope === population.scope && row.status === "unknown") {
            const reason = required(row.reason, "missing deployment history reason");
            reasons.push(`incomplete approval history for ${row.item} (${reason})`);
          }
        }
      }
      if (population.horizon === null || compareTime(population.horizon, end) <= 0)
        reasons.push("source horizon has not passed the end of the window");
      if (!first || !last) reasons.push("incomplete source baselines");
      if (missingFromHistory.length > 0)
        reasons.push("end snapshot contains items missing from source history");
      if (missingFromSnapshot.length > 0)
        reasons.push("source history has open items missing from the end snapshot");
      return {
        type: "coverage",
        ...population,
        count: events.length,
        controls,
        missing_from_history: missingFromHistory,
        missing_from_snapshot: missingFromSnapshot,
        status: reasons.length === 0 ? "ok" : "unknown",
        reasons,
        observed_at: recordTime(),
        window_start: this.start,
        window_end: end,
      };
    });
    this.journal.append(...coverage);
    return !readable || !this.snapshotEnd ? 1 : coverage.some((row) => row.status !== "ok") ? 2 : 0;
  }
}

async function main(args: string[], output: RecordOutput): Promise<number> {
  const { values } = parseArgs({
    args,
    options: {
      config: { type: "string" },
      out: { type: "string" },
      poll: { type: "boolean" },
      finish: { type: "boolean" },
      snapshot: { type: "boolean" },
      label: { type: "string" },
      help: { type: "boolean" },
    },
  });
  if (values.help) {
    output.log(
      "Usage: bun record.ts --config FILE --out FILE [--poll | --finish | --snapshot --label LABEL]"
    );
    return 0;
  }
  const configPath = required(values.config, "--config FILE");
  const out = required(values.out, "--out FILE");
  if (
    [values.poll, values.finish, values.snapshot].filter(Boolean).length > 1 ||
    Boolean(values.label) !== Boolean(values.snapshot)
  ) {
    throw new SourceError("choose one mode; --snapshot requires --label");
  }
  let settings: Row;
  try {
    settings = object(JSON.parse(await Bun.file(configPath).text()), "recorder configuration");
  } catch {
    throw new SourceError("configuration is missing or invalid JSON");
  }
  const dispatch = parseReadConfig(settings.dispatch);
  const github = object(settings.github, "GitHub configuration");
  const repositories = stringList(github.repositories, "GitHub repositories");
  if (repositories.length === 0) throw new SourceError("GitHub repositories must not be empty");
  const deployRepositories = stringList(
    github.deploy_repositories,
    "GitHub deployment repositories"
  );
  if (deployRepositories.length === 0)
    throw new SourceError("GitHub deployment repositories must not be empty");
  const gh = parseReadConfig(github);
  const config: GitHubConfig = {
    ...gh,
    owner: gh.owner.toLowerCase(),
    repositories,
    deploy_repositories: deployRepositories,
    teams: stringList(github.teams ?? [], "GitHub teams"),
    events_file:
      github.events_file == null
        ? null
        : resolve(required(github.events_file, "GitHub event journal path")),
  };
  if (resolve(out) === resolve(configPath) || resolve(out) === config.events_file)
    throw new SourceError("output must differ from the inputs");
  const journal = new Journal(out, output);
  try {
    const recorder = new Recorder(journal, dispatch.owner, config, dispatch);
    const authorized = await recorder.checkIdentities();
    if (values.snapshot) {
      if (journal.rows.some((row) => row.type === "window"))
        throw new SourceError("standalone snapshots require a separate output");
      const snapshots = await recorder.snapshots(
        "waiting",
        required(values.label, "snapshot label"),
        authorized
      );
      journal.append(...snapshots);
      if (snapshots.length !== recorder.snapshotCount) return 1;
      const empty = snapshots.filter((snapshot) => snapshot.count === 0);
      for (const snapshot of empty) {
        output.error(
          `${snapshot.transport} ${snapshot.scope} ${snapshot.kind}: zero waiting items`
        );
      }
      return empty.length > 0 ? 2 : 0;
    }
    if (!(await recorder.open(authorized))) return 1;
    if (values.finish) return await recorder.finish(authorized);
    if (values.poll) return (await recorder.poll(authorized)) ? 0 : 1;
    const stop = new AbortController();
    for (const signal of ["SIGINT", "SIGTERM"] as const) process.once(signal, () => stop.abort());
    while (!stop.signal.aborted) {
      if (!(await recorder.poll(authorized))) return 1;
      try {
        await delay(pollMs, undefined, { signal: stop.signal });
      } catch (error) {
        if (!stop.signal.aborted) throw error;
      }
    }
    return 0;
  } finally {
    journal.close();
  }
}

export async function runRecordCommand(
  args: string[],
  output: RecordOutput = console
): Promise<number> {
  try {
    return await main(args, output);
  } catch (error) {
    output.error(diagnosticError(error));
    return 1;
  }
}

if (import.meta.main) {
  process.exitCode = await runRecordCommand(process.argv.slice(2));
}
