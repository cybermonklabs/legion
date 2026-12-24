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

export interface RoleTopicFollows {
  readonly open: (role: string, sessionID: string) => readonly string[];
  /** Closes the opening; answers every subject it wanted, for each caller to judge against the row it cleans. */
  readonly close: () => readonly string[];
  readonly refuse: (subjects: readonly string[]) => void;
  /** A removal the listener made: the subjects leave the opening until it opens them again; answers those it wanted. */
  readonly unfollow: (subjects: readonly string[]) => readonly string[];
  /** The opening's identity: it changes whenever an opening closes, so a later opening is never the one an earlier send carried. */
  readonly generation: () => number;
  /** The subjects of a topic the session subscribes to that only the role followed, which the active session's record takes as its own. */
  readonly claimOwn: (topic: string) => readonly string[];
  /** Whether the active session's record follows a subject the role also follows, so its unsubscribe leaves the subject the role's alone. */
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
  /** Whether the active session's record follows the subject as its own. */
  readonly followsOwn: (subject: string) => boolean;
}

export function createRoleTopicFollows(deps: RoleTopicFollowsDeps): RoleTopicFollows {
  const wanted = new Set<string>();
  const refused = new Set<string>();
  let openedFor: { readonly role: string; readonly sessionID: string } | undefined;
  let owed = false;
  let closes = 0;
  const roleOnly = (subject: string): boolean => wanted.has(subject) && !deps.followsOwn(subject);
  const close = (): readonly string[] => {
    const closed = [...wanted];
    wanted.clear();
    refused.clear();
    openedFor = undefined;
    owed = false;
    closes += 1;
    return closed;
  };
  return {
    open: (role, sessionID) => {
      const dropped = openedFor !== undefined && openedFor.role !== role ? close() : [];
      openedFor = { role, sessionID };
      for (const topic of deps.roleTopics.topicsFor(role)) {
        const subjects = expandSubscriptionTopics([topic]);
        if (subjects.some((subject) => refused.has(subject))) continue;
        for (const subject of subjects) {
          if (!wanted.has(subject) && !dropped.includes(subject) && !deps.followsOwn(subject)) {
            owed = true;
          }
          wanted.add(subject);
        }
      }
      return dropped.filter((subject) => !wanted.has(subject));
    },
    close,
    refuse: (subjects) => {
      for (const subject of subjects) {
        if (wanted.delete(subject)) refused.add(subject);
      }
    },
    unfollow: (subjects) => subjects.filter((subject) => wanted.delete(subject)),
    generation: () => closes,
    claimOwn: (topic) => expandSubscriptionTopics([topic]).filter(roleOnly),
    releaseOwn: (subject) => wanted.has(subject) && deps.followsOwn(subject),
    role: () => openedFor,
    has: (subject) => wanted.has(subject),
    roleOnly,
    subjects: () => [...wanted],
    owed: () => owed,
    registered: (topics) => {
      if ([...wanted].every((subject) => topics.includes(subject))) owed = false;
    },
  };
}
