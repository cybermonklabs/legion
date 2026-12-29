import { expandSubscriptionTopics } from "@legion/envoy-client/transport";
import { listenerRoleKey } from "../src/listener-role-name";
import {
  RoleAuthorityOwner,
  type RoleAuthorityEffect,
  type RoleAuthorityEvent,
  type Subjects,
} from "../src/role-authority";
import {
  createRoleTopicFollows,
  type RoleTopicFollows,
  type RoleTopics,
} from "../src/role-topics";

export interface RoleOwnerFixture {
  readonly owner: RoleAuthorityOwner;
  readonly topics: RoleTopicFollows;
  readonly followed: Set<string>;
  readonly events: RoleAuthorityEvent[];
  readonly effects: RoleAuthorityEffect[];
  readonly transition: (event: RoleAuthorityEvent) => readonly RoleAuthorityEffect[];
  readonly observeEffects: (observer: (effects: readonly RoleAuthorityEffect[], event: RoleAuthorityEvent) => void) => void;
  readonly observeNotices: (read: () => Readonly<Record<string, Subjects>>) => void;
  readonly owns: (session: string, subject: string) => boolean;
  readonly own: (session: string, subject: string, value: boolean) => void;
  readonly children: Set<string>;
  readonly releasing: Set<string>;
  readonly lineage: Map<string, Subjects>;
  readonly oweCleanup: (session: string) => void;
  readonly finishCleanup: (session: string) => void;
}

interface TopicFixtureOptions {
  readonly roleTopics: RoleTopics;
  readonly follow: (topic: string, session: string) => readonly string[];
  readonly owns: (session: string, subject: string) => boolean;
  readonly followed?: Set<string>;
}

const fixtures = new WeakMap<RoleTopicFollows, RoleOwnerFixture>();

export function roleFixtureOf(topics: RoleTopicFollows): RoleOwnerFixture {
  const fixture = fixtures.get(topics);
  if (fixture === undefined) throw new Error("role topics must share the test's authority owner");
  return fixture;
}

export function createFixtureRoleTopics(options: TopicFixtureOptions): RoleTopicFollows {
  const followed = options.followed ?? new Set<string>();
  const sessions = new Set(["ses_a"]);
  const rights = new Map<string, Map<string, boolean>>();
  const events: RoleAuthorityEvent[] = [];
  const effects: RoleAuthorityEffect[] = [];
  const releasing = new Set<string>();
  const lineage = new Map<string, Subjects>();
  let observer: ((effects: readonly RoleAuthorityEffect[], event: RoleAuthorityEvent) => void) | undefined;
  let readNotices: (() => Readonly<Record<string, Subjects>>) | undefined;
  const children = new Set<string>();
  const owns = (session: string, subject: string): boolean =>
    rights.get(session)?.get(subject) ?? options.owns(session, subject);
  const subjects = [...new Set(options.roleTopics.roles().flatMap((role) =>
    expandSubscriptionTopics(options.roleTopics.topicsFor(role))))];
  const owner = new RoleAuthorityOwner({
    sessions: [],
    topics: Object.fromEntries(options.roleTopics.roles().map((role) => [role, options.roleTopics.topicsFor(role)])),
    canonical: {}, shortForms: {}, lineage: {}, canonicalOf: listenerRoleKey,
    continues: (session) => lineage.get(session) ?? [],
    readsRowRole: true,
    rereadsAbandonedHolder: true,
  }, "ses_a", () => ({
    children: [...children], registering: undefined, registered: [], releasing: [...releasing],
    followed: [...followed],
    rights: Object.fromEntries([...sessions].map((session) => [session,
      [...new Set([...subjects, ...(rights.get(session)?.keys() ?? [])])].filter((subject) => owns(session, subject))])),
    notices: readNotices?.(),
  }));
  const transition = (event: RoleAuthorityEvent): readonly RoleAuthorityEffect[] => {
    if ("session" in event) sessions.add(event.session);
    if ("to" in event) sessions.add(event.to);
    events.push(event);
    const result = owner.apply(event);
    effects.push(...result);
    for (const effect of result) {
      if (effect.kind === "follow") {
        options.follow(effect.subject, owner.state.local);
        followed.add(effect.subject);
      } else if (effect.kind === "unfollow") followed.delete(effect.subject);
    }
    if (event.kind === "arrival")
      for (const subject of subjects)
        if (owns(event.session, subject)) {
          options.follow(subject, event.session);
          followed.add(subject);
        }
    observer?.(result, event);
    return result;
  };
  const production = createRoleTopicFollows({ owner: () => owner, transition, owns });
  const arrive = (session: string): void => {
    sessions.add(session);
    if (owner.state.local !== session) transition({ kind: "arrival", session });
  };
  const own = (session: string, subject: string, value: boolean): void => {
    let overrides = rights.get(session);
    if (overrides === undefined) {
      overrides = new Map();
      rights.set(session, overrides);
    }
    overrides.set(subject, value);
    sessions.add(session);
    transition({ kind: "independentChanged", session });
  };
  const topics: RoleTopicFollows = {
    ...production,
    prepare: (role, session, authority) => {
      arrive(session);
      return production.prepare(role, session, authority);
    },
    open: (role, session, authority) => {
      arrive(session);
      return production.open(role, session, authority);
    },
    claimOwn: (topic) => {
      const claimed = production.claimOwn(topic);
      const projection = owner.state.projection;
      if (projection !== undefined)
        for (const subject of claimed) own(projection.session, subject, true);
      return claimed;
    },
    releaseOwn: (subject) => {
      const projection = owner.state.projection;
      if (projection === undefined || !projection.subjects.includes(subject) || !owns(projection.session, subject)) return false;
      own(projection.session, subject, false);
      return true;
    },
  };
  const fixture: RoleOwnerFixture = {
    owner, topics, followed, events, effects, transition, owns, own, children, releasing, lineage,
    observeEffects: (next) => { observer = next; },
    observeNotices: (read) => { readNotices = read; },
    oweCleanup: (session) => {
      transition({ kind: "registrationAnswer", registration: {
        by: "state", session, visit: owner.state.visit,
        carried: ["notifications.team.retired-opening"], contributed: [],
        projectionRole: undefined, scope: undefined,
      }, answer: { kind: "unanswered" } });
    },
    finishCleanup: (session) => {
      transition({ kind: "pass", heartbeat: false });
      if (owner.state.pass?.step.at !== "interest")
        transition({ kind: "recoveryStart", session, refreshing: true });
      transition({ kind: "interestRead", actor: "pass", current: true, row: [] });
      if (owner.state.pass?.step.at === "holder")
        transition({ kind: "holderRead", actor: "pass", current: true, answer: { known: true, holder: null } });
      transition({ kind: "recoveryRestored", release: [] });
      if (owner.state.pass?.step.at === "recoveryCleanup")
        transition({ kind: "unregisterAnswer", target: "pass", current: true, ok: true });
      transition({ kind: "taskEnd", actor: "pass", session });
    },
  };
  fixtures.set(topics, fixture);
  return topics;
}
