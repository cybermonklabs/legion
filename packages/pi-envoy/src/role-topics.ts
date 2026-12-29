import {
  reachesPrivateStreamSubject,
  STORED_TOPIC_KINDS,
} from "@legion/envoy-client/stream-topics";
import { expandSubscriptionTopics } from "@legion/envoy-client/transport";
import { listenerRoleKey, listenerRoleName } from "./listener-role-name";
import {
  expandTopic,
  openingSubjects,
  type RoleAuthorityEvent,
  type RoleAuthorityOwner,
} from "./role-authority";

export const ROLE_TOPICS_VAR = "ENVOY_ROLE_TOPICS";

export interface RoleTopics {
  readonly topicsFor: (role: string) => readonly string[];
  readonly names: (subject: string) => boolean;
  readonly roles: () => readonly string[];
  readonly error?: string;
}

const NONE: readonly string[] = [];
const NOTHING: RoleTopics = { topicsFor: () => NONE, names: () => false, roles: () => NONE };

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
    roles: () => [...byRole.keys()],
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

export interface RoleTopicFollowsDeps {
  readonly owner: () => RoleAuthorityOwner;
  readonly transition: (event: RoleAuthorityEvent) => void;
  readonly owns: (session: string, subject: string) => boolean;
}

export function createRoleTopicFollows(deps: RoleTopicFollowsDeps): RoleTopicFollows {
  const prepare = (role: string, sessionID: string, authority: RoleTopicAuthority = "unconfirmed") => {
    const owner = deps.owner();
    const state = owner.state;
    const read = owner.readStart(sessionID);
    const subjects = openingSubjects(state, sessionID, role, authority);
    const previous = state.projection;
    const dropped = previous?.subjects.filter((subject) => !deps.owns(previous.session, subject) && !subjects.includes(subject)) ?? [];
    const current = () => owner.current(read);
    return {
      subjects,
      dropped,
      current,
      commit: () => {
        if (!current()) return false;
        deps.transition({ kind: "roleOpening", role, session: sessionID, authority });
        return true;
      },
    };
  };
  return {
    prepare,
    open: (role, session, authority) => {
      const opening = prepare(role, session, authority);
      opening.commit();
      return opening.dropped;
    },
    close: () => {
      const projection = deps.owner().state.projection;
      if (projection === undefined) return [];
      const closed = projection.subjects.filter((subject) => !deps.owns(projection.session, subject));
      deps.transition({ kind: "roleOpeningClosed", session: projection.session });
      return closed;
    },
    ended: (role, session) => deps.transition({ kind: "roleOpeningEnded", role, session }),
    endedFor: (session, keepRole) => deps.transition({ kind: "openingsEnded", session, keepRole }),
    refuse: (role, session, subjects) => deps.transition({ kind: "roleSubjectsRefused", role, session, subjects }),
    claimOwn: (topic) => {
      const projection = deps.owner().state.projection;
      return projection === undefined ? [] : expandTopic(topic).filter((subject) => projection.subjects.includes(subject) && !deps.owns(projection.session, subject));
    },
    releaseOwn: (subject) => {
      const projection = deps.owner().state.projection;
      return projection !== undefined && projection.subjects.includes(subject) && deps.owns(projection.session, subject);
    },
    role: () => {
      const projection = deps.owner().state.projection;
      return projection === undefined ? undefined : { role: projection.role, sessionID: projection.session, authority: projection.authority };
    },
    has: (subject) => deps.owner().state.projection?.subjects.includes(subject) ?? false,
    roleOnly: (subject) => {
      const projection = deps.owner().state.projection;
      return projection !== undefined && projection.subjects.includes(subject) && !deps.owns(projection.session, subject);
    },
    subjects: () => deps.owner().state.projection?.subjects ?? [],
    owed: () => deps.owner().state.registrationOwed,
    registered: (subjects) => deps.transition({ kind: "registrationCarried", subjects }),
  };
}
