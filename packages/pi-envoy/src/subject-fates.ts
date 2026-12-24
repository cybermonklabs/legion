/** Why a session's record keeps a subject out of its follows until the session follows it again. */
export type ExclusionReason = "unsubscribed" | "refused" | "child-only";

/**
 * The fate of one subject a session's record knows: undecided with the delivery clock its session
 * file, its last relay or a role opening that left the record kept, followed with the clock the
 * session itself has followed it since, or excluded with the reason.
 */
export type SubjectFate =
  | { readonly kind: "undecided"; readonly clock: number }
  | { readonly kind: "followed"; readonly clock: number }
  | { readonly kind: "excluded"; readonly reason: ExclusionReason };

/** A subscribe tool's follow that no answer has decided yet. */
export interface PendingFollow {
  readonly subjects: ReadonlySet<string>;
  readonly claimed: ReadonlySet<string>;
}

/** What one send carried of a record: each subject's fate as it was sent, and the pending follows it carried. */
export interface CarriedFates {
  readonly generations: ReadonlyMap<string, number>;
  readonly pending: ReadonlyMap<PendingFollow, readonly string[]>;
}

/** The subjects a refusal decided, and those of them the session followed or had not decided. */
export interface RefusalDecided {
  readonly excluded: readonly string[];
  readonly held: readonly string[];
}

/** One session's fate table: every change of a subject's fate is one of these transitions. */
export interface SubjectFates {
  /** The session's own follow: an undecided subject keeps its clock, and an exclusion ends. */
  readonly follow: (subjects: readonly string[], at: number) => string[];
  /** Recovery's decision to follow a subject it has not decided; an excluded subject stays out. */
  readonly adopt: (subjects: readonly string[], at: number) => string[];
  /** Recovery's decision that an undecided subject is not the session's: forgets it, and leaves any other fate. */
  readonly ruleOut: (subject: string) => void;
  /** Forgets a followed or undecided subject; answers whether the session followed it. */
  readonly drop: (subject: string) => boolean;
  /** A role opening that followed a subject left this record: a followed subject keeps its clock, undecided. */
  readonly suspend: (subject: string) => void;
  /** The session's own unsubscribe; answers whether the session followed the subject or had not decided it. */
  readonly unsubscribe: (subject: string) => boolean;
  /** A task subagent took a subject this record does not know, so the session itself keeps out of it. */
  readonly childOnly: (subject: string) => void;
  /** The session file's clocks, which fill subjects the record does not know until its first relay closes. */
  readonly keepFileClocks: (clocks: Readonly<Record<string, number>>) => void;
  /** A closing relay's clocks: an undecided subject keeps the relay's, a followed one its own. */
  readonly keepRelayClocks: (clocks: Readonly<Record<string, number>>) => void;
  readonly clear: () => void;

  /** A subscribe tool's follow, pending until an answer decides it; one of no subjects is never pending. */
  readonly pend: (subjects: Iterable<string>, claimed: Iterable<string>) => PendingFollow;
  /** Ends a pending follow its own tool's answer decided. */
  readonly settle: (pending: PendingFollow) => void;
  readonly carry: (topics: readonly string[]) => CarriedFates;
  /** An acceptance decides the pending follows its send carried; answers whether one ended. */
  readonly accepted: (carried: CarriedFates) => boolean;
  /** A row read decides the pending follows from before it whose subjects it holds; answers whether one ended. */
  readonly stored: (before: readonly PendingFollow[], topics: readonly string[]) => boolean;
  /** A refusal excludes the subjects it names whose fate has not changed since its send carried them. */
  readonly refused: (carried: CarriedFates, subjects: readonly string[]) => RefusalDecided;

  readonly liveClocks: () => Record<string, number>;
  readonly followed: () => string[];
  /** The clock the session itself has followed each followed subject since. */
  readonly followedClocks: () => Record<string, number>;
  readonly undecided: () => string[];
  readonly isFollowed: (subject: string) => boolean;
  readonly isExcluded: (subject: string) => boolean;
  readonly followedSince: (subject: string) => number | undefined;
  readonly isPending: (subject: string) => boolean;
  readonly pendingFollows: () => readonly PendingFollow[];
}

interface Pending {
  readonly subjects: Set<string>;
  readonly claimed: Set<string>;
}

export function createSubjectFates(): SubjectFates {
  const fates = new Map<string, SubjectFate>();
  const generations = new Map<string, number>();
  const pending = new Map<PendingFollow, Pending>();
  let changes = 0;
  let relayed = false;

  const set = (subject: string, fate: SubjectFate | undefined): void => {
    if (fate === undefined) fates.delete(subject);
    else fates.set(subject, fate);
    changes += 1;
    generations.set(subject, changes);
  };
  const leave = (subject: string): void => {
    for (const [handle, entry] of pending) {
      entry.subjects.delete(subject);
      entry.claimed.delete(subject);
      if (entry.subjects.size === 0 && entry.claimed.size === 0) pending.delete(handle);
    }
  };
  const decide = (entries: Iterable<readonly [PendingFollow, readonly string[]]>): boolean => {
    let ended = false;
    for (const [handle, subjects] of entries) {
      const entry = pending.get(handle);
      if (entry === undefined) continue;
      for (const subject of subjects) {
        if (entry.subjects.delete(subject)) ended = true;
        if (entry.claimed.delete(subject)) ended = true;
      }
      if (entry.subjects.size === 0 && entry.claimed.size === 0) pending.delete(handle);
    }
    return ended;
  };
  const followAll = (subjects: readonly string[], at: number, byRecovery: boolean): string[] => {
    const added: string[] = [];
    for (const subject of subjects) {
      const fate = fates.get(subject);
      if (fate?.kind === "followed" || (fate?.kind === "excluded" && byRecovery)) continue;
      set(subject, { kind: "followed", clock: fate?.kind === "undecided" ? fate.clock : at });
      added.push(subject);
    }
    return added;
  };
  const subjectsOf = (kind: SubjectFate["kind"]): string[] =>
    [...fates].flatMap(([subject, fate]) => (fate.kind === kind ? [subject] : []));

  return {
    follow: (subjects, at) => followAll(subjects, at, false),
    adopt: (subjects, at) => followAll(subjects, at, true),
    ruleOut: (subject) => {
      if (fates.get(subject)?.kind === "undecided") set(subject, undefined);
    },
    drop: (subject) => {
      leave(subject);
      const fate = fates.get(subject);
      if (fate === undefined || fate.kind === "excluded") return false;
      set(subject, undefined);
      return fate.kind === "followed";
    },
    suspend: (subject) => {
      const fate = fates.get(subject);
      if (fate?.kind === "followed") set(subject, { kind: "undecided", clock: fate.clock });
    },
    unsubscribe: (subject) => {
      leave(subject);
      const fate = fates.get(subject);
      set(subject, { kind: "excluded", reason: "unsubscribed" });
      return fate !== undefined && fate.kind !== "excluded";
    },
    childOnly: (subject) => {
      if (!fates.has(subject)) set(subject, { kind: "excluded", reason: "child-only" });
    },
    keepFileClocks: (clocks) => {
      if (relayed) return;
      for (const [subject, clock] of Object.entries(clocks)) {
        const fate = fates.get(subject);
        if (fate === undefined) set(subject, { kind: "undecided", clock });
        else if (fate.kind === "followed" && clock < fate.clock) {
          fates.set(subject, { kind: "followed", clock });
        }
      }
    },
    keepRelayClocks: (clocks) => {
      relayed = true;
      for (const [subject, clock] of Object.entries(clocks)) {
        if (fates.get(subject)?.kind === "undecided") {
          fates.set(subject, { kind: "undecided", clock });
        }
      }
    },
    clear: () => {
      for (const subject of [...fates.keys()]) set(subject, undefined);
      pending.clear();
    },

    pend: (subjects, claimed) => {
      const entry: Pending = { subjects: new Set(subjects), claimed: new Set(claimed) };
      if (entry.subjects.size > 0 || entry.claimed.size > 0) pending.set(entry, entry);
      return entry;
    },
    settle: (handle) => {
      pending.delete(handle);
    },
    carry: (topics) => {
      const carried = new Map<PendingFollow, string[]>();
      for (const [handle, entry] of pending) {
        const subjects = topics.filter(
          (topic) => entry.subjects.has(topic) || entry.claimed.has(topic)
        );
        if (subjects.length > 0) carried.set(handle, subjects);
      }
      return {
        generations: new Map(topics.map((topic) => [topic, generations.get(topic) ?? 0])),
        pending: carried,
      };
    },
    accepted: (carried) => decide(carried.pending),
    stored: (before, topics) => decide(before.map((entry) => [entry, topics] as const)),
    refused: (carried, subjects) => {
      const excluded: string[] = [];
      const held: string[] = [];
      for (const subject of subjects) {
        if (carried.generations.get(subject) !== (generations.get(subject) ?? 0)) continue;
        excluded.push(subject);
        const fate = fates.get(subject);
        leave(subject);
        set(subject, { kind: "excluded", reason: "refused" });
        if (fate !== undefined && fate.kind !== "excluded") held.push(subject);
      }
      return { excluded, held };
    },

    liveClocks: () => {
      const clocks: Record<string, number> = {};
      for (const [subject, fate] of fates) {
        if (fate.kind !== "excluded") clocks[subject] = fate.clock;
      }
      return clocks;
    },
    followed: () => subjectsOf("followed"),
    followedClocks: () => {
      const clocks: Record<string, number> = {};
      for (const [subject, fate] of fates) {
        if (fate.kind === "followed") clocks[subject] = fate.clock;
      }
      return clocks;
    },
    undecided: () => subjectsOf("undecided"),
    isFollowed: (subject) => fates.get(subject)?.kind === "followed",
    isExcluded: (subject) => fates.get(subject)?.kind === "excluded",
    followedSince: (subject) => {
      const fate = fates.get(subject);
      return fate?.kind === "followed" ? fate.clock : undefined;
    },
    isPending: (subject) =>
      [...pending.values()].some(
        (entry) => entry.subjects.has(subject) || entry.claimed.has(subject)
      ),
    pendingFollows: () => [...pending.keys()],
  };
}
