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

export type RoleTopicAuthority = "unconfirmed" | "continuing" | "confirmed";

export interface RoleTopicFollows {
  readonly open: (
    role: string,
    sessionID: string,
    authority?: RoleTopicAuthority
  ) => readonly string[];
  readonly prepare: (
    role: string,
    sessionID: string,
    authority?: RoleTopicAuthority
  ) => {
    readonly subjects: readonly string[];
    readonly dropped: readonly string[];
    readonly commit: () => boolean;
    readonly current: () => boolean;
  };
  readonly close: () => readonly string[];
  readonly ended: (role: string, sessionID: string) => void;
  readonly endedFor: (sessionID: string, keepRole?: string) => void;
  readonly refuse: (role: string, sessionID: string, subjects: readonly string[]) => void;
  readonly claimOwn: (topic: string) => readonly string[];
  readonly releaseOwn: (subject: string) => boolean;
  readonly role: () =>
    | { readonly role: string; readonly sessionID: string; readonly authority: RoleTopicAuthority }
    | undefined;
  readonly has: (subject: string) => boolean;
  readonly roleOnly: (subject: string) => boolean;
  readonly subjects: () => readonly string[];
  readonly owed: () => boolean;
  readonly registered: (topics: readonly string[]) => void;
}

export const FOLLOWED_FOR_OTHER_SESSION = Symbol("followed for another session");

export interface RoleTopicFollowsDeps {
  readonly roleTopics: RoleTopics;
  readonly follow: (
    topic: string,
    sessionID: string
  ) => readonly string[] | typeof FOLLOWED_FOR_OTHER_SESSION;
  readonly owns: (sessionID: string, subject: string) => boolean;
  readonly admits: (role: string, sessionID: string, topic: string) => boolean;
  readonly changed?: (
    previous: { readonly role: string; readonly sessionID: string } | undefined,
    opened:
      | {
          readonly role: string;
          readonly sessionID: string;
          readonly authority: RoleTopicAuthority;
          readonly subjects: readonly string[];
        }
      | undefined
  ) => void;
}

interface RoleOpening {
  readonly role: string;
  readonly sessionID: string;
  readonly authority: RoleTopicAuthority;
  readonly topics: readonly string[];
}

export function createRoleTopicFollows(deps: RoleTopicFollowsDeps): RoleTopicFollows {
  const wanted = new Set<string>();
  const onlyRole = new Set<string>();
  const refused = new Map<string, Map<string, Set<string>>>();
  let openedFor:
    | { readonly role: string; readonly sessionID: string; readonly authority: RoleTopicAuthority }
    | undefined;
  let revision = 0;
  let owed = false;
  const ended = (role: string, sessionID: string): void => {
    revision += 1;
    const key = listenerRoleKey(role);
    const owners = refused.get(key);
    if (owners?.delete(sessionID) !== true) return;
    if (owners.size === 0) refused.delete(key);
  };
  const endedFor = (sessionID: string, keepRole?: string): void => {
    const keep = keepRole === undefined ? undefined : listenerRoleKey(keepRole);
    for (const [key, owners] of refused) {
      if (key === keep || !owners.delete(sessionID)) continue;
      if (owners.size === 0) refused.delete(key);
    }
    revision += 1;
  };
  const clear = (): readonly string[] => {
    revision += 1;
    const closed = [...onlyRole];
    wanted.clear();
    onlyRole.clear();
    openedFor = undefined;
    owed = false;
    return closed;
  };
  const close = (): readonly string[] => {
    const previous = openedFor;
    const closed = clear();
    if (previous !== undefined) deps.changed?.(previous, undefined);
    return closed;
  };
  const install = (
    { role, sessionID, authority, topics }: RoleOpening,
    kept: ReadonlySet<string>
  ): void => {
    const previous = openedFor;
    let carriedDebt = false;
    if (owed) {
      for (const subject of wanted) {
        if (kept.has(subject)) {
          carriedDebt = true;
          break;
        }
      }
    }
    if (previous !== undefined && listenerRoleKey(previous.role) === listenerRoleKey(role)) {
      for (const subject of wanted) {
        if (!kept.has(subject)) wanted.delete(subject);
      }
      for (const subject of onlyRole) {
        if (!kept.has(subject) || deps.owns(sessionID, subject)) onlyRole.delete(subject);
      }
    } else {
      wanted.clear();
      onlyRole.clear();
    }
    owed = carriedDebt;
    revision += 1;
    openedFor = { role, sessionID, authority };
    for (const topic of topics) {
      const subjects = expandSubscriptionTopics([topic]);
      const followedNow = deps.follow(topic, sessionID);
      const added = new Set(followedNow === FOLLOWED_FOR_OTHER_SESSION ? [] : followedNow);
      for (const subject of subjects) {
        if (!deps.owns(sessionID, subject)) onlyRole.add(subject);
        if (added.has(subject)) owed = true;
        wanted.add(subject);
      }
    }
    deps.changed?.(previous, { role, sessionID, authority, subjects: [...wanted] });
  };
  const prepareOpening = (
    role: string,
    sessionID: string,
    authority: RoleTopicAuthority = "unconfirmed"
  ) => {
    const before = revision;
    const configured = deps.roleTopics.topicsFor(role);
    const key = listenerRoleKey(role);
    const admits = (topic: string): boolean =>
      (authority !== "unconfirmed" || deps.admits(role, sessionID, topic)) &&
      !expandSubscriptionTopics([topic]).some((subject) =>
        refused.get(key)?.get(sessionID)?.has(subject)
      );
    const topics = configured.filter(admits);
    const subjects = expandSubscriptionTopics(topics);
    const kept = new Set(subjects);
    const dropped = [...onlyRole].filter((subject) => !kept.has(subject));
    const current = (): boolean =>
      before === revision && configured.every((topic) => admits(topic) === topics.includes(topic));
    return {
      subjects,
      dropped,
      current,
      commit: () => {
        if (!current()) return false;
        install({ role, sessionID, authority, topics }, kept);
        return true;
      },
    };
  };
  return {
    prepare: prepareOpening,
    open: (role, sessionID, authority) => {
      const opening = prepareOpening(role, sessionID, authority);
      opening.commit();
      return opening.dropped;
    },
    close,
    ended,
    endedFor,
    refuse: (role, sessionID, subjects) => {
      if (subjects.length === 0) return;
      const key = listenerRoleKey(role);
      let owners = refused.get(key);
      if (owners === undefined) {
        owners = new Map<string, Set<string>>();
        refused.set(key, owners);
      }
      let mask = owners.get(sessionID);
      if (mask === undefined) {
        mask = new Set<string>();
        owners.set(sessionID, mask);
      }
      const previous = openedFor;
      const addressed = previous?.sessionID === sessionID && listenerRoleKey(previous.role) === key;
      let changed = false;
      revision += 1;
      for (const subject of subjects) {
        mask.add(subject);
        if (!addressed || !wanted.delete(subject)) continue;
        onlyRole.delete(subject);
        changed = true;
      }
      if (changed && previous !== undefined)
        deps.changed?.(previous, { ...previous, subjects: [...wanted] });
    },
    claimOwn: (topic) => {
      const claimed: string[] = [];
      for (const subject of expandSubscriptionTopics([topic])) {
        if (onlyRole.delete(subject)) claimed.push(subject);
      }
      if (claimed.length > 0) revision += 1;
      return claimed;
    },
    releaseOwn: (subject) => {
      if (!wanted.has(subject) || onlyRole.has(subject)) return false;
      onlyRole.add(subject);
      revision += 1;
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
