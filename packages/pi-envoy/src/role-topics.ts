import {
  reachesPrivateStreamSubject,
  STORED_TOPIC_KINDS,
} from "@legion/envoy-client/stream-topics";
import { expandSubscriptionTopics } from "@legion/envoy-client/transport";
import { listenerRoleKey, listenerRoleName } from "./listener-role-name";

export const ROLE_TOPICS_VAR = "ENVOY_ROLE_TOPICS";

export interface RoleTopics {
  readonly topicsFor: (role: string) => readonly string[];
  readonly names: (subject: string) => boolean;
  readonly error?: string;
}

const NONE: readonly string[] = [];
const NOTHING: RoleTopics = { topicsFor: () => NONE, names: () => false };

const MAX_SUBJECT_BYTES = 4_032;

function topicRefusal(topic: string): string | undefined {
  const tokens = topic.split(".");
  const wildcardMisplaced = tokens.some(
    (token, index) =>
      (/[*>]/.test(token) && token.length > 1) || (token === ">" && index < tokens.length - 1)
  );
  if (
    tokens.some((token) => token === "" || /\s/.test(token)) ||
    wildcardMisplaced ||
    new TextEncoder().encode(topic).length > MAX_SUBJECT_BYTES
  ) {
    return `${JSON.stringify(topic)} is not a NATS subject`;
  }
  if (reachesPrivateStreamSubject("", topic)) {
    return `${JSON.stringify(topic)} reaches a subject private to one session, which the listener stores for nobody else`;
  }
  const stored = STORED_TOPIC_KINDS.some((kind) => {
    const prefix = `notifications.${kind}.`;
    return topic.length > prefix.length && topic.startsWith(prefix);
  });
  if (!stored) {
    return `the notification stream stores nothing on ${JSON.stringify(topic)}, so it would deliver nothing`;
  }
  return undefined;
}

function topLevelKeys(text: string): string[] {
  const keys: string[] = [];
  let depth = 0;
  for (let index = 0; index < text.length; index += 1) {
    const char = text[index];
    if (char === "{" || char === "[") depth += 1;
    else if (char === "}" || char === "]") depth -= 1;
    else if (char === '"') {
      let end = index + 1;
      while (text[end] !== '"') end += text[end] === "\\" ? 2 : 1;
      if (depth === 1 && /^\s*:/.test(text.slice(end + 1))) {
        keys.push(JSON.parse(text.slice(index, end + 1)) as string);
      }
      index = end;
    }
  }
  return keys;
}

export function readRoleTopics(value: string | undefined): RoleTopics {
  if (value === undefined || value.trim() === "") return NOTHING;
  const refused = (why: string): RoleTopics => ({
    ...NOTHING,
    error: `${ROLE_TOPICS_VAR} is refused, so no role follows a topic it names: ${why}`,
  });
  let parsed: unknown;
  try {
    parsed = JSON.parse(value);
  } catch {
    return refused("it is not JSON");
  }
  if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) {
    return refused("it is not a JSON object of role names to lists of topics");
  }
  const seen = new Set<string>();
  for (const named of topLevelKeys(value)) {
    const role = listenerRoleName(named);
    if (role === "") return refused(`${JSON.stringify(named)} names no role`);
    if (seen.has(role)) return refused(`role ${role} is named twice`);
    seen.add(role);
  }
  const byRole = new Map<string, readonly string[]>();
  for (const [named, topics] of Object.entries(parsed)) {
    const role = listenerRoleName(named);
    if (!Array.isArray(topics) || !topics.every((topic) => typeof topic === "string")) {
      return refused(`role ${role} names no list of topics`);
    }
    for (const topic of topics as readonly string[]) {
      const why = topicRefusal(topic);
      if (why !== undefined) return refused(`role ${role}: ${why}`);
    }
    const key = listenerRoleKey(role);
    byRole.set(key, [...new Set([...(byRole.get(key) ?? []), ...(topics as readonly string[])])]);
  }
  const named = new Set(expandSubscriptionTopics([...byRole.values()].flat()));
  return {
    topicsFor: (role) => byRole.get(listenerRoleKey(role)) ?? NONE,
    names: (subject) => named.has(subject),
  };
}

/** What a hold carries from one session's role opening into the next: its role and the subjects kept out of it. */
export interface RoleOpening {
  readonly role: string;
  readonly refused: readonly string[];
}

export interface RoleTopicFollows {
  /** A claim's opening: follows the role's topics through the session's own follow. */
  readonly open: (role: string, sessionID: string, carried?: RoleOpening) => readonly string[];
  /** An automatic reopening: a topic one of whose subjects the record excludes stays out of the opening. */
  readonly reopen: (role: string, sessionID: string, carried?: RoleOpening) => readonly string[];
  readonly close: () => readonly string[];
  /** Closes the opening for the session a moving hold goes to: the subjects only the role followed here, and what it carries. */
  readonly handOver: () => {
    readonly roleOnly: readonly string[];
    readonly opening: RoleOpening | undefined;
  };
  readonly refuse: (subjects: readonly string[]) => void;
  readonly claimOwn: (topic: string) => readonly string[];
  readonly releaseOwn: (subject: string) => boolean;
  readonly role: () => { readonly role: string; readonly sessionID: string } | undefined;
  readonly has: (subject: string) => boolean;
  readonly roleOnly: (subject: string) => boolean;
  readonly subjects: () => readonly string[];
  readonly owed: () => boolean;
  readonly registered: (topics: readonly string[]) => void;
}

export interface RoleTopicFollowsDeps {
  readonly roleTopics: RoleTopics;
  readonly follow: (topic: string) => readonly string[];
  readonly excluded: (subject: string) => boolean;
}

export function createRoleTopicFollows(deps: RoleTopicFollowsDeps): RoleTopicFollows {
  const wanted = new Set<string>();
  const onlyRole = new Set<string>();
  const refused = new Set<string>();
  let openedFor: { readonly role: string; readonly sessionID: string } | undefined;
  let owed = false;
  const close = (): readonly string[] => {
    const closed = [...onlyRole];
    wanted.clear();
    onlyRole.clear();
    refused.clear();
    openedFor = undefined;
    owed = false;
    return closed;
  };
  const openFor = (
    role: string,
    sessionID: string,
    carried: RoleOpening | undefined,
    keptOut: (subject: string) => boolean
  ): readonly string[] => {
    const dropped = openedFor !== undefined && openedFor.role !== role ? close() : [];
    if (carried?.role === role) for (const subject of carried.refused) refused.add(subject);
    openedFor = { role, sessionID };
    for (const topic of deps.roleTopics.topicsFor(role)) {
      const subjects = expandSubscriptionTopics([topic]);
      if (subjects.some((subject) => refused.has(subject))) continue;
      const out = subjects.filter(keptOut);
      if (out.length > 0) {
        for (const subject of out) refused.add(subject);
        continue;
      }
      const added = new Set(deps.follow(topic));
      for (const subject of subjects) {
        if (added.has(subject) || dropped.includes(subject)) onlyRole.add(subject);
        if (added.has(subject)) owed = true;
        wanted.add(subject);
      }
    }
    return dropped.filter((subject) => !wanted.has(subject));
  };
  return {
    open: (role, sessionID, carried) => openFor(role, sessionID, carried, () => false),
    reopen: (role, sessionID, carried) => openFor(role, sessionID, carried, deps.excluded),
    close,
    handOver: () => {
      const opening =
        openedFor === undefined ? undefined : { role: openedFor.role, refused: [...refused] };
      return { roleOnly: close(), opening };
    },
    refuse: (subjects) => {
      for (const subject of subjects) {
        if (!wanted.delete(subject)) continue;
        onlyRole.delete(subject);
        refused.add(subject);
      }
    },
    claimOwn: (topic) => {
      const claimed: string[] = [];
      for (const subject of expandSubscriptionTopics([topic])) {
        if (onlyRole.delete(subject)) claimed.push(subject);
      }
      return claimed;
    },
    releaseOwn: (subject) => {
      if (!wanted.has(subject) || onlyRole.has(subject)) return false;
      onlyRole.add(subject);
      return true;
    },
    role: () => openedFor,
    has: (subject) => wanted.has(subject),
    roleOnly: (subject) => onlyRole.has(subject),
    subjects: () => [...wanted],
    owed: () => owed,
    registered: (topics) => {
      if ([...wanted].every((subject) => topics.includes(subject))) owed = false;
    },
  };
}
