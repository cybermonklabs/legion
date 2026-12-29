/** A sorted set of exact subjects or registry forms. */
export type Subjects = readonly string[];

/** A hold's topic authority; `withdrawn` is a hold a holder read contradicted. */
export type Authority = "confirmed" | "continuing" | "unconfirmed" | "withdrawn";

/** The authority an installed projection was opened with. */
export type OpeningAuthority = "confirmed" | "continuing" | "unconfirmed";

/** Where a hold's topics stand. */
export type Phase = "open" | "withheld" | "displaced" | "closed";

/** The newest role record of a transcript: a role, an explicit `null` (no role), or no record. */
export type RecordedRole = string | null | undefined;

/** The process that wrote a role record, by its `client_instance_id`: this one (or none named), or another. */
export type Writer = "own" | "other";

/** The process's configuration: configured topics per canonical role, role spellings, short registry forms, and the session each forked session continues. */
export interface RoleConfig {
  readonly sessions: readonly string[];
  readonly topics: Readonly<Record<string, Subjects>>;
  readonly canonical: Readonly<Record<string, string>>;
  readonly shortForms: Readonly<Record<string, string>>;
  readonly lineage: Readonly<Record<string, string>>;
  /** The canonical identity of any role spelling, for a process whose configuration cannot list them all. */
  readonly canonicalOf?: (role: string) => string;
  /** The subject any registry form names, for a process whose configuration cannot list them all. */
  readonly subjectOf?: (form: string) => string;
  /** The sessions a session continues, nearest first, for a process that learns them as sessions switch. */
  readonly continues?: (session: string) => Subjects;
  /** The pod's launch role (`ENVOY_SESSION_ROLE`) and the session it belongs to (`ENVOY_SESSION_ROLE_SESSION`), when set. */
  readonly launch?: { readonly role: string; readonly session: string | undefined };
  /** Whether inbound messages are on; with them off, a settlement decides with no claim. Absent means on. */
  readonly inbound?: boolean;
  /** Whether a settlement whose session wants no role by record, hold or launch reads the role its lineage's listener rows name, and a recovery takes it from its own row. Absent means no; the code does. */
  readonly readsRowRole?: boolean;
  /** Whether a settlement with no hold of the wanted role reads the role's holder and supersedes a holder in the session's lineage. Absent means no; the code does. */
  readonly readsLineageHolder?: boolean;
  /** Whether role records name the process that wrote them, so that after a restart every record is another process's. Absent means no; the code's do. */
  readonly recordsCarryWriter?: boolean;
  /** Whether a soft claim refused by a session this process gave up reads the role again for that holder's `last_seen`. Absent means no; the code does. */
  readonly rereadsAbandonedHolder?: boolean;
}

/** The process's one hold slot. */
export interface Hold {
  readonly role: string;
  readonly session: string;
  readonly authority: Authority;
  readonly phase: Phase;
  readonly automatic: boolean;
}

/** The one installed role projection of the process. */
export interface Projection {
  readonly role: string;
  readonly session: string;
  readonly authority: OpeningAuthority;
  readonly subjects: Subjects;
}

/** A session's saved opening proof. */
export interface Proof {
  readonly role: string;
  readonly subjects: Subjects;
}

/** The witness of an unheld projection, valid by value. */
export interface Witness {
  readonly role: string;
  readonly session: string;
  readonly visit: number;
  readonly recordedRole: RecordedRole;
  readonly subjects: Subjects;
}

/** The project-refusal exclusion of one session and visit; `id` names the scope object a pass reads. */
export interface Exclusion {
  readonly id: number;
  readonly owner: string;
  readonly visit: number;
  readonly subjects: Subjects;
  readonly applied: boolean;
}

/** The state the process keeps for one session. */
export interface SessionRecord {
  readonly transcript: RecordedRole;
  /** Which process wrote the newest role record: this one, or one that names none (`own`), or another (`other`). */
  readonly writer: Writer;
  /** Whether the newest role record names this session with the launch role as its `launch_role`: a move made under the launch. */
  readonly underLaunch: boolean;
  /** Whether the session's transcript has no entries at all. */
  readonly blank: boolean;
  readonly debt: Subjects;
  readonly proof: Proof | undefined;
  readonly masks: Readonly<Record<string, Subjects>>;
  readonly contradicted: Subjects;
  readonly refusedRole: string | undefined;
  /** What a registration of this session may have landed with, after its pass was abandoned or its answer was lost, until the listener accepts a later registration of the session. */
  readonly landed: Subjects;
  /** What a landed or possibly landed capture of a pass of this session carried into the session's row, the role subjects a pass's recovery read found there that the session has no right to, and the role subjects a project 403 refused that the session's last accepted registration carried, until a pass of the session ends its settlement (with `claimWaitsForRefusedRow`, one that leaves no row check of the session owed); a claim of a role whose target lacks one of them waits for it. */
  readonly settling: Subjects;
  /** Whether no registration of this session has been accepted since this process started after a restart: until one is, a request of the previous process may still land in the session's row (K12). */
  readonly unfenced: boolean;
  /** Whether no recovery read of this session's row has been accepted after its fence since this process started after a restart: until one is, the stale-row wait is undecided. */
  readonly rowUnread: boolean;
}

/** Which process of the holder session a claim names, when it is not this process: one whose claim has lapsed, or one that still renews it. */
export type HoldingProcess = "lapsed" | "renewed";

/** The hand-back obligations, one instance `canonical role@session#n` per recorded hold; `named` gives, per `canonical role@session`, the other process a hand-back names when a holder read derived it. */
export interface Obligations {
  readonly pending: Subjects;
  readonly abandoned: Subjects;
  readonly superseded: Subjects;
  readonly named: Readonly<Record<string, HoldingProcess>>;
  readonly roles?: Readonly<Record<string, string>>;
  /** The abandoned instances whose holder's `last_seen` a refused claim's re-read recorded. */
  readonly seen: Subjects;
}

/** A role claim in flight. */
export interface Claim {
  readonly role: string;
  readonly session: string;
  readonly soft: boolean;
  readonly previousRole: string | undefined;
  readonly previousSession: string | undefined;
}

/** A recovery opening prepared before its cleanup. */
export interface PreparedOpening {
  readonly role: string;
  readonly authority: OpeningAuthority;
  readonly subjects: Subjects;
}

/** What a recovery pass read before its cleanup. */
export interface RecoveryReads {
  readonly row: Subjects | undefined;
  /** The registry keys the read found, as stored, so short keys stay apart from canonical topics. */
  readonly keys: Subjects | undefined;
  readonly wanted: string | undefined;
  readonly holderKnown: boolean;
  readonly roleAtRead: RecordedRole;
  readonly opening: PreparedOpening | undefined;
}

/** The await a reconcile pass stands at. */
export type PassStep =
  | { readonly at: "interest" }
  | {
      readonly at: "holder";
      readonly row: Subjects | undefined;
      readonly keys: Subjects | undefined;
      readonly wanted: string;
      readonly roleAtRead: RecordedRole;
    }
  | {
      readonly at: "recoveryCleanup";
      readonly reads: RecoveryReads;
      readonly subjects: Subjects;
      readonly removed: Subjects;
      readonly surviving: Subjects;
      readonly request: Subjects;
    }
  | { readonly at: "recovered"; readonly reads: RecoveryReads }
  | { readonly at: "lane" }
  | { readonly at: "register" }
  | { readonly at: "moves"; readonly registered: boolean }
  | {
      readonly at: "settleRelease";
      readonly instance: string;
      readonly seen: Subjects;
      readonly registered: boolean;
      readonly desired: string | undefined;
      readonly unknown: boolean;
    }
  | {
      /** The settlement reads the listener rows of its lineage, nearest first, for the role one names. */
      readonly at: "rowRole";
      readonly registered: boolean;
      readonly lineage: Subjects;
      readonly failed: boolean;
    }
  | {
      /** The settlement reads the wanted role's holder, to supersede a holder in its lineage. */
      readonly at: "lineageHolder";
      readonly desired: string;
    }
  | {
      /** A soft claim refused by a session this process gave up reads the role again for that holder's `last_seen`. */
      readonly at: "reapRead";
      readonly claim: Claim;
      readonly desired: string;
      readonly holder: string;
      readonly instance: string;
      readonly decided: boolean;
    }
  | { readonly at: "again" }
  | { readonly at: "reassertRead"; readonly role: string }
  | { readonly at: "reassertClaim"; readonly role: string; readonly claim: Claim }
  | {
      readonly at: "claim";
      readonly claim: Claim;
      readonly desired: string;
      /** The session the claim names as superseded. */
      readonly supersedes?: string;
    }
  | { readonly at: "rowRead"; readonly decision: Decision | undefined }
  | { readonly at: "roles" }
  | { readonly at: "fence" }
  | {
      readonly at: "settleCleanup";
      readonly subjects: Subjects;
      readonly removed: Subjects;
      readonly surviving: Subjects;
      readonly request: Subjects;
    };

/** A settled role decision, with the process's role-decision count when it was taken. */
export interface Decision {
  readonly role: string | undefined;
  readonly revision: number;
}

/** A reconcile pass on the passes queue, bound to the visit it started in. */
export interface Pass {
  readonly kind: "pass";
  readonly session: string;
  readonly visit: number;
  readonly heartbeat: boolean;
  readonly live: boolean;
  readonly opening: boolean;
  readonly refreshing: boolean;
  readonly sawScope: number | undefined;
  /** The role the pass's last row read named (`null` for none), when the wanted role fell to it. */
  readonly rowRole?: string | null;
  readonly step: PassStep;
}

/** An explicit `envoy_role_set` claim on the role-moves queue, bound to the visit it started in. */
export interface Move {
  readonly kind: "move";
  readonly claim: Claim;
  readonly visit: number;
  readonly live: boolean;
}

/** A registration the module captured: what it carries, the projection it contributes and the exclusion it read. */
export interface Registration {
  readonly by: "pass" | "again" | "tool" | "state" | "fence";
  readonly session: string;
  readonly visit: number;
  readonly carried: Subjects;
  readonly contributed: Subjects;
  readonly projectionRole: string | undefined;
  readonly scope: number | undefined;
  /** The topics a subscribe tool's registration holds its topic turns for (`inTopicTurns`, `envoy.ts:7912`). */
  readonly requested?: Subjects;
  /** Subjects refused in earlier sends and not admitted or acquired again afterward. */
  readonly refused?: Subjects;
  readonly refusedAt?: Readonly<Record<string, number>>;
}

/** A listener removal the module asks for outside a pass. */
export interface Removal {
  readonly session: string;
  readonly subjects: Subjects;
  readonly kind: "cleanup" | "replayed" | "tool" | "released";
}

/** A listener removal request the module decided to send: the subjects it removes and the registry forms it names. */
export interface Unregister {
  readonly session: string;
  readonly subjects: Subjects;
  readonly request: Subjects;
  readonly removal: Removal["kind"];
  /** Whether the request was sent with the session's short-key map. */
  readonly mapped: boolean;
}

/** The whole state of the role-topic authority lifecycle of one process. */
export interface RoleAuthorityState {
  readonly config: RoleConfig;
  readonly host: string;
  readonly local: string;
  readonly visit: number;
  readonly visitOpened: boolean;
  readonly stopped: boolean;
  readonly hold: Hold | undefined;
  readonly projection: Projection | undefined;
  /** The code's follow set of the local session, as the step starts plus the follows and unfollows the step asks for; an input, never decided here for a subject no role names. */
  readonly followed: Subjects;
  /** Each session's independent rights (recorded, accepted and pending in the visit) as the code reports them when the step starts; an input. */
  readonly rights: Readonly<Record<string, Subjects>>;
  /** Per session, the subjects subscribes credited to it while a move no session event announced kept the host off the local session; the local follow set holds them until a pass on the local session or a session change undoes the window. */
  readonly hostCredits: Readonly<Record<string, Subjects>>;
  readonly witness: Witness | undefined;
  readonly exclusion: Exclusion | undefined;
  readonly shortRegistry: { readonly session: string; readonly forms: Subjects } | undefined;
  readonly obligations: Obligations;
  readonly interestRowCheck: string;
  readonly roleRowCheck: string;
  readonly registrationOwed: boolean;
  /** Whether the holders of the configured roles still have to be read since the process restarted: until every read is known and no unwanted role of the host session is held by a process that still renews it. */
  readonly rolesReadOwed: boolean;
  /** Whether this process followed another one (a restart), so each session it hosts reads the holders of the configured roles once. */
  readonly restarted: boolean;
  /** The sessions whose role holders this process read, all known, since its restart. */
  readonly rolesRead: Subjects;
  readonly serial: number;
  readonly roleDecisions: number;
  readonly admitted: Readonly<Record<string, number>>;
  /** The session whose role the last settlement settled (`markRoleSettled`); a settlement of another session reads its lineage's rows for a row role. */
  readonly settled: string;
  readonly sessions: Readonly<Record<string, SessionRecord>>;
  readonly pass: Pass | undefined;
  readonly move: Move | undefined;
  /** The one abandoned task kept only when a guard that ends it at once is off. */
  readonly abandoned: Pass | Move | undefined;
  /** The claims an ended task left in flight, until each is answered or lost. */
  readonly lateClaims: readonly Claim[];
  /** The registration an abandoned pass left in flight: no task reads its answer. */
  readonly orphaned: Registration | undefined;
  readonly predecessor?: { readonly session: string; readonly role: string; readonly previous: string };
  /** Whether the stop's release waits for the claims in flight at its start. */
  readonly stopping: boolean;
  /** The listener removals this process asked for, queued or in flight, until each is answered or its send drops it. */
  readonly removals: readonly Removal[];
}

/**
 * What the code's environment tells a decision at the moment it is taken. The rules are safe for every environment that meets this contract:
 * - K1: a read whose session got an addressed change after the read began arrives marked not current; any other read may too.
 * - K2: a stopped or abandoned task's later steps are refused.
 * - K3: a removal the module asks for is either sent or stays owed, and each answer comes once.
 * - K4: an owed child release stays owed until a successful answer, across host moves and switches.
 * - K5: a registration carries exactly the module's capture set; the consumer follows the requested set from the send and the accepted set after acceptance; after a definite refusal (a 400, or a 403 for the topic or its project) it follows the last accepted set less each topic the refusal names; after an uncertain answer (a 503, a lost answer or a transport failure) it follows the requested set until a settled answer; a refusal cancels no recorded right.
 * - K6: a frame is written only if the live-right query holds at the write.
 * - K7: a hand-back answer clears only its own instance.
 * - K8: healthy heartbeats and answers eventually come.
 * - K9: after a process restart, no hand-back obligation is known.
 * - K10: a holder read names the process the holder's claim names.
 * - K11: a release that names the holding process frees the claim.
 * - K12: the listener refuses a registration or unsubscribe whose `interest_order` is below the stored one (409 `interest_order_superseded`), stores the order of every numbered request above the stored one, and applies a request with no order as before; the client reuses a heartbeat's number while its body is unchanged and no unsubscribe or hand-back was sent since. So within one process the listener applies a session's subscribes and unsubscribes in send order (one rising counter). Across two processes of one session it does so under the clock assumption of Plans v216 and v217 (a new pod's clock is behind the old pod's by less than the gap between the old process's last send and the new process's first), so a request of the previous process lands only until the new process's first write of the row is stored (Plan v226).
 * - K13: a lapsed holder's claim is retained and the role's messages are kept until another session claims the role; a lapse never releases a claim (tested by the contract suite; Plan v211).
 */
export interface Surroundings {
  /** The subjects a child of the local session holds, as the step starts; a step that changes the local session captures none of them for the new one. */
  readonly children: Subjects;
  /** The registration the lane has in flight. */
  readonly registering: Registration | undefined;
  /** The subjects of the local session's last accepted registration. */
  readonly registered: Subjects;
  /** The hand-back instances whose release is in flight. */
  readonly releasing: Subjects;
  /** The local session's follow set, less the agent, plugin-notice and private-stream subjects the code keeps itself. */
  readonly followed: Subjects;
  /** Each session's independent rights: recorded, accepted and pending in the visit. */
  readonly rights: Readonly<Record<string, Subjects>>;
  /** Plugin notice subjects protected for their addressed session until its role ends. */
  readonly notices?: Readonly<Record<string, Subjects>>;
  /** The sessions the code keeps a session record for; an opening pass of a session with a blank transcript and no record reads no row. */
  readonly recorded?: Subjects;
}

/** A holder read: unknown (503), or a known holder, `null` when the listener names none (404); `process` is set when the claim names another process of the holder session. */
export type HolderAnswer =
  | { readonly known: false }
  | { readonly known: true; readonly holder: string | null; readonly process?: HoldingProcess };

/** A claim answer: 200, 409 naming a holder, or no answer. */
export type ClaimAnswer =
  | { readonly kind: "claimed" }
  | { readonly kind: "held"; readonly holder: string }
  | { readonly kind: "unanswered" };

/** A registration answer: accepted, a project 403 naming subjects, unanswered after a send, or not sent. */
export type RegistrationAnswer =
  | { readonly kind: "accepted" }
  | { readonly kind: "superseded" }
  | { readonly kind: "refused"; readonly subjects: Subjects }
  | { readonly kind: "unanswered" }
  | { readonly kind: "notSent" };

/** The task an answer continues. */
export type Actor = "pass" | "move" | "abandoned";

/** One event at an await boundary or an actor's start. A read, and a recovery cleanup's answer, carries whether it is current: the environment marks it not current when its session got an addressed change after it began, and may mark any other one not current too. */
export type RoleAuthorityEvent =
  | { readonly kind: "switch"; readonly to: string }
  | { readonly kind: "moveTo"; readonly to: string }
  | {
      readonly kind: "transcript";
      readonly session: string;
      readonly role: RecordedRole;
      /** The newest record's writer; absent means this process. */
      readonly writer?: Writer;
      /** Whether the newest record is a move made under the launch; absent means no. */
      readonly underLaunch?: boolean;
      /** Whether the transcript has no entries at all; absent means it has some. */
      readonly blank?: boolean;
    }
  | { readonly kind: "pass"; readonly heartbeat: boolean; readonly inboundFailed?: boolean }
  | { readonly kind: "recoveryStart"; readonly session: string; readonly refreshing: boolean }
  | {
      readonly kind: "taskEnd";
      readonly actor: "pass" | "move";
      readonly session: string;
    }
  | {
      readonly kind: "registrationCapture";
      readonly by: Registration["by"];
      readonly session: string;
      readonly requested?: Subjects;
    }
  | { readonly kind: "captureCheck"; readonly session: string }
  | { readonly kind: "checkUnwantedRole"; readonly session: string }
  | { readonly kind: "roleOpening"; readonly role: string; readonly session: string; readonly authority: OpeningAuthority }
  | { readonly kind: "roleOpeningClosed"; readonly session: string }
  | { readonly kind: "roleOpeningEnded"; readonly role: string; readonly session: string }
  | { readonly kind: "roleSubjectsRefused"; readonly role: string; readonly session: string; readonly subjects: Subjects }
  | { readonly kind: "registrationCarried"; readonly subjects: Subjects }
  | { readonly kind: "holdRecorded"; readonly role: string; readonly session: string }
  | { readonly kind: "settleObligations"; readonly role: string | undefined; readonly instances?: Subjects }
  | { readonly kind: "releaseHold"; readonly role: string; readonly session: string }
  | { readonly kind: "acquiredSubjects"; readonly session: string; readonly subjects: Subjects }
  | { readonly kind: "childEnd"; readonly subjects: Subjects }
  | { readonly kind: "recoveryUnavailable"; readonly session: string }
  | { readonly kind: "arrival"; readonly session: string }
  | { readonly kind: "handBackRecorded"; readonly role: string; readonly session: string }
  | { readonly kind: "refusalCleared"; readonly session: string }
  | { readonly kind: "holdContradicted"; readonly session: string; readonly role: string }
  | { readonly kind: "roleSettled"; readonly session: string }
  | { readonly kind: "registrationStarted"; readonly session: string; readonly subjects: Subjects }
  | { readonly kind: "openingsEnded"; readonly session: string; readonly keepRole?: string }
  | { readonly kind: "claimMoved"; readonly claim: Claim }
  | { readonly kind: "noticeEnded"; readonly session: string; readonly subjects: Subjects }
  | { readonly kind: "independentChanged"; readonly session: string }
  | {
      readonly kind: "abandonedHolderRead";
      readonly claim: Claim;
      readonly holder: string;
      readonly instance: string;
      readonly current: boolean;
      readonly answer: HolderAnswer;
      readonly lastSeen: "same" | "changed" | undefined;
    }
  | { readonly kind: "reassert"; readonly session: string; readonly role: string }
  | { readonly kind: "reconnect" }
  | {
      readonly kind: "roleSet";
      readonly role: string;
      readonly soft?: boolean;
      /** The session the claim names as superseded, which the Legion plugin's claim passes; absent for `envoy_role_set`. */
      readonly replaces?: string;
    }
  | {
      readonly kind: "subscribe";
      readonly topic: string;
      /** The session the code credits the subscription to, whose live exclusion the acquisition narrows. */
      readonly session: string;
    }
  | {
      readonly kind: "unsubscribe";
      /** The subjects the code unfollowed: the call's topics less those `unsubscribeKeeps` keeps. */
      readonly subjects: Subjects;
    }
  | {
      /** The code restored and adopted the recovering session's independent follows; `release` names the row subjects its ledger lists as unfollowed that the recovery asks to remove. */
      readonly kind: "recoveryRestored";
      readonly release: Subjects;
    }
  | { readonly kind: "removal"; readonly subject: string }
  | { readonly kind: "childStart"; readonly subject: string }
  | { readonly kind: "capture" }
  | { readonly kind: "rebind"; readonly startPass?: boolean }
  | { readonly kind: "deadline"; readonly actor: "pass" | "move" }
  | {
      readonly kind: "interestRead";
      readonly actor: Actor;
      readonly current: boolean;
      readonly row: Subjects | undefined;
      /** The role whose topic the row holds, or `null` for none; absent means none. Read only when the row is known. */
      readonly rowRole?: string | null;
    }
  | {
      readonly kind: "holderRead";
      readonly actor: Actor;
      readonly current: boolean;
      readonly answer: HolderAnswer;
      /** At a refused claim's re-read of an abandoned holder: whether its `last_seen` is the one recorded or has changed; absent means unknown. */
      readonly lastSeen?: "same" | "changed";
    }
  | { readonly kind: "claimSend"; readonly claim: Claim }
  | { readonly kind: "claimAnswer"; readonly actor: Actor; readonly claim?: Claim; readonly answer: ClaimAnswer }
  | { readonly kind: "lateClaimAnswer"; readonly claim: Claim; readonly answer: ClaimAnswer }
  | {
      readonly kind: "rolesRead";
      readonly actor: Actor;
      readonly current: boolean;
      readonly holders: Readonly<Record<string, HolderAnswer>>;
    }
  | {
      readonly kind: "registrationAnswer";
      readonly registration: Registration;
      readonly answer: RegistrationAnswer;
    }
  | { readonly kind: "resume" }
  | { readonly kind: "removalSend"; readonly removal: Removal }
  | {
      readonly kind: "unregisterAnswer";
      readonly target: Actor | Unregister;
      readonly ok: boolean;
      readonly superseded?: boolean;
      readonly current: boolean;
    }
  | {
      readonly kind: "releaseAnswer";
      readonly key: string;
      readonly ok: boolean;
      readonly superseded?: boolean;
    }
  | { readonly kind: "shutdown" }
  | { readonly kind: "releaseDeadline" }
  | { readonly kind: "restart" };

/** Why a session's proof or mask for a role ends. */
export type EndReason =
  | "end"
  | "transfer"
  | "refusal"
  | "unwanted"
  | "grant"
  | "grantOther"
  | "replaced"
  | "insufficient";

/** What a step asks the code to do. */
export type RoleAuthorityEffect =
  | { readonly kind: "follow"; readonly subject: string }
  | { readonly kind: "unfollow"; readonly subject: string; readonly automatic: boolean }
  | {
      readonly kind: "carry";
      readonly from: string;
      readonly to: string;
      readonly subjects: Subjects;
    }
  | {
      readonly kind: "admit";
      readonly session: string;
      readonly role: string;
      readonly authority: OpeningAuthority;
      readonly subjects: Subjects;
    }
  | {
      /** A recovery read its row: the code restores the session's independent follows outside `excluded`, asks to release the row subjects its ledger lists as unfollowed outside `opening`, and adopts unknown row keys. */
      readonly kind: "recovered";
      readonly session: string;
      readonly row: Subjects | undefined;
      readonly keys: Subjects | undefined;
      readonly opening: Subjects;
      readonly excluded: Subjects;
    }
  | { readonly kind: "readInterest"; readonly session: string }
  | { readonly kind: "readHolder"; readonly role: string }
  | { readonly kind: "readRoles"; readonly session: string; readonly roles: Subjects }
  | {
      readonly kind: "claim";
      readonly session: string;
      readonly role: string;
      readonly soft: boolean;
      readonly automatic: boolean;
      readonly previousSession: string | undefined;
    }
  | { readonly kind: "register"; readonly registration: Registration }
  | ({ readonly kind: "unregister" } & Unregister)
  | { readonly kind: "remove"; readonly removal: Removal }
  | { readonly kind: "deregister"; readonly session: string }
  | { readonly kind: "release"; readonly key: string; readonly names?: HoldingProcess; readonly role?: string; readonly warningRole?: string }
  | { readonly kind: "adopt"; readonly key: string }
  | {
      readonly kind: "ended";
      readonly session: string;
      readonly role: string;
      readonly reason: EndReason;
    }
  | {
      readonly kind: "handBackAll";
      readonly keys: Subjects;
      readonly named: Readonly<Record<string, HoldingProcess>>;
      readonly roles?: Readonly<Record<string, string>>;
    }
  | { readonly kind: "recordRole"; readonly session: string; readonly role: string }
  | { readonly kind: "decided"; readonly session: string; readonly role: string | undefined };

/** The guards of the lifecycle, each named for the rule it switches; all are on in `NEW_RULES`. */
export interface Rules {
  /** A withheld or displaced hold opens once its debt outside the target settles, while its session holds it with topic authority and is the host. */
  readonly openSettledHold: boolean;
  /** Switch carriage uses the holder's admitted, open subjects, not its authority set. */
  readonly carryAdmittedOnly: boolean;
  /** Switch carriage never crosses the arriving session's own mask. */
  readonly carryExcludesArrivingMask: boolean;
  /** A capture registers the admitted, open role subjects: it never adds a subject of a withheld hold, or any other followed role subject without an admitted right, that the listener row lacks. */
  readonly captureAdmittedOnly: boolean;
  /** A capture keeps every followed role subject the listener row already holds (the session's last accepted registration): only a subject the row lacks waits for its admission. */
  readonly captureKeepsRowSubjects: boolean;
  /** A stale capture never unfollows or queues the removal of a subject its session's hold holds. */
  readonly captureSparesHeldSubjects: boolean;
  /** The heartbeat's holder read decides like recovery's. */
  readonly heartbeatReadDecides: boolean;
  /** `envoy_unsubscribe` keeps a subject the session's hold holds, open or withheld. */
  readonly unsubscribeKeepsHeld: boolean;
  /** A transcript change checks the installed opening at once, so recovery is owed before the opening's witness can become valid again. */
  readonly treeChangeChecksOpening: boolean;
  /** A contradiction also unfollows the withdrawn hold's held subjects, not only its projection's. */
  readonly contradictionClosesHeldSubjects: boolean;
  /** A contradiction also unfollows the subjects its session carries from another session's hold of the role it continues. */
  readonly contradictionClosesCarriedSubjects: boolean;
  /** Recovery's opening branch removes the owed cleanup before it installs the opening. */
  readonly openingRecoveryCleans: boolean;
  /** Recovery's no-opening branch removes the owed cleanup. */
  readonly noOpeningRecoveryCleans: boolean;
  /** An unconfirmed hold installs nothing until a witnessed recovery admits it. */
  readonly unconfirmedHoldWaitsForWitness: boolean;
  /** Every failed automatic listener removal keeps a retry owed: a failed tool or replayed removal is queued again and sent as itself, not owed; another failed removal owes a recovery (Plans v230, v234). */
  readonly everyFailedCleanupRetried: boolean;
  /** Every listener removal request is exact. */
  readonly removalRequestsExact: boolean;
  /** Automatic removal spares the subjects the session's hold holds. */
  readonly cleanupProtectsHold: boolean;
  /** Automatic removal outside recovery spares the surviving admitted projection. */
  readonly cleanupProtectsProjection: boolean;
  /** Automatic removal spares independent rights. */
  readonly cleanupProtectsIndependent: boolean;
  /** Listener removal spares a child's interest. */
  readonly listenerRemovalSparesChildren: boolean;
  /** Parent removal does not keep a follow only a child holds. */
  readonly parentRemovalIgnoresChildren: boolean;
  /** A failed cleanup's child exemption waits for its current check: a task that stopped acting, or a recovery answer marked not current, keeps the whole debt, and a current recovery clears it only when the session's child holds every subject it failed to remove. */
  readonly childExemptionAtAnswer: boolean;
  /** A read naming another holder withdraws admission. */
  readonly otherHolderWithdraws: boolean;
  /** A contradiction withdraws the hold and keeps its obligation instead of ending it. */
  readonly contradictionKeepsHold: boolean;
  /** A contradicted role cannot restore from saved proof. */
  readonly contradictionBlocksRestore: boolean;
  /** A recovery read, or a recovery cleanup answer, that arrives marked not current is rejected. */
  readonly rejectStaleObservations: boolean;
  /** A heartbeat reassert's holder read that arrives marked not current is rejected. */
  readonly reassertReadChecksCurrent: boolean;
  /** A settlement row read carrying a role decision is rejected when it arrives marked not current, not only when the role-decision count moved. */
  readonly decidedRowReadChecksCurrent: boolean;
  /** A settlement row read without a role decision is rejected when it arrives marked not current. */
  readonly rowReadChecksCurrent: boolean;
  /** A claim answer drops its pre-await decision when a newer role decision for the session replaced it. */
  readonly claimDropsReplacedDecision: boolean;
  /** A settlement waits behind an explicit role move before it decides, claims or reasserts a role, and decides again once the move ends; a queued automatic claim is checked again at its send. */
  readonly settlementWaitsForMoves: boolean;
  /** An automatic hold that would replace its session's projection first closes that projection and queues the removal of its subjects outside the hold's target, and opens only once those removals are answered; an explicit grant opens as before. */
  readonly automaticOpeningPreparesCleanup: boolean;
  /** A soft claim refused naming another holder ends only a hold of the refused role. */
  readonly claimRefusalKeepsUnrelatedHold: boolean;
  /** A grant that lands over a hold of another role, other than the hold its claim moved off, ends that hold with its hand-back obligation. */
  readonly claimKeepsDisplacedHold: boolean;
  /** After a restart the first pass reads the holder of every configured role; a role the read names held by the host session, under this process or one whose claim lapsed, which the session neither wants nor knows a hold or obligation of, is owed a hand-back that names the process the read named. */
  readonly restartReadsHeldRoles: boolean;
  /** That hand-back never names another process of the session whose claim is still renewed; the read is made again at the next pass. */
  readonly handBackSparesRenewedProcess: boolean;
  /** An abandoned task, or one whose visit ended, refuses its next step. */
  readonly taskActsOnlyWhileLive: boolean;
  /** A deadline frees the queue at once and the abandoned task ends wherever it waits; it never waits for an earlier abandoned task (Plans v205, v207). */
  readonly deadlineFreesQueue: boolean;
  /** An abandoned task's recorded debt stays owed, the debt of a removal it has in flight included (Plans v205, v220). */
  readonly abandonmentKeepsDebt: boolean;
  /** A claim that lands while its session has a registration in flight, or a landed one whose settlement has not ended, whose capture carried into the session's row a subject outside the claimed role's target does not open until that registration is answered and the removals its settlement owes succeed (Plans v205, v221). A claim that lands again on the session's open hold of the same role does not wait for such a registration, as `roleReady` keeps an open hold ready (`envoy.ts:5266-5270`). */
  readonly claimWaitsForRegistration: boolean;
  /** When a claim lands, or a pass is abandoned after its claim landed, each subject a possibly landed capture carries that the session then has no right to is owed (Plan v206). */
  readonly landedCaptureOwesRemoval: boolean;
  /** A claimed answer after the stop began records its obligation, which the stop's release hands back (Plan v210). */
  readonly stopRecordsClaims: boolean;
  /** A subject whose right the session loses while its hold is open (a project refusal, an unsubscribe or a replayed removal, a child's end) is owed cleanup like any other: a lost answer owes it and the settlement's row read removes it, sent and retried while the hold stays open; only debt owed at or before the claim holds an opening back (Plan v242). */
  readonly lostRightOwesCleanup: boolean;
  /** A claim does not open while the row its pass's recovery read holds a role subject outside the claimed role's target that the session has no right to and no child holds, until the settlement's removals of it succeed (Plan v222). */
  readonly claimWaitsForStaleRow: boolean;
  /** A project 403 of a role subject that the session's last accepted registration carried makes a claim of a role whose target lacks it wait until a pass of the session ends its settlement with the row read that removes it; a settlement that ends while the session's row check is still owed (its read was unknown, or a refusal came after it) does not end the wait. The right was lost before the claim, so its removal is owed at the claim (Plans v192, v206, v222). */
  readonly claimWaitsForRefusedRow: boolean;
  /** After a restart, a pass reads a session's row, and a hold of the session opens, only once a registration of the session is accepted, so no request of the previous process lands after the read or the opening; this rests on K12 between processes (Plan v223). */
  readonly recoveryReadsAfterFence: boolean;
  /** Automatic claims, reclaims, adoption and openings wait for cleanup outside the target. */
  readonly replacementWaitsForCleanup: boolean;
  /** A failed prerequisite cleanup stays owed. */
  readonly failedCleanupStaysOwed: boolean;
  /** A failed recovery cleanup answered after its task stopped acting keeps the debt added before the send. */
  readonly failedRecoveryCleanupOutlivesTask: boolean;
  /** A settlement removal is owed from its send, as recovery's is, and a failed answer of an acting task keeps it and owes a recovery. */
  readonly settlementCleanupOwedFromSend: boolean;
  /** A failed settlement cleanup answered after its task stopped acting keeps its subjects, child-held ones included, as debt and owes a recovery. */
  readonly failedSettlementCleanupOutlivesTask: boolean;
  /** A tool or replayed removal rechecks at its send that its subjects are still unfollowed and no child holds them. */
  readonly toolRemovalRechecksAtSend: boolean;
  /** Settlement's row read learns short registry forms and compares their subjects. */
  readonly settlementExpandsShortForms: boolean;
  /** Admission honours the session's mask. */
  readonly maskBlocksAdmission: boolean;
  /** Admission without topic authority honours the live exclusion. */
  readonly exclusionCoversAdmission: boolean;
  /** Only an applied exclusion retires. */
  readonly exclusionRetiresOnlyApplied: boolean;
  /** Recovery marks the exclusion it read as applied, so the next registration decision retires it. */
  readonly recoveryAppliesExclusion: boolean;
  /** A project 403 sets the session's replay mask for each opening, proof or hold that carried a refused subject. */
  readonly refusalMasksOpening: boolean;
  /** Only a registration decision retires an applied exclusion. */
  readonly exclusionRetiresOnlyOnDecision: boolean;
  /** An end, transfer or refusal retires the session's proof and mask for the role. */
  readonly roleEndRetiresEvidence: boolean;
  /** A process restart keeps each session's proof, masks and contradiction marks. */
  readonly restartKeepsEvidence: boolean;
  /** An unconfirmed opening of one role leaves another role's proof and mask in place. */
  readonly unconfirmedOpeningKeepsOtherProof: boolean;
  /** A known role decision retires the session's other roles' evidence. */
  readonly decisionRetiresOtherRoles: boolean;
  /** A confirmed grant clears the session's own mask for the role. */
  readonly grantClearsOwnMask: boolean;
  /** Settlement drops an exact duplicate of the current hold. */
  readonly duplicateHoldDropped: boolean;
  /** A new pending obligation supersedes an abandoned one. */
  readonly pendingSupersedesAbandoned: boolean;
  /** Adoption fills only an empty hold slot. */
  readonly adoptionFillsOnlyEmptySlot: boolean;
  /** A claim answered after its task was abandoned records its obligation and does nothing else (Plan v207). */
  readonly lateClaimRecorded: boolean;
  /** A soft claim answered 409 naming this same session lands the hold as confirmed. */
  readonly selfConflictAnswersClaim: boolean;
  /** A stale capture refuses its send. */
  readonly staleCaptureRefusesSend: boolean;
  /** A registration that was not sent still ends the pass's wait for it. */
  readonly unsentRegistrationEndsWait: boolean;
  /** An answer adds proof only from its current contribution. */
  readonly proofFromContribution: boolean;
  /** A continuing hold needs an authorized predecessor. */
  readonly continuationNeedsAuthority: boolean;
  /** Role comparisons use the canonical role. */
  readonly canonicalRoles: boolean;
  /** An ending hold is cleared before its subjects close. */
  readonly endClearsHoldFirst: boolean;
  /** A contradiction withdraws the hold before closing its projection. */
  readonly contradictionWithdrawsFirst: boolean;
  /** Ending a withdrawn hold still closes its subjects. */
  readonly endClosesWithdrawnHold: boolean;
  /** A hold that lands for another session closes the previous holder's subjects and opening, as an end does. */
  readonly transferClosesPrevious: boolean;
  /** A switch follows the arriving session's admitted role subjects, even those the previous session did not follow. */
  readonly arrivalFollowsAdmitted: boolean;
  /** A role move lands the new hold before closing the old hold's subjects. */
  readonly moveLandsBeforeClosing: boolean;
  /** A project 403 that drops a subject keeps the listener-row check owed. */
  readonly refusalOwesRowCheck: boolean;
  /** A project refusal's retry carries current follows except subject versions refused earlier in that call. */
  readonly refusalRetryCarriesCurrent: boolean;
  /** A recovery opening's cleanup before its commit also takes the role subjects of another role its read found in the row, outside the opening's subjects, with no right and no child (Plan v239). */
  readonly openingCleansStaleRow: boolean;
  /** The launch role is wanted by no session but the launch session (`sessionRoleRefusal`, Plan v261). */
  readonly launchRefusesOthers: boolean;
  /** The launch session's settlement claims the launch role hard, with no reassert and no supersede (Plan v261). */
  readonly launchClaimsHard: boolean;
  /** The launch session's record of another role, unless it is a move made under the launch, gives way to the launch role (`launchRoleOver`, Plan v261). */
  readonly launchOverridesRecord: boolean;
  /** A role record another process wrote counts only while this process holds no role (`mayActOnRoleRecord`, Plan v261). */
  readonly foreignRecordWaitsForNoHold: boolean;
  /** A settlement names a holder in its session's lineage that it read as the claim's superseded session (Plan v261). */
  readonly supersedesLineageHolder: boolean;
  /** With inbound messages off, a settlement decides with no claim (Plan v261). */
  readonly inboundOffClaimsNothing: boolean;
  /** An explicit role set sends no claim when the session takes no inbound messages. */
  readonly roleSetRequiresInbound: boolean;
  /** A refused claim's re-read that finds the abandoned holder's recorded `last_seen` changed drops the abandoned record and records the refusal (Plan v261). */
  readonly changedLastSeenRefuses: boolean;
  /** A refused claim's re-read records nothing once its task was abandoned or its session moved (Plan v261). */
  readonly rereadRecordsWhileActing: boolean;
  /** A recovery opening's stale-row cleanup leaves to a removal this process already asked for, still queued or in flight, the subjects it removes, so it owes no debt for them. */
  readonly staleCleanupSparesRemoving: boolean;
  /** A settlement's row read leaves to a removal this process already asked for, still queued or in flight, the subjects it would remove, so it owes no debt for them and sends no second removal. */
  readonly settlementSparesRemoving: boolean;
}

/** The new rules: every guard on. */
export const NEW_RULES: Rules = {
  openSettledHold: true,
  carryAdmittedOnly: true,
  carryExcludesArrivingMask: true,
  captureAdmittedOnly: true,
  captureKeepsRowSubjects: true,
  captureSparesHeldSubjects: true,
  heartbeatReadDecides: true,
  unsubscribeKeepsHeld: true,
  treeChangeChecksOpening: true,
  contradictionClosesHeldSubjects: true,
  contradictionClosesCarriedSubjects: true,
  openingRecoveryCleans: true,
  noOpeningRecoveryCleans: true,
  unconfirmedHoldWaitsForWitness: true,
  everyFailedCleanupRetried: true,
  removalRequestsExact: true,
  cleanupProtectsHold: true,
  cleanupProtectsProjection: true,
  cleanupProtectsIndependent: true,
  listenerRemovalSparesChildren: true,
  parentRemovalIgnoresChildren: true,
  childExemptionAtAnswer: true,
  otherHolderWithdraws: true,
  contradictionKeepsHold: true,
  contradictionBlocksRestore: true,
  rejectStaleObservations: true,
  reassertReadChecksCurrent: true,
  decidedRowReadChecksCurrent: true,
  rowReadChecksCurrent: true,
  claimDropsReplacedDecision: true,
  settlementWaitsForMoves: true,
  automaticOpeningPreparesCleanup: true,
  claimRefusalKeepsUnrelatedHold: true,
  claimKeepsDisplacedHold: true,
  restartReadsHeldRoles: true,
  handBackSparesRenewedProcess: true,
  taskActsOnlyWhileLive: true,
  deadlineFreesQueue: true,
  abandonmentKeepsDebt: true,
  claimWaitsForRegistration: true,
  landedCaptureOwesRemoval: true,
  stopRecordsClaims: true,
  lostRightOwesCleanup: true,
  claimWaitsForStaleRow: true,
  claimWaitsForRefusedRow: true,
  recoveryReadsAfterFence: true,
  replacementWaitsForCleanup: true,
  failedCleanupStaysOwed: true,
  failedRecoveryCleanupOutlivesTask: true,
  settlementCleanupOwedFromSend: true,
  failedSettlementCleanupOutlivesTask: true,
  toolRemovalRechecksAtSend: true,
  settlementExpandsShortForms: true,
  maskBlocksAdmission: true,
  exclusionCoversAdmission: true,
  exclusionRetiresOnlyApplied: true,
  recoveryAppliesExclusion: true,
  refusalMasksOpening: true,
  exclusionRetiresOnlyOnDecision: true,
  roleEndRetiresEvidence: true,
  restartKeepsEvidence: true,
  unconfirmedOpeningKeepsOtherProof: true,
  decisionRetiresOtherRoles: true,
  grantClearsOwnMask: true,
  duplicateHoldDropped: true,
  pendingSupersedesAbandoned: true,
  adoptionFillsOnlyEmptySlot: true,
  lateClaimRecorded: true,
  selfConflictAnswersClaim: true,
  staleCaptureRefusesSend: true,
  unsentRegistrationEndsWait: true,
  proofFromContribution: true,
  continuationNeedsAuthority: true,
  canonicalRoles: true,
  endClearsHoldFirst: true,
  contradictionWithdrawsFirst: true,
  endClosesWithdrawnHold: true,
  transferClosesPrevious: true,
  arrivalFollowsAdmitted: true,
  moveLandsBeforeClosing: true,
  refusalOwesRowCheck: true,
  refusalRetryCarriesCurrent: true,
  openingCleansStaleRow: true,
  launchRefusesOthers: true,
  launchClaimsHard: true,
  launchOverridesRecord: true,
  foreignRecordWaitsForNoHold: true,
  supersedesLineageHolder: true,
  inboundOffClaimsNothing: true,
  roleSetRequiresInbound: true,
  changedLastSeenRefuses: true,
  rereadRecordsWhileActing: true,
  staleCleanupSparesRemoving: true,
  settlementSparesRemoving: true,
};

/** Today's rules: the guards the code before the wiring lacks turned off, so the model plays that code. */
export const TODAY_RULES: Rules = {
  ...NEW_RULES,
  arrivalFollowsAdmitted: false,
  captureAdmittedOnly: false,
  captureKeepsRowSubjects: false,
  carryAdmittedOnly: false,
  carryExcludesArrivingMask: false,
  claimDropsReplacedDecision: false,
  settlementWaitsForMoves: false,
  automaticOpeningPreparesCleanup: false,
  claimRefusalKeepsUnrelatedHold: false,
  claimKeepsDisplacedHold: false,
  claimWaitsForRefusedRow: false,
  claimWaitsForRegistration: false,
  claimWaitsForStaleRow: false,
  contradictionClosesCarriedSubjects: false,
  contradictionClosesHeldSubjects: false,
  decidedRowReadChecksCurrent: false,
  everyFailedCleanupRetried: false,
  failedSettlementCleanupOutlivesTask: false,
  handBackSparesRenewedProcess: false,
  heartbeatReadDecides: false,
  landedCaptureOwesRemoval: false,
  moveLandsBeforeClosing: false,
  openingCleansStaleRow: false,
  openSettledHold: false,
  reassertReadChecksCurrent: false,
  recoveryReadsAfterFence: false,
  refusalOwesRowCheck: false,
  roleSetRequiresInbound: false,
  refusalRetryCarriesCurrent: false,
  removalRequestsExact: false,
  restartKeepsEvidence: false,
  restartReadsHeldRoles: false,
  rowReadChecksCurrent: false,
  selfConflictAnswersClaim: false,
  settlementCleanupOwedFromSend: false,
  settlementExpandsShortForms: false,
  settlementSparesRemoving: false,
  stopRecordsClaims: false,
  toolRemovalRechecksAtSend: false,
  transferClosesPrevious: false,
  treeChangeChecksOpening: false,
  unconfirmedHoldWaitsForWitness: false,
  unconfirmedOpeningKeepsOtherProof: false,
  unsubscribeKeepsHeld: false,
};

const NONE: Subjects = [];

const set = (values: Iterable<string>): Subjects => [...new Set(values)].sort();
const union = (...sets: Subjects[]): Subjects => set(sets.flat());
const minus = (from: Subjects, take: Subjects): Subjects =>
  from.length === 0 || take.length === 0
    ? from
    : from.filter((value) => !take.includes(value));
const meet = (left: Subjects, right: Subjects): Subjects =>
  left.length === 0 || right.length === 0
    ? NONE
    : left.filter((value) => right.includes(value));
const within = (inner: Subjects, outer: Subjects): boolean =>
  inner.every((value) => outer.includes(value));

const without = <T>(
  record: Readonly<Record<string, T>>,
  keys: readonly string[]
): Readonly<Record<string, T>> =>
  keys.some((key) => key in record)
    ? Object.fromEntries(Object.entries(record).filter(([key]) => !keys.includes(key)))
    : record;

/** The exact subjects a configured or requested topic covers: a concrete `X.Y.>` also covers `X.Y`. */
export function expandTopic(topic: string): Subjects {
  if (!topic.endsWith(".>")) return [topic];
  const base = topic.slice(0, -2);
  return base.includes("*") || base.includes(">") ? [topic] : set([base, topic]);
}

/** The exact subjects of a list of topics. */
export function expandTopics(topics: Subjects): Subjects {
  return set(topics.flatMap(expandTopic));
}

/** The listener's canonical identity of a role spelling. */
export function canonicalRole(state: RoleAuthorityState, role: string): string {
  return state.config.canonicalOf?.(role) ?? state.config.canonical[role] ?? role;
}

/** The ledger key of a hold. */
export function holdKey(state: RoleAuthorityState, role: string, session: string): string {
  return `${canonicalRole(state, role)}@${session}`;
}

/** The configured subjects of a role. */
export function targetOf(state: RoleAuthorityState, role: string): Subjects {
  return expandTopics(state.config.topics[canonicalRole(state, role)] ?? NONE);
}

/** The subjects an opening may admit, after the addressed replay mask and live exclusion. */
export function openingSubjects(
  state: RoleAuthorityState,
  session: string,
  role: string,
  authority: Authority
): Subjects {
  const excluded = authority === "unconfirmed" ? liveExclusion(state, session)?.subjects ?? NONE : NONE;
  return minus(minus(targetOf(state, role), excluded), maskOf(state, session, role));
}

/** Whether any role configures a subject. */
export function roleNamed(state: RoleAuthorityState, subject: string): boolean {
  return Object.values(state.config.topics).some((topics) =>
    expandTopics(topics).includes(subject)
  );
}

/** The subject a registry form names. */
export function subjectOfForm(state: RoleAuthorityState, form: string): string {
  return state.config.subjectOf?.(form) ?? state.config.shortForms[form] ?? form;
}

/** A session's record. */
export function sessionOf(state: RoleAuthorityState, session: string): SessionRecord {
  return state.sessions[session] ?? (state.restarted ? RESTARTED_SESSION : EMPTY_SESSION);
}

const EMPTY_SESSION: SessionRecord = {
  transcript: undefined,
  writer: "own",
  underLaunch: false,
  blank: false,
  debt: NONE,
  proof: undefined,
  masks: {},
  contradicted: NONE,
  refusedRole: undefined,
  landed: NONE,
  settling: NONE,
  unfenced: false,
  rowUnread: false,
};

const RESTARTED_SESSION: SessionRecord = { ...EMPTY_SESSION, unfenced: true, rowUnread: true };

const sameRole = (state: RoleAuthorityState, left: string, right: string): boolean =>
  canonicalRole(state, left) === canonicalRole(state, right);

/** A session's mask for a role. */
export function maskOf(state: RoleAuthorityState, session: string, role: string): Subjects {
  return sessionOf(state, session).masks[canonicalRole(state, role)] ?? NONE;
}

/** Whether a session's hold of a role has topic authority. */
export function holdAuthorized(state: RoleAuthorityState, session: string, role: string): boolean {
  const hold = state.hold;
  return (
    hold !== undefined &&
    hold.session === session &&
    sameRole(state, hold.role, role) &&
    (hold.authority === "confirmed" || hold.authority === "continuing")
  );
}

/** Whether the installed projection is the hold's, opened with its authority. */
export function heldTopicsOpen(state: RoleAuthorityState): boolean {
  const { hold, projection } = state;
  return (
    hold !== undefined &&
    projection !== undefined &&
    projection.authority !== "unconfirmed" &&
    projection.session === hold.session &&
    sameRole(state, projection.role, hold.role) &&
    holdAuthorized(state, hold.session, hold.role)
  );
}

/** Whether a session's hold is open. */
export function holdOpen(state: RoleAuthorityState, session: string): boolean {
  return state.hold?.session === session && state.hold.phase === "open";
}

/** Whether a session's hold has topic authority without open topics. */
export function holdWithheld(state: RoleAuthorityState, session: string): boolean {
  const hold = state.hold;
  return hold !== undefined && holdAuthorized(state, session, hold.role) && !heldTopicsOpen(state);
}

/** Whether a session's cleanup debt lies inside a role's target. */
export function replacementReady(
  state: RoleAuthorityState,
  session: string,
  role: string
): boolean {
  return within(sessionOf(state, session).debt, targetOf(state, role));
}

/** Whether a session may claim, adopt or open a role now: its own hold of the role is open, or its cleanup debt lies inside the role's target. */
export function holdReady(state: RoleAuthorityState, session: string, role: string): boolean {
  const hold = state.hold;
  return (
    (hold?.session === session && sameRole(state, hold.role, role) && heldTopicsOpen(state)) ||
    replacementReady(state, session, role)
  );
}

/** The subjects a session's hold holds: its target minus its mask, open or withheld. */
export function authoritySubjects(state: RoleAuthorityState, session: string): Subjects {
  const hold = state.hold;
  if (hold === undefined || !holdAuthorized(state, session, hold.role)) return NONE;
  return minus(targetOf(state, hold.role), maskOf(state, session, hold.role));
}

/** The admitted, open subjects of a session's hold: its installed projection. */
export function admittedSubjects(state: RoleAuthorityState, session: string): Subjects {
  const { hold, projection } = state;
  if (hold === undefined || hold.session !== session || !heldTopicsOpen(state)) return NONE;
  return projection === undefined ? NONE : projection.subjects;
}

/** A session and the sessions it continues, nearest first. */
export function lineageOf(state: RoleAuthorityState, session: string): Subjects {
  const continues = state.config.continues;
  if (continues !== undefined) return [session, ...continues(session).filter((at) => at !== session)];
  const lineage = [session];
  for (
    let at = state.config.lineage[session];
    at !== undefined && !lineage.includes(at);
    at = state.config.lineage[at]
  )
    lineage.push(at);
  return lineage;
}

type RecordRules = Pick<
  Rules,
  "launchRefusesOthers" | "launchOverridesRecord" | "foreignRecordWaitsForNoHold"
>;

/** Whether the launch role refuses a role to a session: the role is the launch role and the session is not the launch session (`sessionRoleRefusal`). */
export function launchRefuses(
  state: RoleAuthorityState,
  session: string,
  role: string,
  rules: RecordRules = NEW_RULES
): boolean {
  const launch = state.config.launch;
  return (
    rules.launchRefusesOthers &&
    launch !== undefined &&
    sameRole(state, role, launch.role) &&
    session !== launch.session
  );
}

/** The role that stands over the launch session's newest record (`launchRoleOver`): the launch role, in the held spelling when held, unless the record names the launch role or is a move made under the launch. */
export function launchOver(
  state: RoleAuthorityState,
  session: string,
  rules: RecordRules = NEW_RULES
): string | undefined {
  const launch = state.config.launch;
  const record = sessionOf(state, session);
  if (
    !rules.launchOverridesRecord ||
    launch === undefined ||
    session !== launch.session ||
    record.transcript === undefined ||
    (record.transcript !== null && sameRole(state, record.transcript, launch.role)) ||
    record.underLaunch
  )
    return undefined;
  const hold = state.hold;
  return hold !== undefined && sameRole(state, hold.role, launch.role) ? hold.role : launch.role;
}

/** The newest role record of a session as this process acts on it: none when another process wrote it while this process holds a role, and `launchOver` in its place where that stands. */
export function recordedRole(
  state: RoleAuthorityState,
  session: string,
  rules: RecordRules = NEW_RULES
): RecordedRole {
  const record = sessionOf(state, session);
  if (record.transcript === undefined) return undefined;
  if (rules.foreignRecordWaitsForNoHold && record.writer === "other" && state.hold !== undefined)
    return undefined;
  return launchOver(state, session, rules) ?? record.transcript;
}

/** Whether a transcript's role continues the hold for a session; a session with no role record continues a hold anywhere in its lineage. */
export function holdContinues(
  state: RoleAuthorityState,
  session: string,
  rules: RecordRules = NEW_RULES
): boolean {
  const hold = state.hold;
  if (hold === undefined) return false;
  const recorded = recordedRole(state, session, rules);
  return recorded === undefined
    ? lineageOf(state, session).includes(hold.session)
    : recorded !== null && sameRole(state, recorded, hold.role);
}

/** Whether a known holder read for a session names the hold the session carries: another session's open hold of the role with topic authority, named with no other process, that the session continues and the launch does not refuse it. */
export function readNamesCarriedHold(
  state: RoleAuthorityState,
  session: string,
  role: string,
  answer: HolderAnswer,
  rules: RecordRules = NEW_RULES
): boolean {
  const hold = state.hold;
  return (
    answer.known &&
    answer.process === undefined &&
    hold !== undefined &&
    answer.holder === hold.session &&
    hold.session !== session &&
    sameRole(state, hold.role, role) &&
    heldTopicsOpen(state) &&
    !launchRefuses(state, session, hold.role, rules) &&
    holdContinues(state, session, rules)
  );
}

/** A role a session may want: not one refused to it, nor the launch role outside the launch session. */
export function wantable(
  state: RoleAuthorityState,
  session: string,
  role: string,
  rules: RecordRules = NEW_RULES
): string | undefined {
  const refused = sessionOf(state, session).refusedRole;
  return (refused !== undefined && sameRole(state, refused, role)) ||
    launchRefuses(state, session, role, rules)
    ? undefined
    : role;
}

/** Whether a session's wanted role falls to the role a listener row names: no record it acts on, no hold in its lineage, and it is not the launch session. */
export function wantsRowRole(
  state: RoleAuthorityState,
  session: string,
  rules: RecordRules = NEW_RULES
): boolean {
  if (recordedRole(state, session, rules) !== undefined) return false;
  const hold = state.hold;
  if (hold !== undefined && lineageOf(state, session).includes(hold.session)) return false;
  return state.config.launch === undefined || session !== state.config.launch.session;
}

/** The role a session wants, in order: the record it acts on (the launch role standing over it unfiltered), the hold in its lineage where a record exists, the launch role in the launch session, the hold in its lineage, and the role a listener row names (`row`, when read). */
export function desiredRole(
  state: RoleAuthorityState,
  session: string,
  rules: RecordRules = NEW_RULES,
  row?: string | null
): string | undefined {
  const want = (role: string): string | undefined => wantable(state, session, role, rules);
  const recorded = recordedRole(state, session, rules);
  if (recorded === null) return undefined;
  if (recorded !== undefined)
    return launchOver(state, session, rules) === recorded ? recorded : want(recorded);
  const hold = state.hold;
  const heldHere =
    hold !== undefined && lineageOf(state, session).includes(hold.session) ? hold.role : undefined;
  if (heldHere !== undefined && sessionOf(state, session).transcript !== undefined)
    return want(heldHere);
  const launch = state.config.launch;
  if (launch !== undefined && session === launch.session) return launch.role;
  if (heldHere !== undefined) return want(heldHere);
  return row === undefined || row === null ? undefined : want(row);
}

/** The live exclusion of a session in the current visit. */
export function liveExclusion(state: RoleAuthorityState, session: string): Exclusion | undefined {
  const scope = state.exclusion;
  return scope !== undefined && scope.owner === session && scope.visit === state.visit
    ? scope
    : undefined;
}

/** Whether the installed projection of a session is valid by value against its witness. */
export function witnessValid(state: RoleAuthorityState, session: string): boolean {
  const { projection, witness } = state;
  if (projection === undefined || witness === undefined) return false;
  const recorded = recordedRole(state, session);
  const recordedMatches =
    typeof recorded === "string" && typeof witness.recordedRole === "string"
      ? sameRole(state, recorded, witness.recordedRole)
      : recorded === witness.recordedRole;
  return (
    projection.session === session &&
    witness.session === session &&
    witness.visit === state.visit &&
    sameRole(state, witness.role, projection.role) &&
    recordedMatches &&
    within(projection.subjects, witness.subjects)
  );
}

/** Whether a session's installed projection is current for capture, contribution and unsubscribe. */
export function projectionCurrent(state: RoleAuthorityState, session: string): boolean {
  const projection = state.projection;
  if (projection?.session !== session || state.host !== session) return false;
  if (heldTopicsOpen(state) && holdContinues(state, session)) return true;
  return witnessValid(state, session);
}

/** Whether an addressed projection remains admitted during a host move before local state is rebound. */
export function movedProjectionCurrent(state: RoleAuthorityState, session: string): boolean {
  const projection = state.projection;
  return projection?.session === session &&
    ((heldTopicsOpen(state) && holdContinues(state, session)) ||
      (witnessValid(state, session) &&
        !sessionOf(state, session).contradicted.includes(canonicalRole(state, projection.role))));
}

/** The subjects of a session's current projection, unless a read contradicted its role. */
export function admittedProjection(state: RoleAuthorityState, session: string): Subjects {
  const projection = state.projection;
  if (projection === undefined || !projectionCurrent(state, session)) return NONE;
  return sessionOf(state, session).contradicted.includes(canonicalRole(state, projection.role))
    ? NONE
    : projection.subjects;
}

/** A session's independent rights, as the code last reported them: recorded, accepted and pending in the current visit. */
export function independentRights(state: RoleAuthorityState, session: string): Subjects {
  return state.rights[session] ?? NONE;
}

/** What the local session's follow set holds for other sessions from a silent-move window: those sessions' rights to the subjects their subscribes were credited in the window, until a pass on the local session or a session change undoes it; their older rights are not counted. */
export function windowCredits(state: RoleAuthorityState, session: string): Subjects {
  if (session !== state.local) return NONE;
  const credited = Object.entries(state.hostCredits).flatMap(([other, subjects]) =>
    other === session ? [] : meet(state.rights[other] ?? NONE, subjects)
  );
  return credited.length === 0 ? NONE : set(credited);
}

/** The independent rights that back a session's follow set: its own, and for the local session the window credits. */
export function followRights(state: RoleAuthorityState, session: string): Subjects {
  return union(independentRights(state, session), windowCredits(state, session));
}

/** The rights cleanup protection counts for a session. */
export function liveFollowRights(
  state: RoleAuthorityState,
  session: string,
  rules: Rules = NEW_RULES
): Subjects {
  return union(
    rules.cleanupProtectsIndependent ? followRights(state, session) : NONE,
    rules.cleanupProtectsHold ? authoritySubjects(state, session) : NONE
  );
}

/** Whether an `envoy_unsubscribe` of the topic waits for the turn of a tool registration of the same topic in flight (`inTopicTurns`, `envoy.ts:7912`). */
export function unsubscribeWaits(
  state: RoleAuthorityState,
  registering: Registration | undefined,
  topic: string
): boolean {
  return (
    registering?.by === "tool" &&
    registering.session === state.local &&
    meet(registering.requested ?? NONE, expandTopic(topic)).length > 0
  );
}

/** The subjects of an `envoy_unsubscribe` call that the session keeps: those its hold holds, open or withheld, and those its current projection admits. */
export function unsubscribeKeeps(
  state: RoleAuthorityState,
  session: string,
  subjects: Subjects,
  rules: Rules = NEW_RULES
): Subjects {
  const held = rules.unsubscribeKeepsHeld ? authoritySubjects(state, session) : NONE;
  const admitted = projectionCurrent(state, session) ? (state.projection?.subjects ?? NONE) : NONE;
  return subjects.filter((subject) => held.includes(subject) || admitted.includes(subject));
}

/** The role-derived subjects a session has a live right to: its hold's admitted, open subjects and the subjects of its withheld hold that it still follows (only the admitted, open ones when `admittedOnly`), a witnessed opening valid by value, or the admitted subjects of a hold it continues, minus any contradicted role's. */
export function roleRights(
  state: RoleAuthorityState,
  session: string,
  admittedOnly = false
): Subjects {
  const { hold, projection } = state;
  const contradicted = sessionOf(state, session).contradicted;
  const roleAllowed = (role: string, subjects: Subjects): Subjects =>
    contradicted.includes(canonicalRole(state, role)) ? NONE : subjects;
  const own =
    hold !== undefined
      ? roleAllowed(
          hold.role,
          admittedOnly
            ? admittedSubjects(state, session)
            : union(
                meet(authoritySubjects(state, session), state.followed),
                admittedSubjects(state, session)
              )
        )
      : NONE;
  const opening =
    projection !== undefined && projection.session === session && witnessValid(state, session)
      ? roleAllowed(projection.role, projection.subjects)
      : NONE;
  const carried =
    hold !== undefined && hold.session !== session && holdContinues(state, session)
      ? roleAllowed(
          hold.role,
          minus(admittedSubjects(state, hold.session), maskOf(state, session, hold.role))
        )
      : NONE;
  return union(own, opening, carried);
}

/** Every subject a session's parent has a live right to now. */
export function liveRights(state: RoleAuthorityState, session: string): Subjects {
  return union(followRights(state, session), roleRights(state, session));
}

/** The parent's public subjects a registration may carry, including already registered withheld subjects. */
export function registrationSubjects(
  state: RoleAuthorityState,
  registered: Subjects,
  rules: Rules = NEW_RULES
): Subjects {
  if (!rules.captureAdmittedOnly || !rules.staleCaptureRefusesSend) return state.followed;
  const admitted = union(followRights(state, state.local), roleRights(state, state.local, true));
  return state.followed.filter((subject) =>
    !roleNamed(state, subject) || admitted.includes(subject) ||
    (rules.captureKeepsRowSubjects && registered.includes(subject)));
}

/** The initial state: the host on its first session, nothing held. */
export function initialState(config: RoleConfig, host: string): RoleAuthorityState {
  const sessions: Record<string, SessionRecord> = {};
  for (const session of config.sessions) sessions[session] = EMPTY_SESSION;
  return {
    config,
    host,
    local: host,
    visit: 0,
    visitOpened: false,
    stopped: false,
    hold: undefined,
    projection: undefined,
    followed: NONE,
    rights: {},
    hostCredits: {},
    witness: undefined,
    exclusion: undefined,
    shortRegistry: undefined,
    obligations: { pending: NONE, abandoned: NONE, superseded: NONE, named: {}, seen: NONE },
    interestRowCheck: "",
    roleRowCheck: "",
    registrationOwed: false,
    rolesReadOwed: false,
    restarted: false,
    rolesRead: NONE,
    serial: 0,
    roleDecisions: 0,
    admitted: {},
    settled: "",
    sessions,
    pass: undefined,
    move: undefined,
    abandoned: undefined,
    lateClaims: [],
    orphaned: undefined,
    stopping: false,
    removals: [],
  };
}

/** The one transition function: the next state and the effects the code applies, given what the environment tells the decision now. */
export function step(
  state: RoleAuthorityState,
  event: RoleAuthorityEvent,
  surroundings: Surroundings,
  rules: Rules = NEW_RULES
): { readonly state: RoleAuthorityState; readonly effects: readonly RoleAuthorityEffect[] } {
  if (state.stopped) return { state, effects: [] };
  if (state.stopping && event.kind !== "lateClaimAnswer" && event.kind !== "releaseDeadline")
    return { state, effects: [] };
  const run = new Transition(
    { ...state, followed: surroundings.followed, rights: surroundings.rights },
    surroundings,
    rules
  );
  run.apply(event);
  run.finish();
  return { state: run.st, effects: run.effects };
}

const equal = (left: unknown, right: unknown): boolean => {
  if (left === right) return true;
  if (typeof left !== "object" || typeof right !== "object" || left === null || right === null)
    return false;
  if (Array.isArray(left))
    return (
      Array.isArray(right) &&
      left.length === right.length &&
      left.every((value, index) => equal(value, right[index]))
    );
  const leftKeys = Object.keys(left);
  return (
    leftKeys.length === Object.keys(right).length &&
    leftKeys.every((key) =>
      equal((left as Record<string, unknown>)[key], (right as Record<string, unknown>)[key])
    )
  );
};

type AddressingKind =
  | "transcript"
  | "rebind"
  | "independentChanged"
  | "removalSend"
  | "unregisterAnswer"
  | "registrationAnswer";

/** An event as `addressedSessions` reads it: the kinds whose payload addresses a session, and any other kind by name. */
export type AddressingEvent =
  | Extract<RoleAuthorityEvent, { readonly kind: AddressingKind }>
  | { readonly kind: Exclude<RoleAuthorityEvent["kind"], AddressingKind> };

/** The sessions a step addressed a change to (K1): a read of one of them that began before the step is stale after it. */
export function addressedSessions(
  before: RoleAuthorityState,
  after: RoleAuthorityState,
  event: AddressingEvent,
  effects: readonly { readonly kind: string; readonly session?: string }[]
): Subjects {
  const out: string[] = [];
  const add = (session: string | undefined): void => {
    if (session !== undefined && session !== "") out.push(session);
  };
  if (event.kind === "transcript" && sessionOf(before, event.session).transcript !== event.role)
    add(event.session);
  if (event.kind === "rebind") add(before.host);
  if (event.kind === "independentChanged") add(event.session);
  if (event.kind === "childStart" || event.kind === "childEnd") add(before.local);
  if (before.roleDecisions !== after.roleDecisions) add(before.local);
  for (const [left, right] of [
    [before.host, after.host],
    [before.local, after.local],
  ])
    if (left !== right) {
      add(left);
      add(right);
    }
  if (before.hold !== after.hold) {
    add(before.hold?.session);
    add(after.hold?.session);
  }
  if (before.projection !== after.projection) {
    add(before.projection?.session);
    add(after.projection?.session);
  }
  if (before.witness !== after.witness) {
    add(before.witness?.session);
    add(after.witness?.session);
  }
  if (before.exclusion !== after.exclusion) {
    add(before.exclusion?.owner);
    add(after.exclusion?.owner);
  }
  if (before.followed !== after.followed && !equal(before.followed, after.followed))
    add(after.local);
  for (const session of Object.keys(after.sessions))
    if (!equal(sessionOf(before, session), sessionOf(after, session))) add(session);
  for (const effect of effects) {
    if (effect.kind === "unregister" && event.kind === "removalSend") add(effect.session);
    if (effect.kind === "decided") add(effect.session);
  }
  if (event.kind === "unregisterAnswer" && event.ok && typeof event.target !== "string")
    add(event.target.session);
  if (
    event.kind === "registrationAnswer" &&
    (event.answer.kind === "accepted" || event.answer.kind === "refused")
  )
    add(event.registration.session);
  return set(out);
}

/** The live rules, with post-restart interest fencing held until a main merge supplies the listener's ordered-interest contract. */
export const OWNER_RULES: Rules = {
  ...NEW_RULES,
  recoveryReadsAfterFence: false,
  restartReadsHeldRoles: false,
  handBackSparesRenewedProcess: false,
  restartKeepsEvidence: false,
};

/** A read in flight: the session it reads, the session's version and the code's inputs for it when it began. */
export interface ReadStart {
  readonly session: string;
  readonly version: number;
  readonly inputs: string;
}

/** The one owner of the role-topic authority lifecycle in a running process: it holds the state, takes each event with the code's inputs as they are now, keeps each session's version of addressed changes, and answers the queries. */
export class RoleAuthorityOwner {
  private st: RoleAuthorityState;
  private readonly versions = new Map<string, number>();

  constructor(
    config: RoleConfig,
    host: string,
    private readonly inputs: () => Surroundings,
    readonly rules: Rules = OWNER_RULES
  ) {
    this.st = initialState(config, host);
  }

  /** The state with the code's inputs as they are now. */
  get state(): RoleAuthorityState {
    const env = this.inputs();
    return { ...this.st, followed: env.followed, rights: env.rights };
  }

  /** Takes one event and returns the effects the code applies, in order. */
  apply(event: RoleAuthorityEvent): readonly RoleAuthorityEffect[] {
    const env = this.inputs();
    const before = { ...this.st, followed: env.followed, rights: env.rights };
    const { state, effects } = step(before, event, env, this.rules);
    this.st = state;
    for (const session of addressedSessions(before, state, event, effects))
      this.versions.set(session, (this.versions.get(session) ?? 0) + 1);
    return effects;
  }

  /** Marks the start of a read of a session, to tell at its answer whether a change addressed to the session came in between. */
  readStart(session: string): ReadStart {
    return {
      session,
      version: this.versions.get(session) ?? 0,
      inputs: this.inputsOf(session),
    };
  }

  /** Whether no change addressed to the read's session came in since the read began: the one version check of every observation. */
  current(read: ReadStart): boolean {
    return (
      (this.versions.get(read.session) ?? 0) === read.version &&
      this.inputsOf(read.session) === read.inputs
    );
  }

  subjectVersion(session: string, subject: string): number {
    return this.st.admitted[`${session} ${subject}`] ?? 0;
  }

  private inputsOf(session: string): string {
    const env = this.inputs();
    const local = this.st.local === session;
    return JSON.stringify([
      env.rights[session] ?? NONE,
      local ? env.followed : NONE,
      local ? env.children : NONE,
      env.notices?.[session] ?? NONE,
    ]);
  }
}

const changedFields = <T extends object>(current: T, patch: Partial<T>): Partial<T> | undefined => {
  let changed: Partial<T> | undefined;
  for (const key of Object.keys(patch) as (keyof T)[]) {
    if (equal(current[key], patch[key])) continue;
    changed ??= {};
    changed[key] = patch[key];
  }
  return changed;
};

/** The hold key of a ledger obligation instance `key#n`. */
export function obligationKey(instance: string): string {
  const at = instance.lastIndexOf("#");
  return at < 0 ? instance : instance.slice(0, at);
}

const keyOf = obligationKey;

const sessionOfKey = (instance: string): string => {
  const key = keyOf(instance);
  return key.slice(key.lastIndexOf("@") + 1);
};

class Transition {
  st: RoleAuthorityState;
  readonly effects: RoleAuthorityEffect[] = [];
  private selfConfirmed = false;
  private readonly released = new Set<string>();
  private sending = false;
  private readonly startLocal: string;

  constructor(
    state: RoleAuthorityState,
    readonly env: Surroundings,
    readonly rules: Rules
  ) {
    this.st = state;
    this.startLocal = state.local;
  }

  private set(patch: Partial<RoleAuthorityState>): void {
    const changed = changedFields(this.st, patch);
    if (changed !== undefined) this.st = { ...this.st, ...changed };
  }

  private rec(session: string): SessionRecord {
    return sessionOf(this.st, session);
  }

  private patch(session: string, patch: Partial<SessionRecord>): void {
    if (session === "") return;
    const record = this.rec(session);
    const changed = changedFields(record, patch);
    if (changed === undefined) return;
    this.st = {
      ...this.st,
      sessions: { ...this.st.sessions, [session]: { ...record, ...changed } },
    };
  }

  private canon(role: string): string {
    return this.rules.canonicalRoles ? canonicalRole(this.st, role) : role;
  }

  private same(left: string, right: string): boolean {
    return this.canon(left) === this.canon(right);
  }

  private emit(effect: RoleAuthorityEffect): void {
    this.effects.push(effect);
  }

  private nextSerial(): number {
    this.set({ serial: this.st.serial + 1 });
    return this.st.serial;
  }

  private markAdmitted(session: string, subjects: Subjects): void {
    if (session === "" || subjects.length === 0) return;
    const next = this.nextSerial();
    const admitted: Record<string, number> = { ...this.st.admitted };
    for (const subject of subjects) admitted[`${session} ${subject}`] = next;
    this.set({ admitted });
  }

  private advanceRoleDecision(session: string): void {
    if (session === this.st.local) this.set({ roleDecisions: this.st.roleDecisions + 1 });
  }

  private follow(subject: string): boolean {
    if (this.st.followed.includes(subject)) return false;
    this.set({ followed: union(this.st.followed, [subject]) });
    this.emit({ kind: "follow", subject });
    return true;
  }

  private unfollow(subject: string, automatic: boolean): boolean {
    if (!this.st.followed.includes(subject)) return false;
    this.set({ followed: minus(this.st.followed, [subject]) });
    this.emit({ kind: "unfollow", subject, automatic });
    return true;
  }

  private sessionOpen(session: string): boolean {
    return this.st.local === session && this.st.host === session;
  }

  private ready(session: string, role: string): boolean {
    if (!this.rules.replacementWaitsForCleanup) return true;
    const hold = this.st.hold;
    return (
      (hold?.session === session && this.same(hold.role, role) && heldTopicsOpen(this.st)) ||
      replacementReady(this.st, session, role)
    );
  }

  private mask(session: string, role: string): Subjects {
    return this.rec(session).masks[this.canon(role)] ?? NONE;
  }

  private excluded(session: string): Subjects {
    if (!this.rules.exclusionCoversAdmission) return NONE;
    return liveExclusion(this.st, session)?.subjects ?? NONE;
  }

  private prepare(role: string, session: string, authority: Authority): Subjects {
    const excluded = authority === "unconfirmed" ? this.excluded(session) : NONE;
    const mask = this.rules.maskBlocksAdmission ? this.mask(session, role) : NONE;
    return minus(minus(targetOf(this.st, role), excluded), mask);
  }

  private roleOnly(projection: Projection): Subjects {
    return minus(projection.subjects, followRights(this.st, projection.session));
  }

  private removalAsked(session: string, subject: string, guard: boolean): boolean {
    return (
      guard &&
      this.st.removals.some(
        (removal) => removal.session === session && removal.subjects.includes(subject)
      )
    );
  }

  private removable(
    session: string,
    subjects: Subjects,
    surviving: Subjects,
    domain: "parent" | "listener",
    ending: Subjects = NONE
  ): Subjects {
    const rights = union(
      minus(liveFollowRights(this.st, session, this.rules), ending),
      this.env.notices?.[session] ?? NONE
    );
    const childGuard =
      session === this.st.local &&
      (domain === "listener"
        ? this.rules.listenerRemovalSparesChildren
        : !this.rules.parentRemovalIgnoresChildren);
    return subjects.filter(
      (subject) =>
        !rights.includes(subject) &&
        !surviving.includes(subject) &&
        !(childGuard && this.env.children.includes(subject))
    );
  }

  private surviving(session: string): Subjects {
    return this.rules.cleanupProtectsProjection ? admittedProjection(this.st, session) : NONE;
  }

  private noteStaleRow(session: string, row: Subjects): void {
    if (!this.rules.claimWaitsForStaleRow) return;
    const hold = this.st.hold;
    const wanted = desiredRole(this.st, session, this.rules);
    const replaced =
      hold !== undefined &&
      hold.session === session &&
      wanted !== undefined &&
      !this.same(hold.role, wanted);
    const ending =
      replaced && wanted !== undefined
        ? minus(
            authoritySubjects(this.st, session),
            union(independentRights(this.st, session), targetOf(this.st, wanted))
          )
        : NONE;
    const projection = this.st.projection;
    const surviving =
      replaced &&
      !(projection !== undefined && wanted !== undefined && this.same(projection.role, wanted))
        ? NONE
        : this.surviving(session);
    const unfollowed = row.filter(
      (subject) =>
        roleNamed(this.st, subject) &&
        (!this.st.followed.includes(subject) || ending.includes(subject))
    );
    const stale = this.removable(session, unfollowed, surviving, "listener", ending);
    if (stale.length === 0) return;
    this.patch(session, { settling: union(this.rec(session).settling, stale) });
    this.set({ roleRowCheck: session });
  }

  private captureSet(session: string): Subjects {
    const children = this.st.local === this.startLocal ? this.env.children : NONE;
    return union(minus(this.st.followed, this.waiting(session)), children);
  }

  private request(session: string, subjects: Subjects, exact: boolean): Subjects {
    const topics = exact ? subjects : expandTopics(subjects);
    const known = this.st.shortRegistry?.session === session ? this.st.shortRegistry.forms : NONE;
    const forms = known.filter((form) => topics.includes(subjectOfForm(this.st, form)));
    return union(topics, forms);
  }

  private syncPhase(): void {
    const hold = this.st.hold;
    if (hold === undefined) return;
    let phase: Phase;
    if (!holdAuthorized(this.st, hold.session, hold.role)) phase = "closed";
    else if (heldTopicsOpen(this.st) && this.st.host === hold.session) phase = "open";
    else if (hold.phase === "open" || hold.phase === "closed")
      phase =
        this.st.host !== hold.session ||
        (this.st.projection !== undefined && this.st.projection.session !== hold.session)
          ? "displaced"
          : "withheld";
    else phase = hold.phase;
    if (phase !== hold.phase) this.set({ hold: { ...hold, phase } });
  }

  private clearWitness(session: string, role: string): void {
    const witness = this.st.witness;
    if (witness?.session === session && this.same(witness.role, role))
      this.set({ witness: undefined });
  }

  private endMask(session: string, role: string): void {
    const key = this.canon(role);
    const masks = this.rec(session).masks;
    if (masks[key] === undefined) return;
    const rest: Record<string, Subjects> = {};
    for (const [name, subjects] of Object.entries(masks)) if (name !== key) rest[name] = subjects;
    this.patch(session, { masks: rest });
  }

  private clearProof(session: string, role: string): void {
    const proof = this.rec(session).proof;
    if (proof !== undefined && this.same(proof.role, role))
      this.patch(session, { proof: undefined });
  }

  private ended(session: string, role: string, reason: EndReason): void {
    this.emit({ kind: "ended", session, role: canonicalRole(this.st, role), reason });
  }

  private endOpening(session: string, role: string, reason: EndReason): void {
    this.ended(session, role, reason);
    this.endMask(session, role);
    this.clearProof(session, role);
    this.clearWitness(session, role);
  }

  private saveProof(
    session: string,
    role: string,
    subjects: Subjects,
    merge: boolean,
    unconfirmed: boolean
  ): void {
    const proof = this.rec(session).proof;
    const same = proof !== undefined && this.same(proof.role, role);
    if (proof !== undefined && !same) {
      if (unconfirmed && this.rules.unconfirmedOpeningKeepsOtherProof) return;
      this.endOpening(session, proof.role, unconfirmed ? "replaced" : "grantOther");
    }
    this.patch(session, {
      proof: { role, subjects: merge && same ? union(proof.subjects, subjects) : subjects },
    });
  }

  private changed(previous: Projection | undefined, opened: Projection | undefined): void {
    if (
      previous !== undefined &&
      (opened === undefined ||
        opened.session !== previous.session ||
        !this.same(opened.role, previous.role))
    )
      this.clearWitness(previous.session, previous.role);
    if (opened === undefined) return;
    const proof = this.rec(opened.session).proof;
    if (
      opened.authority !== "unconfirmed" &&
      holdAuthorized(this.st, opened.session, opened.role)
    ) {
      this.saveProof(opened.session, opened.role, opened.subjects, false, false);
    } else if (proof !== undefined && this.same(proof.role, opened.role)) {
      this.patch(opened.session, {
        proof: { ...proof, subjects: meet(proof.subjects, opened.subjects) },
      });
    } else if (proof !== undefined && !this.rules.unconfirmedOpeningKeepsOtherProof) {
      this.endOpening(opened.session, proof.role, "replaced");
    }
  }

  private install(
    role: string,
    session: string,
    authority: OpeningAuthority,
    subjects: Subjects
  ): Subjects {
    const previous = this.st.projection;
    const dropped = previous === undefined ? NONE : minus(this.roleOnly(previous), subjects);
    const opened: Projection = { role, session, authority, subjects };
    this.set({ projection: opened });
    if (session === this.st.local) {
      for (const subject of subjects)
        if (this.follow(subject)) this.set({ registrationOwed: true });
    }
    this.emit({ kind: "admit", session, role, authority, subjects });
    this.changed(previous, opened);
    this.syncPhase();
    return dropped;
  }

  private close(): Subjects {
    const previous = this.st.projection;
    if (previous === undefined) return NONE;
    const closed = this.roleOnly(previous);
    this.set({ projection: undefined });
    this.changed(previous, undefined);
    this.syncPhase();
    return closed;
  }

  private refuse(role: string, session: string, subjects: Subjects): void {
    if (subjects.length === 0) return;
    const key = this.canon(role);
    const masks = this.rec(session).masks;
    this.patch(session, { masks: { ...masks, [key]: union(masks[key] ?? NONE, subjects) } });
    const projection = this.st.projection;
    if (projection?.session !== session || !this.same(projection.role, role)) return;
    const narrowed = { ...projection, subjects: minus(projection.subjects, subjects) };
    if (narrowed.subjects.length === projection.subjects.length) return;
    this.set({ projection: narrowed });
    this.changed(projection, narrowed);
  }

  private refuseOpeningSubjects(session: string, subjects: Subjects): void {
    const addresses = new Map<string, { role: string; subjects: Subjects }>();
    const include = (role: string, authority: Subjects): void => {
      const matching = meet(subjects, authority);
      if (matching.length === 0) return;
      const key = this.canon(role);
      addresses.set(key, {
        role,
        subjects: union(addresses.get(key)?.subjects ?? NONE, matching),
      });
    };
    const hold = this.st.hold;
    if (hold !== undefined) include(hold.role, authoritySubjects(this.st, session));
    const proof = this.rec(session).proof;
    if (proof !== undefined) include(proof.role, proof.subjects);
    const projection = this.st.projection;
    if (projection?.session === session) include(projection.role, projection.subjects);
    for (const address of addresses.values()) this.refuse(address.role, session, address.subjects);
  }

  private observe(session: string, role: string): void {
    this.advanceRoleDecision(session);
    const key = canonicalRole(this.st, role);
    const contradicted = this.rec(session).contradicted;
    if (contradicted.includes(key))
      this.patch(session, { contradicted: minus(contradicted, [key]) });
  }

  private contradict(session: string, role: string): void {
    if (!this.rules.otherHolderWithdraws) return;
    const key = canonicalRole(this.st, role);
    this.patch(session, { contradicted: union(this.rec(session).contradicted, [key]) });
    const withdraw = (): void => {
      const hold = this.st.hold;
      if (hold === undefined || !holdAuthorized(this.st, session, role)) return;
      if (this.rules.contradictionKeepsHold) {
        this.set({ hold: { ...hold, authority: "withdrawn" } });
        this.syncPhase();
      } else {
        this.endRole(false);
      }
    };
    const held = holdAuthorized(this.st, session, role)
      ? authoritySubjects(this.st, session)
      : NONE;
    const continued = this.st.hold;
    const carried =
      continued !== undefined &&
      continued.session !== session &&
      this.same(continued.role, role) &&
      holdContinues(this.st, session, this.rules)
        ? meet(admittedSubjects(this.st, continued.session), this.st.followed)
        : NONE;
    if (this.rules.contradictionWithdrawsFirst) withdraw();
    const projection = this.st.projection;
    const closed =
      projection?.session === session && this.same(projection.role, role) ? this.close() : NONE;
    const leaving = union(
      closed,
      this.rules.contradictionClosesHeldSubjects ? held : NONE,
      this.rules.contradictionClosesCarriedSubjects
        ? carried.filter((subject) => !liveRights(this.st, session).includes(subject))
        : NONE
    );
    if (session === this.st.local)
      for (const subject of this.removable(session, leaving, NONE, "parent"))
        this.unfollow(subject, true);
    if (!this.rules.contradictionWithdrawsFirst) withdraw();
    this.clearWitness(session, role);
  }

  private roleEnded(session: string, role: string, reason: EndReason): void {
    this.advanceRoleDecision(session);
    this.ended(session, role, reason);
    if (!this.rules.roleEndRetiresEvidence) return;
    this.endMask(session, role);
    this.clearProof(session, role);
    this.clearWitness(session, role);
  }

  private closeAndEndOpening(session: string, role: string, reason: EndReason): Subjects {
    const projection = this.st.projection;
    const closed =
      projection?.session === session && this.same(projection.role, role) ? this.close() : NONE;
    this.roleEnded(session, role, reason);
    return closed;
  }

  private landHold(
    role: string,
    session: string,
    decision: OpeningAuthority,
    automatic = true
  ): void {
    const previous = this.st.hold;
    const sameHold =
      previous?.session === session && this.same(previous.role, role);
    automatic &&= !sameHold || previous.automatic;
    const inherits =
      decision === "continuing" &&
      previous !== undefined &&
      (holdAuthorized(this.st, previous.session, role) || !this.rules.continuationNeedsAuthority);
    const opens = this.ready(session, role);
    const reopened =
      previous?.phase === "open" && previous.session === session && this.same(previous.role, role);
    const transferred =
      previous !== undefined && previous.session !== session ? previous : undefined;
    let leaving = NONE;
    if (transferred !== undefined) {
      if (this.rules.transferClosesPrevious) {
        const withdrawn = transferred.authority === "withdrawn";
        const held =
          withdrawn || holdAuthorized(this.st, transferred.session, transferred.role)
            ? this.prepare(
                transferred.role,
                transferred.session,
                withdrawn ? "continuing" : transferred.authority
              )
            : NONE;
        leaving = union(
          held,
          this.closeAndEndOpening(transferred.session, transferred.role, "transfer")
        );
      } else {
        this.roleEnded(transferred.session, transferred.role, "transfer");
      }
    }
    const authority: OpeningAuthority =
      decision === "confirmed" ? "confirmed" : inherits ? "continuing" : "unconfirmed";
    this.set({ hold: { role, session, authority, phase: "closed", automatic } });
    if (decision === "confirmed") {
      this.observe(session, role);
      if (!this.selfConfirmed) {
        this.ended(session, role, "grant");
        if (this.rules.grantClearsOwnMask) this.endMask(session, role);
      }
      this.markAdmitted(session, this.prepare(role, session, "confirmed"));
    }
    const waits = authority === "unconfirmed" && this.rules.unconfirmedHoldWaitsForWitness;
    const owed = this.oweLanded(session, role);
    const pending = !reopened && this.registrationPending(session, role, automatic);
    if (
      !opens || owed || pending || !this.sessionOpen(session) || waits ||
      this.prepareHoldOpening(role, session, authority, automatic)
    ) {
      this.set({
        hold: {
          role,
          session,
          authority,
          phase: authority === "unconfirmed" ? "closed" : "withheld",
          automatic,
        },
      });
      const replaced = this.st.projection;
      const dropped =
        (pending || owed) && replaced?.session === session && !this.same(replaced.role, role)
          ? this.close()
          : NONE;
      if (waits && this.sessionOpen(session)) this.set({ interestRowCheck: session });
      if (dropped.length > 0) this.closeSubjects(session, dropped);
    } else {
      const previousProjection = this.st.projection;
      const dropped = this.install(
        role,
        session,
        authority,
        this.prepare(role, session, authority)
      );
      this.syncPhase();
      if (dropped.length > 0)
        this.closeSubjects(previousProjection?.session ?? session, dropped);
    }
    if (transferred !== undefined) this.closeSubjects(transferred.session, leaving);
  }

  private endRole(record: boolean, deferClose = false): Subjects {
    const hold = this.st.hold;
    if (hold === undefined) return NONE;
    const { session, role, authority } = hold;
    const withdrawn = authority === "withdrawn";
    const heldSubjects =
      (withdrawn && this.rules.endClosesWithdrawnHold) || holdAuthorized(this.st, session, role)
        ? this.prepare(role, session, withdrawn ? "continuing" : authority)
        : NONE;
    const own = this.closeAndEndOpening(session, role, "end");
    const closing = union(heldSubjects, own);
    if (this.rules.endClearsHoldFirst) this.set({ hold: undefined });
    if (record) this.recordPending(holdKey(this.st, role, session), role);
    if (!deferClose) this.closeSubjects(session, closing);
    this.set({ hold: undefined });
    this.oweLanded(session);
    return deferClose ? closing : NONE;
  }

  private closeSubjects(session: string, subjects: Subjects): void {
    const expanded = expandTopics(subjects);
    if (expanded.length === 0 || session === "") return;
    for (const subject of this.removable(
      this.st.local,
      expanded,
      this.surviving(this.st.local),
      "parent"
    ))
      this.unfollow(subject, true);
    const selected = this.removable(session, expanded, this.surviving(session), "listener");
    if (selected.length > 0) this.queueRemoval(session, selected, "cleanup");
  }

  private cleanupStaysOwed(
    session: string,
    subjects: Subjects,
    surviving: Subjects,
    prerequisite: boolean
  ): boolean {
    if (!this.rules.failedCleanupStaysOwed) return false;
    if (!prerequisite) {
      if (this.rules.everyFailedCleanupRetried) this.set({ interestRowCheck: session });
      return false;
    }
    const unfinished = this.removable(session, subjects, surviving, "listener");
    if (unfinished.length === 0) return false;
    this.patch(session, { debt: union(this.rec(session).debt, unfinished) });
    this.set({ interestRowCheck: session });
    return true;
  }

  private exemptChildHeld(session: string, failed: Subjects): Subjects {
    if (session !== this.st.local) return failed;
    const held = meet(failed, this.env.children);
    this.patch(session, { debt: minus(this.rec(session).debt, held) });
    return minus(failed, held);
  }

  private stoppedCleanupAnswered(
    session: string,
    step: Extract<PassStep, { readonly at: "recoveryCleanup" | "settleCleanup" }>,
    ok: boolean,
    failed: Subjects
  ): void {
    const debt = this.rec(session).debt;
    if (step.at === "recoveryCleanup") {
      if (!ok && !this.rules.failedRecoveryCleanupOutlivesTask)
        this.patch(session, { debt: minus(debt, step.subjects) });
      return;
    }
    if (this.rules.settlementCleanupOwedFromSend) {
      if (!ok && !this.rules.failedSettlementCleanupOutlivesTask)
        this.patch(session, { debt: minus(debt, step.subjects) });
      else if (meet(debt, step.subjects).length > 0) this.set({ interestRowCheck: session });
      return;
    }
    if (ok || !this.rules.failedSettlementCleanupOutlivesTask) return;
    const rights = liveFollowRights(this.st, session, this.rules);
    const owed = failed.filter(
      (subject) => !rights.includes(subject) && !step.surviving.includes(subject)
    );
    if (owed.length === 0) return;
    this.patch(session, { debt: union(debt, owed) });
    this.set({ interestRowCheck: session });
  }

  private endHostOpenings(session: string, keep: string | undefined, reason: EndReason): void {
    this.emit({ kind: "decided", session, role: keep });
    const keepKey = keep === undefined ? undefined : this.canon(keep);
    const record = this.rec(session);
    const roles = set([
      ...Object.keys(record.masks),
      ...(record.proof === undefined ? [] : [this.canon(record.proof.role)]),
      ...(this.st.witness?.session === session ? [this.canon(this.st.witness.role)] : []),
    ]).filter((role) => role !== keepKey);
    for (const role of roles) {
      this.ended(session, role, reason);
      if (!this.rules.decisionRetiresOtherRoles) continue;
      this.endMask(session, role);
      this.clearProof(session, role);
      this.clearWitness(session, role);
    }
  }

  private instancesOf(list: Subjects, key: string): Subjects {
    return list.filter((instance) => keyOf(instance) === key);
  }

  private releasing(instance: string): boolean {
    return this.env.releasing.includes(instance) || this.released.has(instance);
  }

  private recordPending(key: string, role?: string): string {
    const obligations = this.st.obligations;
    const used = this.instancesOf(
      [...obligations.pending, ...obligations.abandoned, ...obligations.superseded,
        ...this.env.releasing, ...this.released,
        ...(this.st.pass?.step.at === "settleRelease" ? this.st.pass.step.seen : NONE)],
      key
    );
    let n = 0;
    while (used.includes(`${key}#${n}`)) n += 1;
    const instance = `${key}#${n}`;
    this.set({
      obligations: {
        ...obligations,
        pending: union(minus(obligations.pending, this.instancesOf(obligations.pending, key)), [
          instance,
        ]),
        abandoned: this.rules.pendingSupersedesAbandoned
          ? minus(obligations.abandoned, this.instancesOf(obligations.abandoned, key))
          : obligations.abandoned,
        superseded: minus(obligations.superseded, this.instancesOf(obligations.superseded, key)),
        named: without(obligations.named, [key]),
        seen: this.rules.pendingSupersedesAbandoned
          ? minus(obligations.seen, this.instancesOf(obligations.seen, key))
          : obligations.seen,
        ...(role !== undefined && role !== key.slice(0, key.lastIndexOf("@"))
          ? { roles: { ...obligations.roles, [instance]: role } }
          : obligations.roles?.[instance] === undefined
            ? {}
            : { roles: without(obligations.roles, [instance]) }),
      },
    });
    return instance;
  }

  private release(instance: string, warningRole?: string): void {
    if (this.releasing(instance)) return;
    this.released.add(instance);
    const names = this.st.obligations.named[keyOf(instance)];
    const role = this.st.obligations.roles?.[instance];
    this.emit({ kind: "release", key: instance, ...(names === undefined ? {} : { names }),
      ...(role === undefined ? {} : { role }), ...(warningRole === undefined ? {} : { warningRole }) });
  }

  private handBack(role: string, session: string, warningRole?: string): void {
    this.release(this.recordPending(holdKey(this.st, role, session), role), warningRole);
  }

  private forgetHoldsOf(role: string): void {
    const canonical = `${canonicalRole(this.st, role)}@`;
    const obligations = this.st.obligations;
    const forgotten = [...obligations.pending, ...obligations.abandoned, ...obligations.superseded].filter((instance) =>
      instance.startsWith(canonical)
    );
    if (forgotten.length === 0) return;
    this.set({
      obligations: {
        ...obligations,
        pending: minus(obligations.pending, forgotten),
        abandoned: minus(obligations.abandoned, forgotten),
        superseded: minus(obligations.superseded, forgotten),
        named: without(
          obligations.named,
          Object.keys(obligations.named).filter((key) => key.startsWith(canonical))
        ),
        seen: minus(obligations.seen, forgotten),
      },
    });
  }

  private adoptFor(session: string): void {
    const obligations = this.st.obligations;
    const adopted = obligations.abandoned.filter((instance) => sessionOfKey(instance) === session);
    if (adopted.length === 0) return;
    const replaced = obligations.pending.filter((instance) =>
      adopted.some((other) => keyOf(other) === keyOf(instance))
    );
    this.set({
      obligations: {
        ...obligations,
        abandoned: minus(obligations.abandoned, adopted),
        superseded: obligations.superseded,
        pending: union(minus(obligations.pending, replaced), adopted),
        named: obligations.named,
        seen: minus(obligations.seen, adopted),
      },
    });
  }

  private settleEnded(desired: string | undefined, instances = this.st.obligations.pending): void {
    for (const instance of instances) {
      if (!this.st.obligations.pending.includes(instance)) continue;
      if (this.releasing(instance)) continue;
      const key = keyOf(instance);
      const at = key.lastIndexOf("@");
      const role = key.slice(0, at);
      const session = key.slice(at + 1);
      const hold = this.st.hold;
      const duplicate = hold?.session === session && this.same(hold.role, role);
      if (duplicate && this.rules.duplicateHoldDropped) {
        this.dropPending(instance);
        continue;
      }
      if (
        duplicate ||
        desired === undefined ||
        !this.same(role, desired) ||
        !this.sessionOpen(session)
      ) {
        this.release(instance);
        continue;
      }
      if (hold !== undefined && this.rules.adoptionFillsOnlyEmptySlot) continue;
      if (!this.ready(session, desired)) continue;
      this.landHold(this.st.obligations.roles?.[instance] ?? role, session, "unconfirmed");
      this.dropPending(instance);
      this.emit({ kind: "adopt", key });
    }
  }

  private dropPending(instance: string): void {
    const obligations = this.st.obligations;
    this.set({ obligations: { ...obligations, pending: minus(obligations.pending, [instance]) } });
  }

  apply(event: RoleAuthorityEvent): void {
    switch (event.kind) {
      case "switch":
        this.switchTo(event.to);
        break;
      case "moveTo":
        if (event.to !== this.st.host) this.set({ host: event.to });
        this.syncPhase();
        break;
      case "transcript":
        this.transcript(
          event.session,
          event.role,
          event.writer ?? "own",
          event.underLaunch === true,
          event.blank === true
        );
        break;
      case "pass":
        this.startPass(event.heartbeat, event.inboundFailed === true);
        break;
      case "recoveryStart":
        if (this.st.pass?.session === event.session) this.startRecovery(event.refreshing);
        break;
      case "taskEnd": {
        const task = this.task(event.actor);
        const session = task?.kind === "move" ? task.claim.session : task?.session;
        if (task !== undefined && session === event.session) {
          this.leaveInFlight(task);
          if (task.kind === "pass" && this.rec(event.session).debt.length > 0)
            this.set({ interestRowCheck: event.session });
          this.dropTask(event.actor);
        }
        break;
      }
      case "registrationCapture":
        if (event.session === this.st.local)
          this.sendRegistration(event.by, event.requested);
        break;
      case "captureCheck":
        if (event.session === this.st.local && !this.openingCurrent(event.session))
          this.staleCapture(event.session);
        break;
      case "checkUnwantedRole":
        if (this.st.hold !== undefined && !this.continuesAt(event.session)) this.endRole(true);
        break;
      case "roleOpening": {
        const projection = this.st.projection;
        const dropped = this.install(event.role, event.session, event.authority, this.prepare(event.role, event.session, event.authority));
        if (dropped.length > 0) this.closeSubjects(projection?.session ?? event.session, dropped);
        break;
      }
      case "roleOpeningClosed":
        if (this.st.projection?.session === event.session) this.close();
        break;
      case "roleOpeningEnded":
        this.endOpening(event.session, event.role, "end");
        break;
      case "roleSubjectsRefused":
        this.refuse(event.role, event.session, event.subjects);
        break;
      case "registrationCarried":
        if (within(this.st.projection?.subjects ?? NONE, event.subjects))
          this.set({ registrationOwed: false });
        break;
      case "holdRecorded":
        this.recordPending(holdKey(this.st, event.role, event.session), event.role);
        break;
      case "settleObligations":
        this.settleEnded(event.role, event.instances);
        break;
      case "releaseHold":
        if (this.st.hold?.session === event.session && this.same(this.st.hold.role, event.role)) this.endRole(false);
        this.handBack(event.role, event.session, event.role);
        break;
      case "acquiredSubjects": {
        const subjects = expandTopics(event.subjects);
        this.markAdmitted(event.session, subjects);
        const scope = liveExclusion(this.st, event.session);
        if (scope !== undefined)
          this.set({ exclusion: { ...scope, subjects: minus(scope.subjects, subjects) } });
        break;
      }
      case "childEnd":
        if (this.st.local !== "") this.set({ interestRowCheck: this.st.local });
        break;
      case "recoveryUnavailable":
        if (this.st.pass?.session === event.session) this.recoveryFailed();
        break;
      case "arrival":
        this.set({ host: event.session });
        if (this.st.local !== event.session) this.restoreLocal(event.session);
        break;
      case "handBackRecorded":
        this.handBack(event.role, event.session);
        break;
      case "refusalCleared":
        this.patch(event.session, { refusedRole: undefined });
        break;
      case "holdContradicted":
        this.contradict(event.session, event.role);
        break;
      case "roleSettled":
        this.set({ settled: event.session });
        break;
      case "registrationStarted":
        this.adoptFor(event.session);
        if (this.st.projection?.session === event.session &&
            within(this.st.projection.subjects, event.subjects))
          this.set({ registrationOwed: false });
        break;
      case "openingsEnded":
        this.endHostOpenings(event.session, event.keepRole, "unwanted");
        break;
      case "claimMoved":
        this.moveHold(event.claim, false, false);
        break;
      case "noticeEnded":
        for (const subject of this.removable(this.st.local, event.subjects, this.surviving(this.st.local), "parent"))
          if (!this.st.followed.includes(subject)) this.emit({ kind: "unfollow", subject, automatic: true });
        this.closeSubjects(event.session, event.subjects);
        break;
      case "independentChanged":
        break;
      case "abandonedHolderRead":
        if (event.current && !this.st.stopping && this.sessionOpen(event.claim.session))
          this.reapAbandoned(event.claim, event.holder, event.instance, event.answer, event.lastSeen);
        break;
      case "reassert":
        if (this.st.pass === undefined)
          this.setPass({
            kind: "pass", session: event.session, visit: this.st.visit,
            heartbeat: true, live: true, opening: false, refreshing: false,
            sawScope: undefined, step: { at: "reassertRead", role: event.role },
          });
        break;
      case "reconnect":
        if (!this.laneBusy() && this.st.local !== "") this.sendRegistration("state");
        break;
      case "roleSet":
        this.roleSet(event.role, event.replaces, event.soft === true);
        break;
      case "subscribe":
        this.subscribe(event.topic, event.session);
        break;
      case "unsubscribe":
        this.unsubscribed(event.subjects);
        break;
      case "recoveryRestored":
        this.recoveryRestored(event.release);
        break;
      case "removal":
        this.replayedRemoval(event.subject);
        break;
      case "childStart":
        if (this.st.local !== "") this.set({ registrationOwed: true });
        break;
      case "capture":
        this.capture();
        break;
      case "rebind":
        this.rebind(event.startPass !== false);
        break;
      case "deadline":
        this.deadline(event.actor);
        break;
      case "interestRead":
        this.interestRead(event.actor, event.current, event.row, event.rowRole ?? null);
        break;
      case "holderRead":
        this.holderRead(event.actor, event.current, event.answer, event.lastSeen);
        break;
      case "rolesRead":
        this.rolesRead(event.actor, event.current, event.holders);
        break;
      case "lateClaimAnswer":
        this.lateClaimAnswer(event.claim, event.answer);
        break;
      case "claimSend":
        this.claimSend(event.claim);
        break;
      case "claimAnswer":
        if (event.claim !== undefined && this.st.lateClaims.includes(event.claim))
          this.lateClaimAnswer(event.claim, event.answer);
        else {
          const task = this.task(event.actor);
          const claim = task?.kind === "move" ? task.claim
            : task?.step.at === "claim" || task?.step.at === "reassertClaim" ? task.step.claim : undefined;
          if (event.claim === undefined || claim === event.claim)
            this.claimAnswer(event.actor, event.answer);
        }
        break;
      case "registrationAnswer":
        this.registrationAnswer(event.registration, event.answer);
        break;
      case "resume":
        this.resume();
        break;
      case "removalSend":
        this.removalSend(event.removal);
        break;
      case "unregisterAnswer":
        this.unregisterAnswer(event.target, event.ok, event.current, event.superseded);
        break;
      case "releaseAnswer":
        this.releaseAnswer(event.key, event.ok, event.superseded);
        break;
      case "releaseDeadline":
        if (this.st.stopping) this.endStop();
        break;
      case "shutdown":
        this.shutdown();
        break;
      case "restart":
        this.restart();
        break;
    }
  }

  finish(): void {
    if (this.rules.openSettledHold) this.openSettledHold();
  }

  private openSettledHold(): void {
    const hold = this.st.hold;
    if (hold === undefined || (hold.phase !== "withheld" && hold.phase !== "displaced")) return;
    if (!holdAuthorized(this.st, hold.session, hold.role)) return;
    if (!this.sessionOpen(hold.session)) return;
    if (!replacementReady(this.st, hold.session, hold.role)) return;
    if (this.registrationPending(hold.session, hold.role, hold.automatic)) return;
    const desired = desiredRole(this.st, hold.session, this.rules);
    if (desired === undefined || !this.same(desired, hold.role)) return;
    const authority = hold.authority === "continuing" ? "continuing" : "confirmed";
    if (this.prepareHoldOpening(hold.role, hold.session, authority, hold.automatic)) return;
    const previousProjection = this.st.projection;
    const dropped = this.install(
      hold.role,
      hold.session,
      authority,
      this.prepare(hold.role, hold.session, authority)
    );
    this.syncPhase();
    if (dropped.length > 0)
      this.closeSubjects(previousProjection?.session ?? hold.session, dropped);
  }

  private prepareHoldOpening(
    role: string,
    session: string,
    authority: OpeningAuthority,
    automatic: boolean
  ): boolean {
    if (!automatic || !this.rules.automaticOpeningPreparesCleanup) return false;
    const projection = this.st.projection;
    if (
      projection === undefined ||
      projection.session !== session ||
      this.same(projection.role, role)
    )
      return false;
    const subjects = this.prepare(role, session, authority);
    const dropped = minus(this.roleOnly(projection), subjects);
    const outgoing = this.removable(session, dropped, subjects, "listener");
    if (outgoing.length === 0) return false;
    this.closeSubjects(session, this.close());
    return true;
  }

  private transcript(
    session: string,
    role: RecordedRole,
    writer: Writer,
    underLaunch: boolean,
    blank: boolean
  ): void {
    const record = this.rec(session);
    if (
      record.transcript === role &&
      record.writer === writer &&
      record.underLaunch === underLaunch &&
      record.blank === blank
    )
      return;
    this.patch(session, { transcript: role, writer, underLaunch, blank });
    if (
      this.rules.treeChangeChecksOpening &&
      session === this.st.local &&
      !this.openingCurrent(session, false)
    )
      this.staleCapture(session);
  }

  private restoreLocal(to: string): void {
    const from = this.st.local;
    this.set({ exclusion: undefined, hostCredits: {} });
    const hold = this.st.hold;
    let carried = NONE;
    if (hold !== undefined && holdContinues(this.st, to, this.rules)) {
      carried = this.rules.carryAdmittedOnly
        ? admittedSubjects(this.st, hold.session)
        : authoritySubjects(this.st, hold.session);
      if (this.rules.carryExcludesArrivingMask)
        carried = minus(carried, maskOf(this.st, to, hold.role));
      carried = meet(carried, this.st.followed);
    }
    for (const subject of this.st.followed)
      if (!carried.includes(subject)) this.unfollow(subject, false);
    this.emit({ kind: "carry", from, to, subjects: carried });
    const witness = this.st.witness;
    this.set({
      local: to,
      visit: this.st.visit + 1,
      visitOpened: false,
      witness: witness?.session === to ? undefined : witness,
    });
    if (this.st.restarted && !this.st.rolesRead.includes(to)) this.set({ rolesReadOwed: true });
    if (this.rules.arrivalFollowsAdmitted)
      for (const subject of roleRights(this.st, to, true))
        if (this.follow(subject) && !independentRights(this.st, to).includes(subject))
          this.set({ registrationOwed: true });
    this.syncPhase();
    if (from !== "") this.emit({ kind: "deregister", session: from });
  }

  private switchTo(to: string): void {
    if (to === this.st.local && to === this.st.host) return;
    this.set({ host: to });
    if (this.st.local !== to) this.restoreLocal(to);
    this.patch(to, { refusedRole: undefined });
    const hold = this.st.hold;
    if (hold !== undefined && !this.continuesAt(to)) this.endRole(true);
  }

  private continuesAt(session: string): boolean {
    const hold = this.st.hold;
    return (
      hold !== undefined &&
      !launchRefuses(this.st, session, hold.role, this.rules) &&
      holdContinues(this.st, session, this.rules)
    );
  }

  private acting(task: Pass | Move): boolean {
    if (!this.rules.taskActsOnlyWhileLive) return true;
    if (!task.live || task.visit !== this.st.visit) return false;
    return task.kind === "move" || this.sessionOpen(task.session);
  }

  private stale(current: boolean, rule = this.rules.rejectStaleObservations): boolean {
    return rule && !current;
  }

  private setPass(pass: Pass | undefined): void {
    this.set({ pass });
  }

  private updatePass(patch: Partial<Pass>): void {
    const pass = this.st.pass;
    if (pass !== undefined) this.setPass({ ...pass, ...patch });
  }

  private startPass(heartbeat: boolean, inboundFailed = false): void {
    if (this.st.pass !== undefined && !this.acting(this.st.pass)) {
      this.leaveInFlight(this.st.pass);
      this.setPass(undefined);
    }
    if (this.st.pass !== undefined || this.st.host === "") return;
    if (this.st.local !== this.st.host) this.restoreLocal(this.st.host);
    else {
      const windowSubjects = windowCredits(this.st, this.st.local);
      this.set({ hostCredits: {} });
      const dropped = this.removable(
        this.st.local,
        windowSubjects.filter((subject) => !this.st.followed.includes(subject)),
        this.surviving(this.st.local),
        "listener"
      );
      if (dropped.some((subject) => roleNamed(this.st, subject)))
        this.set({ roleRowCheck: this.st.local });
    }
    const session = this.st.host;
    const opening = !this.st.visitOpened;
    this.setPass({
      kind: "pass",
      session,
      visit: this.st.visit,
      heartbeat,
      live: true,
      opening,
      refreshing: false,
      sawScope: undefined,
      step: { at: "register" },
    });
    if (inboundFailed && opening) {
      this.set({ interestRowCheck: session });
      this.passToRegistration();
      return;
    }
    if (this.st.rolesReadOwed && this.rules.restartReadsHeldRoles) {
      this.updatePass({ step: { at: "roles" } });
      this.emit({ kind: "readRoles", session, roles: Object.keys(this.st.config.topics) });
      return;
    }
    this.passFromStart();
  }

  private passFromStart(): void {
    const pass = this.st.pass;
    if (pass === undefined) return;
    if (!pass.opening && this.st.interestRowCheck !== pass.session) {
      this.passToRegistration();
      return;
    }
    if (pass.opening && this.unknownBlank(pass.session)) {
      this.set({ visitOpened: true });
      this.passToRegistration();
      return;
    }
    if (this.rules.recoveryReadsAfterFence && this.rec(pass.session).unfenced) {
      if (this.laneBusy()) {
        this.setPass(undefined);
        return;
      }
      this.updatePass({ step: { at: "fence" } });
      this.sendRegistration("fence");
      return;
    }
    this.startRecovery(false);
  }

  private unknownBlank(session: string): boolean {
    return this.rec(session).blank && !(this.env.recorded ?? NONE).includes(session);
  }

  private rolesRead(
    actor: Actor,
    current: boolean,
    holders: Readonly<Record<string, HolderAnswer>>
  ): void {
    const pass = this.continuePass(actor);
    if (pass === undefined || pass.step.at !== "roles") return;
    if (!this.stale(current)) {
      const session = pass.session;
      const desired = desiredRole(this.st, session, this.rules);
      let unread = false;
      for (const role of Object.keys(this.st.config.topics)) {
        const answer = holders[role];
        if (answer === undefined || !answer.known) {
          unread = true;
          continue;
        }
        if (answer.holder !== session || (desired !== undefined && this.same(role, desired)))
          continue;
        if (answer.process === "renewed" && this.rules.handBackSparesRenewedProcess) {
          unread = true;
          continue;
        }
        const hold = this.st.hold;
        if (hold?.session === session && this.same(hold.role, role)) continue;
        const key = holdKey(this.st, role, session);
        const obligations = this.st.obligations;
        if ([...obligations.pending, ...obligations.abandoned, ...obligations.superseded].some((held) => keyOf(held) === key))
          continue;
        const instance = this.recordPending(key, role);
        if (answer.process !== undefined)
          this.set({
            obligations: {
              ...this.st.obligations,
              named: { ...this.st.obligations.named, [key]: answer.process },
            },
          });
        this.release(instance);
      }
      this.set({
        rolesReadOwed: unread,
        ...(unread ? {} : { rolesRead: union(this.st.rolesRead, [session]) }),
      });
    }
    this.updatePass({ step: { at: "register" } });
    this.passFromStart();
  }

  private startRecovery(refreshing: boolean): void {
    const pass = this.st.pass;
    if (pass === undefined) return;
    this.set({ interestRowCheck: pass.session });
    this.updatePass({
      refreshing,
      sawScope: liveExclusion(this.st, pass.session)?.id,
      step: { at: "interest" },
    });
    this.emit({ kind: "readInterest", session: pass.session });
  }

  private task(actor: Actor): Pass | Move | undefined {
    return actor === "pass" ? this.st.pass : actor === "move" ? this.st.move : this.st.abandoned;
  }

  private dropTask(actor: Actor): void {
    if (actor === "pass") this.set({ pass: undefined });
    else if (actor === "move") this.set({ move: undefined });
    else this.set({ abandoned: undefined });
  }

  private passFor(actor: Actor): Pass | undefined {
    const task = this.task(actor);
    return task?.kind === "pass" ? task : undefined;
  }

  private continuePass(actor: Actor): Pass | undefined {
    const pass = this.passFor(actor);
    if (pass === undefined) return undefined;
    if (!this.acting(pass)) {
      this.dropTask(actor);
      return undefined;
    }
    if (actor === "abandoned") {
      this.set({ abandoned: undefined });
      if (this.st.pass === undefined) this.setPass(pass);
      else return undefined;
    }
    return pass;
  }

  private deadline(actor: "pass" | "move"): void {
    const task = actor === "pass" ? this.st.pass : this.st.move;
    if (task === undefined) return;
    if (!this.rules.deadlineFreesQueue || !this.rules.taskActsOnlyWhileLive) {
      if (this.st.abandoned !== undefined) return;
      this.set({ abandoned: { ...task, live: false } });
      this.dropTask(actor);
      return;
    }
    this.dropTask(actor);
    this.leaveInFlight(task);
    if (
      !this.rules.abandonmentKeepsDebt &&
      task.kind === "pass" &&
      (task.step.at === "recoveryCleanup" || task.step.at === "settleCleanup")
    )
      this.patch(task.session, { debt: minus(this.rec(task.session).debt, task.step.removed) });
    if (task.kind === "pass" && this.rec(task.session).debt.length > 0)
      this.set({ interestRowCheck: task.session });
    if (task.kind !== "pass" || (task.step.at !== "register" && task.step.at !== "again")) return;
    const inFlight = this.env.registering;
    if (inFlight === undefined || inFlight.session !== task.session) return;
    if (inFlight.by !== "pass" && inFlight.by !== "again") return;
    this.set({ orphaned: inFlight });
    this.patch(task.session, { landed: union(this.rec(task.session).landed, inFlight.carried) });
    this.oweLanded(task.session);
  }

  private leaveInFlight(task: Pass | Move): void {
    const claim =
      task.kind === "move"
        ? task.claim
        : task.step.at === "claim" || task.step.at === "reassertClaim"
          ? task.step.claim
          : undefined;
    if (claim !== undefined) this.set({ lateClaims: [...this.st.lateClaims, claim] });
  }

  private lateClaimAnswer(claim: Claim, answer: ClaimAnswer): void {
    const index = this.st.lateClaims.indexOf(claim);
    if (index < 0) return;
    this.set({ lateClaims: this.st.lateClaims.filter((_, at) => at !== index) });
    const records = this.st.stopping ? this.rules.stopRecordsClaims : this.rules.lateClaimRecorded;
    if (answer.kind === "claimed" && records)
      this.recordPending(holdKey(this.st, claim.role, claim.session), claim.role);
    if (this.st.stopping && this.st.lateClaims.length === 0) this.endStop();
  }

  private registrationPending(session: string, role: string, automatic: boolean): boolean {
    const record = this.rec(session);
    if (this.rules.recoveryReadsAfterFence && (record.unfenced || record.rowUnread)) return true;
    if (!this.rules.claimWaitsForRegistration) return false;
    const inFlight = this.env.registering;
    const outside = (carried: Subjects): boolean =>
      minus(carried, targetOf(this.st, role)).length > 0;
    return (
      (inFlight !== undefined &&
        inFlight.session === session &&
        !equal(inFlight, this.st.orphaned) &&
        outside(inFlight.carried)) ||
      outside(this.rec(session).settling) ||
      (automatic &&
        this.st.removals.some(
          (removal) => removal.session === session && outside(removal.subjects)
        ))
    );
  }

  private oweLanded(session: string, landedRole?: string): boolean {
    if (!this.rules.landedCaptureOwesRemoval) return false;
    if (!this.rules.lostRightOwesCleanup && holdOpen(this.st, session)) return false;
    const projection = this.st.projection;
    const surviving =
      landedRole !== undefined &&
      projection !== undefined &&
      !this.same(projection.role, landedRole)
        ? NONE
        : this.surviving(session);
    const owed = this.removable(session, this.rec(session).landed, surviving, "listener");
    const debt = this.rec(session).debt;
    if (owed.every((subject) => debt.includes(subject))) return false;
    this.patch(session, { debt: union(debt, owed) });
    this.set({ interestRowCheck: session });
    return true;
  }

  private interestRead(
    actor: Actor,
    current: boolean,
    row: Subjects | undefined,
    rowRole: string | null
  ): void {
    const pass = this.continuePass(actor);
    if (pass === undefined) return;
    const known = row === undefined ? undefined : row.map((form) => subjectOfForm(this.st, form));
    if (pass.step.at === "rowRead") {
      const decision = pass.step.decision;
      const stale =
        decision === undefined
          ? this.stale(current, this.rules.rowReadChecksCurrent)
          : this.stale(current, this.rules.decidedRowReadChecksCurrent) ||
            decision.revision !== this.st.roleDecisions;
      if (stale) {
        this.setPass(undefined);
        return;
      }
      if (!this.rules.settlementExpandsShortForms) {
        this.settleTopicsAfterRead(decision, row === undefined ? undefined : set(row));
        return;
      }
      this.recordShortForms(pass.session, row);
      this.settleTopicsAfterRead(decision, known === undefined ? undefined : set(known));
      return;
    }
    if (pass.step.at === "rowRole") {
      const { registered, lineage, failed } = pass.step;
      if (this.stale(current)) {
        this.startSettle(registered);
        return;
      }
      if (known !== undefined && rowRole !== null) {
        this.updatePass({ rowRole });
        this.settleWith(registered, wantable(this.st, pass.session, rowRole, this.rules), false);
        return;
      }
      const rest = lineage.slice(1);
      const unread = failed || known === undefined;
      const next = rest[0];
      if (next === undefined) {
        this.settleWith(registered, undefined, unread);
        return;
      }
      this.updatePass({ step: { at: "rowRole", registered, lineage: rest, failed: unread } });
      this.emit({ kind: "readInterest", session: next });
      return;
    }
    if (pass.step.at !== "interest") return;
    if (this.stale(current)) {
      this.startRecovery(true);
      return;
    }
    this.recordShortForms(pass.session, row);
    if (pass.refreshing && known === undefined) {
      this.recoveryFailed();
      return;
    }
    const read =
      this.st.config.readsRowRole === true && known !== undefined ? rowRole : undefined;
    if (read !== undefined) this.updatePass({ rowRole: read });
    const roleAtRead = recordedRole(this.st, pass.session, this.rules);
    const wanted = desiredRole(this.st, pass.session, this.rules, read);
    const rowSubjects = known === undefined ? undefined : set(known);
    if (rowSubjects !== undefined) {
      if (this.rec(pass.session).rowUnread && !this.rec(pass.session).unfenced)
        this.patch(pass.session, { rowUnread: false });
      this.noteStaleRow(pass.session, rowSubjects);
    }
    if (wanted !== undefined) {
      this.updatePass({ step: { at: "holder", row: rowSubjects, keys: row, wanted, roleAtRead } });
      this.emit({ kind: "readHolder", role: wanted });
      return;
    }
    this.recoveryBranch({
      row: rowSubjects,
      keys: row,
      wanted: undefined,
      holderKnown: false,
      roleAtRead,
      opening: undefined,
    });
  }

  private recordShortForms(session: string, row: Subjects | undefined): void {
    if (row === undefined) return;
    const forms = row.filter((form) => subjectOfForm(this.st, form) !== form);
    this.set({ shortRegistry: forms.length === 0 ? undefined : { session, forms: set(forms) } });
  }

  private holderRead(
    actor: Actor,
    current: boolean,
    answer: HolderAnswer,
    lastSeen: "same" | "changed" | undefined
  ): void {
    const task = this.passFor(actor);
    if (
      task?.step.at === "reapRead" &&
      !this.rules.rereadRecordsWhileActing &&
      !this.acting(task)
    ) {
      this.reapRead(task, answer, lastSeen);
      this.dropTask(actor);
      return;
    }
    const pass = this.continuePass(actor);
    if (pass === undefined) return;
    const session = pass.session;
    if (pass.step.at === "reapRead") {
      const { desired, decided } = pass.step;
      if (this.stale(current)) {
        this.emit({ kind: "readHolder", role: pass.step.claim.role });
        return;
      }
      if (this.reapRead(pass, answer, lastSeen)) this.markSettled(session);
      this.settleTopics(decided ? this.decision(desired) : undefined);
      return;
    }
    if (pass.step.at === "reassertRead") {
      if (this.stale(current, this.rules.reassertReadChecksCurrent)) {
        this.setPass(undefined);
        return;
      }
      this.reassertRead(pass.step.role, answer);
      return;
    }
    if (pass.step.at === "lineageHolder") {
      if (this.stale(current)) {
        this.startSettle(true);
        return;
      }
      const holder = answer.known ? answer.holder : null;
      const supersedes =
        this.rules.supersedesLineageHolder &&
        holder !== null &&
        holder !== session &&
        lineageOf(this.st, session).includes(holder)
          ? holder
          : undefined;
      this.claimFor(pass.step.desired, supersedes, false);
      return;
    }
    if (pass.step.at !== "holder") return;
    if (this.stale(current)) {
      this.startRecovery(true);
      return;
    }
    const { row, keys, wanted, roleAtRead } = pass.step;
    const holder = answer.known ? answer.holder : undefined;
    const knownOther = answer.known && holder !== null && holder !== session;
    const proof = this.rec(session).proof;
    const contradicted = this.rec(session).contradicted.includes(canonicalRole(this.st, wanted));
    const preserves =
      !answer.known &&
      row !== undefined &&
      proof !== undefined &&
      this.same(proof.role, wanted) &&
      !(this.rules.contradictionBlocksRestore && contradicted) &&
      within(targetOf(this.st, wanted), meet(proof.subjects, row));
    if (answer.known) {
      if (!knownOther) this.observe(session, wanted);
      else if (!readNamesCarriedHold(this.st, session, wanted, answer, this.rules))
        this.contradict(session, wanted);
    }
    const restore =
      (answer.known && (holder === null || holder === session)) ||
      preserves ||
      (!answer.known && holdAuthorized(this.st, session, wanted) && !heldTopicsOpen(this.st));
    const opening: PreparedOpening | undefined = restore
      ? (() => {
          const authority: OpeningAuthority =
            holdAuthorized(this.st, session, wanted) && holdContinues(this.st, session, this.rules)
              ? "continuing"
              : "unconfirmed";
          return { role: wanted, authority, subjects: this.prepare(wanted, session, authority) };
        })()
      : undefined;
    this.recoveryBranch({ row, keys, wanted, holderKnown: answer.known, roleAtRead, opening });
  }

  private reapRead(
    pass: Pass,
    answer: HolderAnswer,
    lastSeen: "same" | "changed" | undefined
  ): boolean {
    if (pass.step.at !== "reapRead") return false;
    const { claim, holder, instance } = pass.step;
    return this.reapAbandoned(claim, holder, instance, answer, lastSeen);
  }

  private reapAbandoned(
    claim: Claim,
    holder: string,
    instance: string,
    answer: HolderAnswer,
    lastSeen: "same" | "changed" | undefined
  ): boolean {
    const read = answer.known && answer.holder === holder ? lastSeen : undefined;
    const obligations = this.st.obligations;
    if (read === undefined || !obligations.abandoned.includes(instance)) return false;
    if (!obligations.seen.includes(instance)) {
      this.set({ obligations: { ...obligations, seen: union(obligations.seen, [instance]) } });
      return false;
    }
    if (read !== "changed" || !this.rules.changedLastSeenRefuses) return false;
    this.set({
      obligations: {
        ...obligations,
        abandoned: minus(obligations.abandoned, [instance]),
        seen: minus(obligations.seen, [instance]),
      },
    });
    this.patch(claim.session, { refusedRole: claim.role });
    this.ended(claim.session, claim.role, "refusal");
    return true;
  }

  private recoveryBranch(reads: RecoveryReads): void {
    const pass = this.st.pass;
    if (pass === undefined) return;
    const session = pass.session;
    this.updatePass({ step: { at: "recovered", reads } });
    this.emit({
      kind: "recovered",
      session,
      row: reads.row,
      keys: reads.keys,
      opening: reads.opening?.subjects ?? NONE,
      excluded: this.excluded(session),
    });
  }

  private recoveryRestored(release: Subjects): void {
    const pass = this.st.pass;
    if (pass === undefined || pass.step.at !== "recovered") return;
    const { reads } = pass.step;
    const session = pass.session;
    if (session === this.st.local) {
      const released = this.removable(session, release, this.surviving(session), "listener").filter(
        (subject) => !this.st.followed.includes(subject)
      );
      if (released.length > 0) this.queueRemoval(session, released, "released");
    }
    const { opening } = reads;
    if (opening !== undefined) {
      const projection = this.st.projection;
      const dropped =
        projection === undefined ? NONE : minus(this.roleOnly(projection), opening.subjects);
      const stale =
        this.rules.openingCleansStaleRow && reads.row !== undefined
          ? this.removable(
              session,
              reads.row.filter(
                (subject) =>
                  roleNamed(this.st, subject) &&
                  !targetOf(this.st, opening.role).includes(subject) &&
                  !opening.subjects.includes(subject) &&
                  !this.removalAsked(session, subject, this.rules.staleCleanupSparesRemoving)
              ),
              opening.subjects,
              "listener"
            )
          : NONE;
      const cleanup = minus(union(this.rec(session).debt, dropped, stale), opening.subjects);
      if (cleanup.length > 0 && this.rules.openingRecoveryCleans) {
        this.startRecoveryCleanup(reads, cleanup, opening.subjects);
        return;
      }
      this.commitOpening(reads);
      return;
    }
    const debt = this.rec(session).debt;
    if (debt.length > 0 && this.rules.noOpeningRecoveryCleans) {
      this.startRecoveryCleanup(reads, debt, NONE);
      return;
    }
    this.finishNoOpening(reads);
  }

  private startRecoveryCleanup(
    reads: RecoveryReads,
    subjects: Subjects,
    surviving: Subjects
  ): void {
    const pass = this.st.pass;
    if (pass === undefined) return;
    const session = pass.session;
    const expanded = expandTopics(subjects);
    const owed = union(subjects, expanded);
    this.patch(session, { debt: union(this.rec(session).debt, subjects) });
    for (const subject of this.removable(
      this.st.local,
      expanded,
      session === this.st.local ? surviving : this.surviving(this.st.local),
      "parent"
    ))
      this.unfollow(subject, true);
    const removed = this.removable(session, expanded, surviving, "listener");
    if (removed.length === 0) {
      this.patch(session, { debt: minus(this.rec(session).debt, owed) });
      this.afterRecoveryCleanup(reads);
      return;
    }
    const request = this.request(session, removed, true);
    this.updatePass({
      step: { at: "recoveryCleanup", reads, subjects: owed, removed, surviving, request },
    });
    this.emit({
      kind: "unregister",
      session,
      subjects: removed,
      request,
      removal: "cleanup",
      mapped: this.st.shortRegistry?.session === session,
    });
  }

  private afterRecoveryCleanup(reads: RecoveryReads): void {
    if (reads.opening !== undefined) this.commitOpening(reads);
    else this.finishNoOpening(reads);
  }

  private commitOpening(reads: RecoveryReads): void {
    const pass = this.st.pass;
    const opening = reads.opening;
    if (pass === undefined || opening === undefined) return;
    const session = pass.session;
    this.install(opening.role, session, opening.authority, opening.subjects);
    this.set({
      witness: {
        role: opening.role,
        session,
        visit: this.st.visit,
        recordedRole: reads.roleAtRead,
        subjects: opening.subjects,
      },
    });
    this.patch(session, { debt: minus(this.rec(session).debt, opening.subjects) });
    this.recoveryDone(reads.row);
  }

  private finishNoOpening(reads: RecoveryReads): void {
    const pass = this.st.pass;
    if (pass === undefined) return;
    const session = pass.session;
    const projection = this.st.projection;
    if (
      projection?.session === session &&
      this.st.hold === undefined &&
      (reads.row !== undefined || !this.openingCurrent(session))
    ) {
      const rights = liveFollowRights(this.st, session, this.rules);
      for (const subject of this.close())
        if (!rights.includes(subject)) this.unfollow(subject, true);
    }
    if (reads.row !== undefined && !reads.holderKnown && reads.wanted !== undefined) {
      const proof = this.rec(session).proof;
      if (proof !== undefined && this.same(proof.role, reads.wanted)) {
        this.ended(session, reads.wanted, "insufficient");
        this.clearProof(session, reads.wanted);
      }
    }
    this.recoveryDone(reads.row);
  }

  private markApplied(): void {
    if (!this.rules.recoveryAppliesExclusion) return;
    const pass = this.st.pass;
    if (pass === undefined || pass.sawScope === undefined) return;
    const scope = liveExclusion(this.st, pass.session);
    if (scope !== undefined && scope.id === pass.sawScope && !scope.applied)
      this.set({ exclusion: { ...scope, applied: true } });
  }

  private recoveryDone(row: Subjects | undefined): void {
    const pass = this.st.pass;
    if (pass === undefined) return;
    const session = pass.session;
    const owed = row === undefined || this.rec(session).debt.length > 0;
    this.set({ roleRowCheck: session, interestRowCheck: owed ? session : "" });
    this.markApplied();
    if (pass.opening) this.set({ visitOpened: true });
    this.passToRegistration();
  }

  private recoveryFailed(): void {
    const pass = this.st.pass;
    if (pass === undefined) return;
    this.set({ interestRowCheck: pass.session });
    this.markApplied();
    this.passToRegistration();
  }

  private laneBusy(): boolean {
    return this.env.registering !== undefined || this.sending;
  }

  private passToRegistration(): void {
    if (this.laneBusy()) {
      this.updatePass({ step: { at: "lane" } });
      return;
    }
    this.updatePass({ step: { at: "register" } });
    this.sendRegistration("pass");
  }

  private resume(): void {
    const pass = this.st.pass;
    if (pass === undefined) return;
    if (!this.acting(pass)) {
      this.setPass(undefined);
      return;
    }
    if (pass.step.at === "lane" && !this.laneBusy()) {
      this.updatePass({ step: { at: "register" } });
      this.sendRegistration("pass");
    } else if (pass.step.at === "moves" && this.st.move === undefined) {
      this.startSettle(pass.step.registered);
    }
  }

  private exposed(session: string): Subjects {
    if (this.rules.captureAdmittedOnly) {
      const rights = union(followRights(this.st, session), roleRights(this.st, session, true));
      return this.st.followed.filter(
        (subject) => roleNamed(this.st, subject) && !rights.includes(subject)
      );
    }
    const projection = this.st.projection;
    if (projection === undefined || projection.session !== session) return NONE;
    const rights = union(followRights(this.st, session), authoritySubjects(this.st, session));
    return projection.subjects.filter(
      (subject) =>
        this.st.followed.includes(subject) &&
        this.roleOnly(projection).includes(subject) &&
        !rights.includes(subject)
    );
  }

  private waiting(session: string): Subjects {
    if (!this.rules.captureAdmittedOnly || !this.rules.staleCaptureRefusesSend) return NONE;
    const exposed = this.exposed(session);
    return this.rules.captureKeepsRowSubjects ? minus(exposed, this.env.registered) : exposed;
  }

  private openingCurrent(session: string, atCapture = true): boolean {
    if (this.rules.captureAdmittedOnly) return this.exposed(session).length === 0;
    if ((atCapture && this.st.host !== session) || this.exposed(session).length === 0) return true;
    if (atCapture) return projectionCurrent(this.st, session);
    return (
      (heldTopicsOpen(this.st) && holdContinues(this.st, session, this.rules)) ||
      witnessValid(this.st, session)
    );
  }

  private staleCapture(session: string): void {
    const projection = this.st.projection;
    const kept = this.rules.captureSparesHeldSubjects
      ? liveFollowRights(this.st, session, this.rules)
      : followRights(this.st, session);
    const dropped = this.rules.captureAdmittedOnly
      ? minus(this.exposed(session), kept)
      : projection === undefined
        ? NONE
        : minus(this.roleOnly(projection), kept);
    for (const subject of dropped) {
      this.patch(session, { debt: union(this.rec(session).debt, [subject]) });
      this.unfollow(subject, true);
    }
    this.set({ interestRowCheck: session });
  }

  private sendRegistration(by: Registration["by"], requested?: Subjects): void {
    const session = this.st.local;
    this.adoptFor(session);
    if (!this.openingCurrent(session)) {
      this.staleCapture(session);
      if (this.rules.staleCaptureRefusesSend && !this.rules.captureAdmittedOnly) {
        this.registrationEnded(by, "notSent", liveExclusion(this.st, session)?.id);
        return;
      }
    }
    const carried = this.captureSet(session);
    const projection = this.st.projection;
    const contributed =
      projection?.session === session && projectionCurrent(this.st, session)
        ? meet(projection.subjects, this.st.followed)
        : NONE;
    this.sending = true;
    this.set({ registrationOwed: false });
    this.emit({
      kind: "register",
      registration: {
        by,
        session,
        visit: this.st.visit,
        carried,
        contributed,
        projectionRole: projection?.role,
        scope: liveExclusion(this.st, session)?.id,
        ...(requested === undefined ? {} : { requested }),
      },
    });
  }

  private registrationAnswer(registration: Registration, answer: RegistrationAnswer): void {
    const session = registration.session;
    const current = registration.visit === this.st.visit && session === this.st.local;
    if (this.st.orphaned !== undefined && equal(registration, this.st.orphaned)) {
      this.set({ orphaned: undefined });
      return;
    }
    if (
      (answer.kind === "accepted" || answer.kind === "unanswered") &&
      registration.by === "pass" &&
      this.st.pass?.step.at === "register" &&
      this.st.pass.session === session &&
      registration.carried.length > 0
    )
      this.patch(session, { settling: union(this.rec(session).settling, registration.carried) });
    if (answer.kind === "accepted") {
      if (this.rec(session).landed.length > 0) this.patch(session, { landed: NONE });
      if (this.rec(session).unfenced) this.patch(session, { unfenced: false });
      const projection = this.st.projection;
      if (
        current &&
        this.st.host === session &&
        projection !== undefined &&
        registration.projectionRole !== undefined &&
        this.same(registration.projectionRole, projection.role) &&
        projection.session === session &&
        witnessValid(this.st, session)
      ) {
        const offered = this.rules.proofFromContribution
          ? meet(projection.subjects, registration.contributed)
          : meet(projection.subjects, registration.carried);
        if (offered.length > 0)
          this.saveProof(
            session,
            projection.role,
            offered,
            true,
            projection.authority === "unconfirmed"
          );
      }
      this.registrationEnded(registration.by, "accepted", registration.scope);
      return;
    }
    if (answer.kind === "superseded") {
      this.registrationEnded(registration.by, "error", registration.scope);
      return;
    }
    if (answer.kind === "refused") {
      const refused = meet(answer.subjects, registration.carried);
      if (!current) {
        this.registrationEnded(registration.by, "notSent", registration.scope);
        return;
      }
      if (this.rules.refusalMasksOpening) this.refuseOpeningSubjects(session, refused);
      for (const subject of refused) this.unfollow(subject, false);
      if (this.rules.refusalOwesRowCheck) this.set({ roleRowCheck: session });
      if (this.rules.claimWaitsForRefusedRow) {
        const stale = meet(refused, this.env.registered).filter((subject) =>
          roleNamed(this.st, subject)
        );
        if (stale.length > 0)
          this.patch(session, { settling: union(this.rec(session).settling, stale) });
      }
      if (!this.openingCurrent(session)) {
        this.staleCapture(session);
        this.set({
          exclusion: {
            id: this.nextSerial(),
            owner: session,
            visit: this.st.visit,
            subjects: union(liveExclusion(this.st, session)?.subjects ?? NONE, refused),
            applied: false,
          },
        });
        this.registrationEnded(registration.by, "notSent", registration.scope);
        return;
      }
      if (this.rules.openSettledHold) this.openSettledHold();
      const refusedAt: Record<string, number> = {};
      for (const [subject, version] of Object.entries(registration.refusedAt ?? {}))
        if ((this.st.admitted[`${session} ${subject}`] ?? 0) === version)
          refusedAt[subject] = version;
      for (const subject of refused)
        refusedAt[subject] = this.st.admitted[`${session} ${subject}`] ?? 0;
      const refusedSoFar = set(Object.keys(refusedAt));
      const carried = this.rules.refusalRetryCarriesCurrent
        ? minus(this.captureSet(session), refusedSoFar)
        : meet(minus(registration.carried, refused), union(this.st.followed, this.env.children));
      this.sending = true;
      this.emit({
        kind: "register",
        registration: { ...registration, carried, refused: refusedSoFar, refusedAt },
      });
      return;
    }
    if (answer.kind === "unanswered") {
      this.patch(session, { landed: union(this.rec(session).landed, registration.carried) });
      this.oweLanded(session);
    }
    this.registrationEnded(
      registration.by,
      answer.kind === "unanswered" ? "error" : "notSent",
      registration.scope
    );
  }

  private registrationEnded(
    by: Registration["by"],
    outcome: "accepted" | "error" | "notSent",
    scopeRead: number | undefined
  ): void {
    if (by === "fence") {
      const pass = this.st.pass;
      if (pass === undefined || pass.step.at !== "fence") return;
      if (outcome === "accepted" && this.acting(pass)) this.startRecovery(false);
      else this.setPass(undefined);
      return;
    }
    if (by !== "pass" && by !== "again") return;
    const pass = this.st.pass;
    if (pass === undefined || pass.step.at !== (by === "pass" ? "register" : "again")) return;
    if (outcome === "notSent" && !this.rules.unsentRegistrationEndsWait) return;
    const scope = liveExclusion(this.st, pass.session);
    if (
      scope !== undefined &&
      scope.id === scopeRead &&
      (scope.applied || !this.rules.exclusionRetiresOnlyApplied) &&
      this.acting(pass) &&
      (outcome !== "notSent" || !this.rules.exclusionRetiresOnlyOnDecision)
    )
      this.set({ exclusion: undefined });
    if (!this.acting(pass) || by === "again") {
      this.setPass(undefined);
      return;
    }
    const registered = outcome === "accepted";
    if (this.parkForMove(registered)) return;
    this.startSettle(registered);
  }

  private startSettle(registered: boolean): void {
    const pass = this.st.pass;
    if (pass === undefined) return;
    const session = pass.session;
    if (this.parkForMove(registered)) return;
    if (
      this.st.config.readsRowRole === true &&
      wantsRowRole(this.st, session, this.rules) &&
      this.readsRows(session)
    ) {
      const lineage = lineageOf(this.st, session);
      this.updatePass({ step: { at: "rowRole", registered, lineage, failed: false } });
      this.emit({ kind: "readInterest", session: lineage[0] ?? session });
      return;
    }
    this.settleWith(registered, desiredRole(this.st, session, this.rules), false);
  }

  private readsRows(session: string): boolean {
    const settled = this.st.settled;
    return settled !== session && (!this.rec(session).blank || settled !== "");
  }

  private markSettled(session: string): void {
    if (this.st.config.readsRowRole === true) this.set({ settled: session });
  }

  private settleWith(registered: boolean, desired: string | undefined, unknown: boolean): void {
    const pass = this.st.pass;
    if (pass === undefined) return;
    if (this.parkForMove(registered)) return;
    const hold = this.st.hold;
    if (hold !== undefined && (desired === undefined || !this.same(hold.role, desired))) {
      this.endRole(false);
      const instance = this.recordPending(holdKey(this.st, hold.role, hold.session), hold.role);
      this.updatePass({ step: {
        at: "settleRelease", instance, seen: [instance],
        registered, desired, unknown,
      } });
      this.release(instance, hold.role);
      return;
    }
    this.settleReleases(registered, desired, unknown, NONE);
  }

  private settleReleases(
    registered: boolean,
    desired: string | undefined,
    unknown: boolean,
    seen: Subjects
  ): void {
    const pass = this.st.pass;
    if (pass === undefined) return;
    if (!this.acting(pass)) {
      this.setPass(undefined);
      return;
    }
    if (this.parkForMove(registered)) return;
    for (;;) {
      const instance = this.st.obligations.pending.find((held) => !seen.includes(held));
      if (instance === undefined) break;
      seen = union(seen, [instance]);
      const start = this.effects.length;
      this.settleEnded(desired, [instance]);
      if (this.effects.some((effect, index) => index >= start && effect.kind === "release")) {
        this.updatePass({ step: {
          at: "settleRelease", instance, seen,
          registered, desired, unknown,
        } });
        return;
      }
    }
    this.settleDecision(registered, desired, unknown);
  }

  private parkForMove(registered: boolean): boolean {
    if (!this.rules.settlementWaitsForMoves || this.st.move === undefined) return false;
    this.updatePass({ step: { at: "moves", registered } });
    return true;
  }

  private settleDecision(registered: boolean, desired: string | undefined, unknown: boolean): void {
    const pass = this.st.pass;
    if (pass === undefined) return;
    const session = pass.session;
    if (this.parkForMove(registered)) return;
    const wantedNow = desiredRole(this.st, session, this.rules, pass.rowRole);
    if (desired !== wantedNow && (desired === undefined || wantedNow === undefined || !this.same(desired, wantedNow))) {
      this.startSettle(registered);
      return;
    }
    if (!registered) {
      this.settleTopics(undefined);
      return;
    }
    if (desired === undefined) {
      if (unknown) {
        this.settleTopics(undefined);
        return;
      }
      this.markSettled(session);
      this.settleTopics(this.decision(undefined));
      return;
    }
    const launch = this.st.config.launch;
    const launched =
      this.rules.launchClaimsHard &&
      launch !== undefined &&
      this.same(desired, launch.role) &&
      session === launch.session;
    const current = this.st.hold;
    if (
      !launched &&
      current !== undefined &&
      current.authority === "confirmed" &&
      this.same(current.role, desired) &&
      current.session === session
    ) {
      this.markSettled(session);
      if (!pass.heartbeat) {
        this.settleTopics(this.decision(desired));
        return;
      }
      this.updatePass({ step: { at: "reassertRead", role: desired } });
      this.emit({ kind: "readHolder", role: desired });
      return;
    }
    if (this.rules.inboundOffClaimsNothing && this.st.config.inbound === false) {
      this.markSettled(session);
      this.settleTopics(this.decision(desired));
      return;
    }
    let supersedes =
      current !== undefined && this.same(current.role, desired) && current.session !== ""
        ? current.session
        : undefined;
    const predecessor = this.st.predecessor;
    if (
      !launched &&
      supersedes === undefined &&
      predecessor !== undefined &&
      predecessor.session === session &&
      this.same(predecessor.role, desired)
    )
      supersedes = predecessor.previous;
    if (
      this.st.config.readsLineageHolder === true &&
      !launched &&
      supersedes === undefined &&
      lineageOf(this.st, session).length > 1
    ) {
      this.updatePass({ step: { at: "lineageHolder", desired } });
      this.emit({ kind: "readHolder", role: desired });
      return;
    }
    this.claimFor(desired, supersedes, launched);
  }

  private claimFor(desired: string, supersedes: string | undefined, launched: boolean): void {
    const pass = this.st.pass;
    if (pass === undefined) return;
    if (this.parkForMove(true)) return;
    const session = pass.session;
    if (!this.ready(session, desired)) {
      this.settleTopics(undefined);
      return;
    }
    const current = this.st.hold;
    const claim: Claim = {
      role: desired,
      session,
      soft: !launched,
      previousRole: current?.role,
      previousSession: current?.session,
    };
    this.updatePass({
      step: {
        at: "claim",
        claim,
        desired,
        ...(launched || supersedes === undefined ? {} : { supersedes }),
      },
    });
    this.emit({
      kind: "claim",
      session,
      role: desired,
      soft: !launched,
      automatic: true,
      previousSession: launched ? undefined : supersedes,
    });
  }

  private reassertRead(role: string, answer: HolderAnswer): void {
    const pass = this.st.pass;
    if (pass === undefined) return;
    if (this.parkForMove(true)) return;
    const session = pass.session;
    if (!answer.known) {
      this.setPass(undefined);
      return;
    }
    const holder = answer.holder;
    if (holder === null || holder === session) this.observe(session, role);
    else if (
      this.rules.heartbeatReadDecides &&
      !readNamesCarriedHold(this.st, session, role, answer, this.rules)
    )
      this.contradict(session, role);
    const hold = this.st.hold;
    if (hold === undefined || !this.same(hold.role, role)) {
      this.settleTopics(undefined);
      return;
    }
    if (holder === session && answer.process === undefined) {
      this.settleTopics(this.decision(role));
      return;
    }
    if (!this.ready(session, role)) {
      this.settleTopics(undefined);
      return;
    }
    this.updatePass({
      step: {
        at: "reassertClaim",
        role,
        claim: {
          role,
          session,
          soft: true,
          previousRole: hold.role,
          previousSession: hold.session,
        },
      },
    });
    this.emit({
      kind: "claim",
      session,
      role,
      soft: true,
      automatic: true,
      previousSession: undefined,
    });
  }

  private reassertClaim(role: string, answer: ClaimAnswer, decided: boolean): void {
    const pass = this.st.pass;
    if (pass === undefined) return;
    const session = pass.session;
    const hold = this.st.hold;
    if (hold === undefined || !this.same(hold.role, role)) {
      this.settleTopics(undefined);
      return;
    }
    if (answer.kind === "unanswered") {
      this.setPass(undefined);
      return;
    }
    if (answer.kind === "held") {
      if (answer.holder === session) {
        this.observe(session, role);
      } else {
        this.endRole(false);
        this.patch(session, { refusedRole: role });
        this.ended(session, role, "refusal");
      }
      this.settleTopics(decided ? this.decision(role) : undefined);
      return;
    }
    this.landHold(role, session, "confirmed");
    this.settleTopics(decided ? this.decision(role) : undefined);
  }

  private decision(role: string | undefined): Decision {
    return { role, revision: this.st.roleDecisions };
  }

  private settleTopics(decision: Decision | undefined): void {
    const pass = this.st.pass;
    if (pass === undefined) return;
    if (this.st.roleRowCheck === pass.session) {
      this.updatePass({ step: { at: "rowRead", decision } });
      this.emit({ kind: "readInterest", session: pass.session });
      return;
    }
    this.settleTopicsAfterRead(decision, undefined);
  }

  private settleTopicsAfterRead(decision: Decision | undefined, row: Subjects | undefined): void {
    const pass = this.st.pass;
    if (pass === undefined) return;
    const session = pass.session;
    const opened = this.st.projection;
    if (decision !== undefined) this.endHostOpenings(session, decision.role, "unwanted");
    if (this.rec(session).debt.length > 0) {
      this.setPass(undefined);
      return;
    }
    let unregister = NONE;
    if (
      opened !== undefined &&
      this.st.hold === undefined &&
      (opened.session !== session ||
        (decision !== undefined &&
          (decision.role === undefined || !this.same(opened.role, decision.role))))
    )
      unregister = this.close();
    if (row !== undefined) {
      this.set({ roleRowCheck: "" });
      if (this.rules.lostRightOwesCleanup || !holdOpen(this.st, session))
        unregister = union(
          unregister,
          row.filter(
            (subject) =>
              roleNamed(this.st, subject) &&
              !this.st.followed.includes(subject) &&
              !this.removalAsked(session, subject, this.rules.settlementSparesRemoving)
          )
        );
    }
    const expanded = expandTopics(unregister);
    const surviving = this.surviving(session);
    for (const subject of this.removable(
      this.st.local,
      expanded,
      session === this.st.local ? surviving : this.surviving(this.st.local),
      "parent"
    ))
      this.unfollow(subject, true);
    const removed = this.removable(session, expanded, surviving, "listener");
    if (removed.length === 0) {
      this.patch(session, { debt: minus(this.rec(session).debt, expanded) });
      this.endSettlement();
      return;
    }
    if (this.rules.settlementCleanupOwedFromSend)
      this.patch(session, { debt: union(this.rec(session).debt, removed) });
    const request = this.request(session, removed, true);
    this.updatePass({
      step: { at: "settleCleanup", subjects: expanded, removed, surviving, request },
    });
    this.emit({
      kind: "unregister",
      session,
      subjects: removed,
      request,
      removal: "cleanup",
      mapped: this.st.shortRegistry?.session === session,
    });
  }

  private endSettlement(): void {
    const pass = this.st.pass;
    if (pass === undefined) return;
    const rowUnread = this.rules.claimWaitsForRefusedRow && this.st.roleRowCheck === pass.session;
    if (this.rec(pass.session).settling.length > 0 && !rowUnread)
      this.patch(pass.session, { settling: NONE });
    if (this.st.registrationOwed && !this.laneBusy() && this.acting(pass)) {
      this.updatePass({ step: { at: "again" } });
      this.sendRegistration("again");
      return;
    }
    this.setPass(undefined);
  }

  private decisionStands(task: Pass | Move): boolean {
    if (!this.rules.claimDropsReplacedDecision || task.kind === "move") return true;
    const wanted =
      task.step.at === "claim"
        ? task.step.desired
        : task.step.at === "reassertClaim"
          ? task.step.role
          : undefined;
    const desired = desiredRole(
      this.st,
      task.session,
      this.rules,
      task.kind === "pass" ? task.rowRole : undefined
    );
    return wanted !== undefined && desired !== undefined && this.same(wanted, desired);
  }

  private claimSend(claim: Claim): void {
    const pass = this.st.pass;
    if (
      !this.rules.settlementWaitsForMoves ||
      pass === undefined ||
      (pass.step.at !== "claim" && pass.step.at !== "reassertClaim") ||
      pass.step.claim !== claim ||
      !this.acting(pass)
    )
      return;
    if (this.parkForMove(true)) return;
    const hold = this.st.hold;
    const holdKept =
      hold === undefined
        ? claim.previousRole === undefined
        : claim.previousRole !== undefined &&
          this.same(hold.role, claim.previousRole) &&
          hold.session === claim.previousSession;
    if (!this.decisionStands(pass) || !holdKept) {
      this.startSettle(true);
      return;
    }
    if (!this.ready(pass.session, claim.role)) this.settleTopics(undefined);
  }

  private claimAnswer(actor: Actor, reply: ClaimAnswer): void {
    const task = this.task(actor);
    if (task === undefined) return;
    const decided = this.decisionStands(task);
    if (task.kind === "pass" && task.step.at === "reassertClaim") {
      const pass = this.continuePass(actor);
      if (pass !== undefined && pass.step.at === "reassertClaim")
        this.reassertClaim(pass.step.role, reply, decided);
      return;
    }
    const claim =
      task.kind === "move" ? task.claim : task.step.at === "claim" ? task.step.claim : undefined;
    if (claim === undefined) return;
    const { role, session } = claim;
    if (task.kind === "pass" && task.step.at === "claim") {
      if (reply.kind === "unanswered" && claim.soft && task.step.supersedes !== undefined)
        this.set({ predecessor: { session, role, previous: task.step.supersedes } });
      else if (reply.kind !== "unanswered" && this.st.predecessor?.session === session &&
          this.same(this.st.predecessor.role, role))
        this.set({ predecessor: undefined });
    }
    this.selfConfirmed =
      this.rules.selfConflictAnswersClaim &&
      claim.soft &&
      reply.kind === "held" &&
      reply.holder === session;
    const answer: ClaimAnswer = this.selfConfirmed ? { kind: "claimed" } : reply;
    if (!task.live) {
      if (answer.kind === "claimed" && this.rules.lateClaimRecorded)
        this.recordPending(holdKey(this.st, role, session), role);
      if (this.rules.taskActsOnlyWhileLive) {
        this.dropTask(actor);
        return;
      }
    }
    this.dropTask(actor);
    if (answer.kind === "claimed") {
      this.patch(session, { refusedRole: undefined });
      this.forgetHoldsOf(role);
    }
    if (!this.sessionOpen(session)) {
      if (answer.kind === "claimed") this.moveHold(claim, false, task.kind === "pass");
      return;
    }
    if (answer.kind === "unanswered") {
      if (task.kind === "move") return;
    } else if (answer.kind === "held") {
      if (answer.holder === session) this.observe(session, role);
      if (!claim.soft) {
        if (answer.holder !== session) {
          const hold = this.st.hold;
          if (hold?.session === session && this.same(hold.role, role)) this.endRole(false);
          else this.closeSubjects(session, this.closeAndEndOpening(session, role, "refusal"));
          this.ended(session, role, "refusal");
        }
      } else if (answer.holder === session) {
        if (
          claim.previousRole !== undefined &&
          this.same(claim.previousRole, role) &&
          claim.previousSession !== session
        )
          this.landHold(role, session, "continuing", task.kind === "pass");
      } else {
        const hold = this.st.hold;
        const addressed =
          hold !== undefined && hold.session === session && this.same(hold.role, role);
        if (!this.rules.claimRefusalKeepsUnrelatedHold ||
            (hold !== undefined && this.same(hold.role, role))) this.endRole(false);
        if (!addressed)
          this.closeSubjects(session, this.closeAndEndOpening(session, role, "refusal"));
        const heldBy = holdKey(this.st, role, answer.holder);
        const abandoned = this.st.obligations.abandoned.find(
          (instance) => keyOf(instance) === heldBy
        );
        if (abandoned === undefined) {
          this.patch(session, { refusedRole: role });
          this.ended(session, role, "refusal");
        } else if (
          this.st.config.rereadsAbandonedHolder === true &&
          task.kind === "pass" &&
          task.step.at === "claim" &&
          this.st.pass === undefined
        ) {
          this.setPass({
            ...task,
            step: {
              at: "reapRead",
              claim,
              desired: task.step.desired,
              holder: answer.holder,
              instance: abandoned,
              decided,
            },
          });
          this.emit({ kind: "readHolder", role });
          return;
        }
      }
    } else {
      this.moveHold(claim, true, task.kind === "pass");
      const hold = this.st.hold;
      if (task.kind === "move" && hold?.session === session && this.same(hold.role, role))
        this.endHostOpenings(session, role, "grantOther");
    }
    if (task.kind === "move" || task.step.at !== "claim" || this.st.pass !== undefined) return;
    if (!this.acting(task)) return;
    const refused = this.rec(session).refusedRole;
    if (
      answer.kind === "claimed" ||
      (claim.soft &&
        answer.kind !== "unanswered" &&
        refused !== undefined &&
        this.same(refused, task.step.desired))
    )
      this.markSettled(session);
    this.setPass(task);
    this.settleTopics(decided ? this.decision(task.step.desired) : undefined);
  }

  private moveHold(claim: Claim, recordClaim: boolean, automatic: boolean): void {
    const previous = this.st.hold;
    const role = recordClaim && previous !== undefined && this.same(previous.role, claim.role)
      ? previous.role : claim.role;
    const displaced = this.rules.claimKeepsDisplacedHold && previous !== undefined &&
      !this.same(previous.role, claim.role) &&
      (claim.previousRole === undefined || !this.same(previous.role, claim.previousRole) ||
        previous.session !== claim.previousSession);
    const movedOff =
      claim.previousRole !== undefined && !this.same(claim.previousRole, claim.role)
        ? claim.previousRole
        : undefined;
    const ended = this.st.hold?.session ?? "";
    const closing =
      movedOff !== undefined || displaced
        ? this.endRole(displaced, this.rules.moveLandsBeforeClosing)
        : NONE;
    this.landHold(role, claim.session, "confirmed", automatic);
    if (closing.length > 0) this.closeSubjects(ended, closing);
    if (recordClaim) {
      const launch = this.st.config.launch;
      this.patch(claim.session, {
        transcript: role,
        writer: "own",
        underLaunch:
          launch !== undefined &&
          claim.session === launch.session &&
          !this.same(claim.role, launch.role),
        blank: false,
      });
      this.emit({ kind: "recordRole", session: claim.session, role });
    }
    if (movedOff !== undefined && claim.previousSession !== undefined)
      this.handBack(movedOff, claim.previousSession);
  }

  private roleSet(role: string, replaces: string | undefined, soft = false): void {
    if (this.rules.roleSetRequiresInbound && this.st.config.inbound === false) return;
    if (this.st.move !== undefined || this.st.local === "") return;
    if (launchRefuses(this.st, this.st.local, role, this.rules)) return;
    const pass = this.st.pass;
    if (
      pass !== undefined &&
      (pass.step.at === "claim" ||
        pass.step.at === "reassertRead" ||
        pass.step.at === "reassertClaim")
    )
      return;
    const hold = this.st.hold;
    const claim: Claim = {
      role,
      session: this.st.local,
      soft,
      previousRole: hold?.role,
      previousSession: hold?.session,
    };
    this.set({ move: { kind: "move", claim, visit: this.st.visit, live: true } });
    this.advanceRoleDecision(claim.session);
    this.emit({
      kind: "claim",
      session: claim.session,
      role,
      soft,
      automatic: false,
      previousSession: replaces,
    });
  }

  private subscribe(topic: string, credited: string): void {
    const session = this.st.local;
    if (session === "") return;
    const subjects = expandTopic(topic);
    this.markAdmitted(credited, subjects);
    if (credited !== session)
      this.set({
        hostCredits: {
          ...this.st.hostCredits,
          [credited]: union(this.st.hostCredits[credited] ?? NONE, subjects),
        },
      });
    if (this.laneBusy()) return;
    const scope = liveExclusion(this.st, credited);
    if (scope !== undefined && meet(scope.subjects, subjects).length > 0)
      this.set({ exclusion: { ...scope, subjects: minus(scope.subjects, subjects) } });
    this.sendRegistration("tool", subjects);
  }

  private unsubscribed(subjects: Subjects): void {
    const session = this.st.local;
    if (session === "" || session !== this.st.host) return;
    const registry = subjects.filter((subject) => !this.env.children.includes(subject));
    if (registry.length > 0) this.queueRemoval(session, registry, "tool");
  }

  private replayedRemoval(subject: string): void {
    const session = this.st.local;
    if (session === "" || session !== this.st.host) return;
    const subjects = [subject];
    this.refuseOpeningSubjects(session, subjects);
    const proof = this.rec(session).proof;
    if (proof !== undefined)
      this.patch(session, { proof: { ...proof, subjects: minus(proof.subjects, subjects) } });
    this.queueRemoval(session, subjects, "replayed");
  }

  private queueRemoval(session: string, subjects: Subjects, kind: Removal["kind"]): void {
    const removal: Removal = { session, subjects, kind };
    this.set({ removals: [...this.st.removals, removal] });
    this.emit({ kind: "remove", removal });
  }

  private capture(): void {
    if (!this.st.registrationOwed || this.laneBusy() || this.st.local === "") return;
    this.sendRegistration("state");
  }

  private rebind(startPass: boolean): void {
    const host = this.st.host;
    if (host === "" || host !== this.st.local) return;
    this.patch(host, { refusedRole: undefined });
    const hold = this.st.hold;
    if (hold !== undefined && !this.continuesAt(host)) this.endRole(true);
    if (startPass && this.st.config.inbound !== false) this.startPass(false);
  }

  private removalSend(removal: Removal): void {
    const { session, subjects, kind } = removal;
    if (
      (kind === "tool" && session !== this.st.local) ||
      (kind === "replayed" && !this.sessionOpen(session)) ||
      (kind === "released" && (session !== this.st.local || !this.sessionOpen(session)))
    ) {
      this.dropRemoval((each) => equal(each, removal));
      return;
    }
    const removed =
      kind === "cleanup" || kind === "released"
        ? this.removable(session, subjects, this.surviving(session), "listener").filter(
            (subject) =>
              kind === "cleanup" ||
              !(session === this.st.local && this.st.followed.includes(subject))
          )
        : this.rules.toolRemovalRechecksAtSend
          ? subjects.filter(
              (subject) =>
                !(
                  session === this.st.local &&
                  (this.st.followed.includes(subject) || this.env.children.includes(subject))
                )
            )
          : subjects;
    if (removed.length === 0) {
      this.dropRemoval((each) => equal(each, removal));
      return;
    }
    const exact = this.rules.removalRequestsExact || kind !== "tool";
    this.emit({
      kind: "unregister",
      session,
      subjects: removed,
      request: this.request(session, removed, exact),
      removal: kind,
      mapped: kind === "released" || this.st.shortRegistry?.session === session,
    });
  }

  private unregisterAnswer(
    target: Actor | Unregister,
    ok: boolean,
    current: boolean,
    superseded = false
  ): void {
    if (typeof target !== "string") {
      const { session, subjects, removal } = target;
      this.dropRemoval(
        (each) =>
          each.session === session &&
          each.kind === removal &&
          subjects.every((subject) => each.subjects.includes(subject))
      );
      if (superseded) return;
      if (!ok) {
        if (removal === "released") return;
        if (removal !== "cleanup" && this.rules.everyFailedCleanupRetried)
          this.queueRemoval(session, subjects, removal);
        else this.cleanupStaysOwed(session, subjects, NONE, false);
        return;
      }
      if (removal !== "cleanup") {
        if (session === this.st.local) this.set({ registrationOwed: true });
        return;
      }
      const rights = liveFollowRights(this.st, session, this.rules);
      if (
        subjects.some(
          (subject) =>
            rights.includes(subject) ||
            (session === this.st.local &&
              (this.st.followed.includes(subject) || this.env.children.includes(subject)))
        )
      )
        this.set({ registrationOwed: true });
      return;
    }
    const task = this.passFor(target);
    let failed = NONE;
    if (
      task !== undefined &&
      (task.step.at === "recoveryCleanup" || task.step.at === "settleCleanup")
    ) {
      if (!ok && !superseded)
        failed = this.rules.childExemptionAtAnswer
          ? task.step.removed
          : this.exemptChildHeld(task.session, task.step.removed);
      if (!this.acting(task))
        this.stoppedCleanupAnswered(task.session, task.step, ok || superseded, failed);
    }
    const pass = this.continuePass(target);
    if (pass === undefined) return;
    const session = pass.session;
    if (pass.step.at === "recoveryCleanup") {
      const { reads, subjects, surviving } = pass.step;
      if (!ok && !superseded && this.cleanupStaysOwed(session, failed, surviving, true)) {
        this.recoveryFailed();
        return;
      }
      if (this.stale(current)) {
        this.startRecovery(true);
        return;
      }
      this.patch(session, { debt: minus(this.rec(session).debt, subjects) });
      this.afterRecoveryCleanup(reads);
      return;
    }
    if (pass.step.at === "settleCleanup") {
      const { subjects, removed } = pass.step;
      if (!ok && !superseded) this.cleanupStaysOwed(session, removed, NONE, false);
      if (ok || superseded || !this.rules.settlementCleanupOwedFromSend)
        this.patch(session, { debt: minus(this.rec(session).debt, subjects) });
      if (
        removed.some(
          (subject) => this.st.followed.includes(subject) || this.env.children.includes(subject)
        )
      )
        this.set({ registrationOwed: true });
      this.endSettlement();
    }
  }

  private dropRemoval(matches: (removal: Removal) => boolean): void {
    const at = this.st.removals.findIndex(matches);
    if (at >= 0) this.set({ removals: this.st.removals.filter((_, index) => index !== at) });
  }

  private releaseAnswer(instance: string, ok: boolean, superseded = false): void {
    const obligations = this.st.obligations;
    if (obligations.pending.includes(instance)) {
      const pending = minus(obligations.pending, [instance]);
      const abandoned =
        ok || superseded ? obligations.abandoned : union(obligations.abandoned, [instance]);
      const key = keyOf(instance);
      const kept = [...pending, ...abandoned].some((held) => keyOf(held) === key);
      this.set({
        obligations: {
          ...obligations,
          pending,
          abandoned,
          superseded: superseded
            ? union(obligations.superseded, [instance])
            : obligations.superseded,
          seen: obligations.seen,
          named: kept ? obligations.named : without(obligations.named, [key]),
        },
      });
    }
    const pass = this.st.pass;
    if (pass?.step.at === "settleRelease" && pass.step.instance === instance) {
      const { registered, desired, unknown, seen } = pass.step;
      this.settleReleases(registered, desired, unknown, seen);
    }
  }

  private shutdown(): void {
    for (const task of [this.st.pass, this.st.move, this.st.abandoned])
      if (task !== undefined) this.leaveInFlight(task);
    this.set({ stopping: true, pass: undefined, move: undefined, abandoned: undefined });
    if (this.st.lateClaims.length === 0) this.endStop();
  }

  private endStop(): void {
    const hold = this.st.hold;
    const keys = union(
      hold === undefined ? NONE : [holdKey(this.st, hold.role, hold.session)],
      this.st.obligations.pending.map(keyOf),
      this.st.obligations.abandoned.map(keyOf),
      this.st.obligations.superseded.map(keyOf)
    );
    const named = this.st.obligations.named;
    const roles: Record<string, string> = {};
    for (const instance of [...this.st.obligations.pending, ...this.st.obligations.abandoned, ...this.st.obligations.superseded]) {
      const role = this.st.obligations.roles?.[instance];
      if (role !== undefined) roles[keyOf(instance)] = role;
    }
    if (hold !== undefined && hold.role !== this.canon(hold.role))
      roles[holdKey(this.st, hold.role, hold.session)] = hold.role;
    this.emit({
      kind: "handBackAll", keys,
      ...(Object.keys(roles).length === 0 ? {} : { roles }),
      named: without(named, Object.keys(named).filter((key) => !keys.includes(key))),
    });
    this.set({ stopped: true, stopping: false, lateClaims: [] });
  }

  private restart(): void {
    const fresh = initialState(this.st.config, this.st.host);
    const sessions: Record<string, SessionRecord> = {};
    for (const session of Object.keys(this.st.sessions)) {
      const record = this.rec(session);
      const evidence = this.rules.restartKeepsEvidence
        ? { proof: record.proof, masks: record.masks, contradicted: record.contradicted }
        : {};
      sessions[session] = {
        ...EMPTY_SESSION,
        transcript: record.transcript,
        writer:
          this.st.config.recordsCarryWriter === true && record.transcript !== undefined
            ? "other"
            : record.writer,
        underLaunch: record.underLaunch,
        blank: record.blank,
        unfenced: true,
        rowUnread: true,
        ...evidence,
      };
    }
    this.st = {
      ...fresh,
      sessions,
      visit: this.st.visit + 1,
      serial: this.st.serial,
      roleDecisions: this.st.roleDecisions,
      rolesReadOwed: true,
      restarted: true,
    };
  }
}
