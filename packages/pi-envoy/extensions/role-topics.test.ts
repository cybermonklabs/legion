// The topics a deployment names for a role (`ENVOY_ROLE_TOPICS`), end to end: a real natsd and
// listener built from this checkout, the listener's own Slack webhook taking a signed event, and
// real Oh My Pi extension processes (`scripts/role-takeover/omp-client.ts`), one client instance
// each, as `scripts/smoke-role-takeover.sh` drives them. The post is the shape a Cloud Monitoring
// incident takes in a private alert channel: a bot's message, no mention of the app, which Envoy
// publishes on `notifications.slack.<team>.<channel>.message`. Every id in it is invented.
//
// The rows run only with LEGION_E2E_ENVOY_STACK=1, which the env of the Bazel target
// //packages/pi-envoy:bun_test_role_topics sets, in the test-arm64 leg: they start the natsd and
// listener of //packages/envoy:envoy_stack_binaries, which that target names in
// LEGION_ENVOY_STACK_BIN by its runfiles path, or build them with Go where that variable is unset.
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { createHmac, randomUUID } from "node:crypto";
import { mkdirSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import { FOLLOW_CLOCK_ALLOWANCE_MS } from "@legion/envoy-client/consumer-delivery";
import {
  type EnvoyStack,
  envoyStackEnabled,
  startEnvoyStack,
  useEnvoyStackDirectory,
} from "@legion/envoy-client/test/envoy-stack";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { settled, span, until } from "@legion/test-fixtures/wait";
import { z } from "zod";

const stackDirectory = useEnvoyStackDirectory();
const work = temporaryDirectory("role-topics");

const PACKAGE = path.resolve(import.meta.dir, "..");
const DRIVERS = path.join(PACKAGE, "scripts", "role-takeover");
const SIGNING_SECRET = fixtureSecret("slack");
const TEAM = "T0ACME0001";
const ALERTS_CHANNEL = "C0ALERTS01";
const ALERTS_TOPIC = `notifications.slack.*.${ALERTS_CHANNEL}.message`;
const OWNER_ROLE = "ops-owner";
const CONTROLLER_ROLE = "legion-acme-controller";
const UNRELATED_ROLE = "legion-acme-1-architect";
// What every pod of the deployment carries, the bystander's included: the variable names topics
// for two roles, and only the session holding one of them follows them.
const ROLE_TOPICS = JSON.stringify({
  [OWNER_ROLE]: [ALERTS_TOPIC],
  [CONTROLLER_ROLE]: [ALERTS_TOPIC],
});
// How long a registration keeps a claim renewed: a relaunched process under the same session id
// is granted the role once the killed one's claim lapses, so seconds rather than the deployment's
// five minutes. It is also the budget of the steps a row takes while a claim must still stand, and
// on a loaded machine those passed 5 s: the last row read the relaunched process's claim where it
// needed the killed one's.
const LIVE_WINDOW = "15s";
const RUN = randomUUID().replaceAll("-", "").slice(0, 12);

/** One line a client answered on its stdout: what every answer carries, and the rest kept. */
const AnswerSchema = z.looseObject({
  id: z.string().optional(),
  ok: z.boolean().optional(),
  error: z.string().optional(),
  ready: z.boolean().optional(),
});
type Answer = z.infer<typeof AnswerSchema>;

/** The `entries` answer: the session's branch, of which the rows read the role claim records. */
const EntriesSchema = z.object({
  entries: z.array(
    z.looseObject({
      customType: z.string().optional(),
      data: z
        .looseObject({
          role: z.string().nullable().optional(),
          client_instance_id: z.string().optional(),
        })
        .optional(),
    })
  ),
});

/** The listener's interest registry row for a session (`GET /v1/registry/<id>`). */
const RegistrySchema = z.object({ topics: z.array(z.string()) });

/** The listener's role lookup (`GET /v1/roles/<role>`): the holding session and process. */
const RoleSchema = z.object({
  holder: z.string(),
  client_instance_id: z.string().optional(),
});

/** What a tool answer carries of the fact this file reads: `envoy_role_set`'s `details.following`,
 *  the topics the session follows for the role it took. */
const ToolResultSchema = z.looseObject({
  details: z.looseObject({ following: z.array(z.string()).default([]) }),
});
/**
 * Starts `omp-client.ts` with an environment of the row's alone, as `clients.sh`'s `start_omp`
 * starts one: the stack's listener and natsd (`config`), no Dispatch, the heartbeat left to the row
 * to tick. Its stderr goes to `log`, read when it fails: a pipe nobody drained would stop the
 * client once its buffer filled.
 */
function spawnOmpClient(
  home: string,
  config: string,
  log: string,
  env: Readonly<Record<string, string>>
) {
  return Bun.spawn(
    [
      process.execPath,
      "--preload",
      path.join(DRIVERS, "host-stub.ts"),
      path.join(DRIVERS, "omp-client.ts"),
    ],
    {
      cwd: PACKAGE,
      env: {
        PATH: process.env.PATH ?? "",
        HOME: home,
        TMPDIR: process.env.TMPDIR ?? "/tmp",
        ENVOY_CONFIG_FILE: config,
        ENVOY_HEARTBEAT_MS: "600000",
        ENVOY_PASS_DEADLINE_MS: "30000",
        ROLE_TAKEOVER_CWD: path.join(home, "cwd"),
        ...env,
      },
      stdin: "pipe",
      stdout: "pipe",
      stderr: Bun.file(log),
    }
  );
}

/** One Oh My Pi Envoy extension instance in a process of its own (`omp-client.ts`). */
class OmpClient {
  private readonly pending = new Map<string, (answer: Answer) => void>();
  private next = 0;

  private constructor(
    readonly label: string,
    private readonly child: ReturnType<typeof spawnOmpClient>
  ) {}

  static async start(
    stack: EnvoyStack,
    label: string,
    env: Readonly<Record<string, string>>
  ): Promise<OmpClient> {
    const home = path.join(work, `${label}-home`);
    mkdirSync(path.join(home, "cwd"), { recursive: true });
    const config = path.join(home, "envoy.json");
    writeFileSync(
      config,
      JSON.stringify({
        envoy: { url: stack.envoyUrl, natsUrls: [stack.natsUrl] },
        dispatch: { enabled: false },
      })
    );
    const log = path.join(work, `${label}.err`);
    const child = spawnOmpClient(home, config, log, env);
    const ready = Promise.withResolvers<void>();
    const client = new OmpClient(label, child);
    void client.read(ready.resolve);
    const exited = await settled(
      `the ${label} client to say it is up`,
      Promise.race([ready.promise.then(() => undefined), child.exited])
    );
    if (exited !== undefined) {
      throw new Error(
        `the ${label} client exited ${exited} before it was up: ${await Bun.file(log).text()}`
      );
    }
    return client;
  }

  private async read(markReady: () => void): Promise<void> {
    const decoder = new TextDecoder();
    let buffered = "";
    for await (const chunk of this.child.stdout) {
      buffered += decoder.decode(chunk, { stream: true });
      let end = buffered.indexOf("\n");
      while (end >= 0) {
        const line = buffered.slice(0, end).trim();
        buffered = buffered.slice(end + 1);
        end = buffered.indexOf("\n");
        if (line === "") continue;
        const answer = AnswerSchema.parse(JSON.parse(line));
        if (answer.ready === true) markReady();
        const settle = answer.id === undefined ? undefined : this.pending.get(answer.id);
        if (settle !== undefined && answer.id !== undefined) {
          this.pending.delete(answer.id);
          settle(answer);
        }
      }
    }
  }

  /** Sends one command and answers the client's reply, failing on a reply that says it failed. */
  async send(command: Record<string, unknown>): Promise<Answer> {
    this.next += 1;
    const id = String(this.next);
    const answered = Promise.withResolvers<Answer>();
    this.pending.set(id, answered.resolve);
    this.child.stdin.write(`${JSON.stringify({ id, ...command })}\n`);
    this.child.stdin.flush();
    const answer = await settled(`the ${this.label} client's answer`, answered.promise);
    if (answer.ok !== true) {
      throw new Error(
        `the ${this.label} client refused ${JSON.stringify(command)}: ${answer.error}`
      );
    }
    return answer;
  }

  /** Whether a card the extension showed holds `marker`. */
  async shown(marker: string): Promise<boolean> {
    const answer = await this.send({ op: "deliveries" });
    return JSON.stringify(answer.deliveries ?? []).includes(marker);
  }

  /** The client instance id of the newest role claim this process recorded for `role`. */
  async claimRecordedFor(role: string): Promise<string | undefined> {
    const { entries } = EntriesSchema.parse(await this.send({ op: "entries" }));
    return entries.findLast(
      (entry) => entry.customType === "envoy-role-claim" && entry.data?.role === role
    )?.data?.client_instance_id;
  }

  /** The session's branch as the extension wrote it, its follow stamps among it: what a resumed
   *  transcript holds in full. */
  async branch(): Promise<readonly unknown[]> {
    return EntriesSchema.parse(await this.send({ op: "entries" })).entries;
  }

  /** The host going away for good: its input ends, and the extension's shutdown runs. A shutdown
   *  that hangs fails the row, naming the client; `afterAll` kills what is left. */
  async close(): Promise<void> {
    this.child.stdin.end();
    await settled(`the ${this.label} client to exit`, this.child.exited);
  }

  /** Kills the process if it still runs, for `afterAll`. */
  forget(): void {
    this.child.kill("SIGKILL");
  }

  /** The pod evicted: the process dies at once, deregistering nothing and handing nothing back. */
  async kill(): Promise<void> {
    this.child.kill("SIGKILL");
    await this.child.exited;
  }
}

/** Waits until `holds` answers true, failing with `what` at the row's deadline. The facts these
 *  rows wait for are a real listener's and real processes', which no fake clock reaches, so the
 *  probe asks the real one; `between` runs before each ask again, for a row that must tick a
 *  heartbeat. */
async function waitFor(
  what: string,
  holds: () => Promise<boolean>,
  between: () => Promise<void> = async () => {}
): Promise<void> {
  let first = true;
  await until(what, async () => {
    if (first) first = false;
    else await between();
    return holds();
  });
}

/** The topics the listener's interest registry holds for `session`: none for the 404 of a session
 *  with no row, and any other answer that is not OK throws, so a check that reads an absence
 *  never passes on an error. */
async function registeredTopics(stack: EnvoyStack, session: string): Promise<readonly string[]> {
  const response = await fetch(`${stack.envoyUrl}/v1/registry/${session}`);
  if (response.status === 404) return [];
  if (!response.ok) {
    throw new Error(`GET /v1/registry/${session}: ${response.status} ${await response.text()}`);
  }
  return RegistrySchema.parse(await response.json()).topics;
}

/** The session and client instance the listener's claim of `role` names: none for the 404 of a
 *  role no live claim holds, and any other answer that is not OK throws. */
async function roleHolder(
  stack: EnvoyStack,
  role: string
): Promise<z.infer<typeof RoleSchema> | undefined> {
  const response = await fetch(`${stack.envoyUrl}/v1/roles/${role}`);
  if (response.status === 404) return undefined;
  if (!response.ok) {
    throw new Error(`GET /v1/roles/${role}: ${response.status} ${await response.text()}`);
  }
  return RoleSchema.parse(await response.json());
}

/**
 * Posts `text` to the listener's Slack webhook as Slack posts an incident a monitoring app wrote
 * in a private channel: an `event_callback` holding a `message` with subtype `bot_message`,
 * `channel_type` `group` and a `bot_id`, mentioning nobody, signed as Slack signs it.
 */
async function postAlert(stack: EnvoyStack, text: string): Promise<void> {
  const now = Date.now() / 1000;
  const body = JSON.stringify({
    token: "unused",
    team_id: TEAM,
    api_app_id: "A0LEGION01",
    type: "event_callback",
    event_id: `Ev${randomUUID().replaceAll("-", "").slice(0, 10).toUpperCase()}`,
    event_time: Math.floor(now),
    event: {
      type: "message",
      subtype: "bot_message",
      channel: ALERTS_CHANNEL,
      channel_type: "group",
      bot_id: "B0MONITOR1",
      username: "Google Cloud Monitoring",
      text,
      ts: now.toFixed(6),
      event_ts: now.toFixed(6),
    },
  });
  const timestamp = String(Math.floor(now));
  const signature = `v0=${createHmac("sha256", SIGNING_SECRET).update(`v0:${timestamp}:${body}`).digest("hex")}`;
  const response = await fetch(`${stack.envoyUrl}/webhook/slack`, {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      "X-Slack-Request-Timestamp": timestamp,
      "X-Slack-Signature": signature,
    },
    body,
  });
  expect(response.status).toBe(200);
}

describe.skipIf(!envoyStackEnabled)("a role's topics across a relaunch", () => {
  let stack: EnvoyStack | undefined;
  const clients: OmpClient[] = [];
  let bystander: OmpClient | undefined;
  const BYSTANDER = `ses_rt_bystander_${RUN}`;
  // Every alert the rows post: the bystander's control reads that it was shown none of them.
  const posted: string[] = [];

  const requireStack = (): EnvoyStack => {
    if (stack === undefined) throw new Error("the Envoy stack did not start");
    return stack;
  };
  const start = async (label: string, env: Readonly<Record<string, string>>) => {
    const client = await OmpClient.start(requireStack(), label, env);
    clients.push(client);
    return client;
  };
  const post = async (label: string): Promise<string> => {
    const marker = `incident ${label} ${RUN}: refusals over the threshold for 5 minutes`;
    posted.push(marker);
    await postAlert(requireStack(), marker);
    return marker;
  };

  beforeAll(async () => {
    useRowGuard(180_000);
    stack = await startEnvoyStack({
      work: stackDirectory,
      listenerEnv: {
        ENVOY_WEBHOOKS: "slack",
        ENVOY_SLACK_SIGNING_SECRET: SIGNING_SECRET,
        ENVOY_SESSION_LIVE_WINDOW: LIVE_WINDOW,
        ENVOY_ROLE_CLAIM_REAP_INTERVAL: "2s",
      },
    });
    // A session holding a role the variable names no topic for, in a pod carrying the same
    // variable as every other: the control.
    bystander = await start("bystander", {
      ENVOY_ROLE_TOPICS: ROLE_TOPICS,
      ENVOY_SESSION_ROLE: UNRELATED_ROLE,
      ENVOY_SESSION_ROLE_SESSION: BYSTANDER,
    });
    await bystander.send({ op: "start", session: BYSTANDER });
  }, 180_000);

  afterAll(async () => {
    for (const client of clients) client.forget();
    await stack?.stop();
  }, 120_000);

  // A session shown none of the alerts the rows posted. An absence proves nothing by itself: a
  // message sent to the witness after the last post, once shown, says its consumer delivered
  // everything the stream stored before that message, in order, so an alert it followed would
  // have been shown first.
  const shownNoAlert = async (
    witness: OmpClient,
    witnessSession: string,
    sender: OmpClient
  ): Promise<void> => {
    const sentinel = `sentinel ${RUN} ${witnessSession} ${posted.length}`;
    await sender.send({
      op: "tool",
      name: "envoy_send",
      args: { session_id: witnessSession, message: sentinel },
    });
    await waitFor(`${witnessSession}'s sentinel`, () => witness.shown(sentinel));
    const shown: string[] = [];
    for (const marker of posted) if (await witness.shown(marker)) shown.push(marker);
    expect(shown).toEqual([]);
    expect(await registeredTopics(requireStack(), witnessSession)).not.toContain(ALERTS_TOPIC);
  };

  // The control, after each row's last post: the bystander holds a role the variable names no
  // topic for, so it follows nothing of the alert channel and was shown no alert.
  const bystanderShownNoAlert = async (sender: OmpClient): Promise<void> => {
    if (bystander === undefined) throw new Error("the bystander did not start");
    await shownNoAlert(bystander, BYSTANDER, sender);
  };

  test("a session pod's role keeps its topic when the pod is killed and its session relaunched", async () => {
    useRowGuard(240_000);
    const live = requireStack();
    const owner = `ses_rt_owner_${RUN}`;
    const launch = {
      ENVOY_ROLE_TOPICS: ROLE_TOPICS,
      ENVOY_SESSION_ROLE: OWNER_ROLE,
      ENVOY_SESSION_ROLE_SESSION: owner,
    };
    const first = await start("owner-1", launch);
    await first.send({ op: "start", session: owner });
    await waitFor("the owner's registration of the alert topic", async () =>
      (await registeredTopics(live, owner)).includes(ALERTS_TOPIC)
    );
    const beforeKill = await post("before-kill");
    await waitFor("the first process to show the alert posted before the kill", () =>
      first.shown(beforeKill)
    );

    // A session pod keeps its conversation in the session store, so its relaunched process
    // continues this transcript: the alert topic's follow stamp and the killed process's claim
    // record are in it.
    const transcript = await first.branch();
    const killedClaim = await first.claimRecordedFor(OWNER_ROLE);
    await first.kill();
    const whileDown = await post("while-down");
    // The pod is down for longer than the follow clock's allowance, as an evicted pod is: a
    // process that stamped the topic only at its first registration would answer done a post the
    // stream stored this much earlier, so the post reaches the session only through the stamp the
    // transcript restored.
    await span(
      FOLLOW_CLOCK_ALLOWANCE_MS + 1_000,
      "the pod down for longer than the follow clock's allowance"
    );

    const second = await start("owner-2", launch);
    await second.send({ op: "start", session: owner, branch: transcript });
    // The killed process's claim stands until the live window lapses; each pass the row ticks
    // claims the role again, and the claim this process records, not the killed process's that
    // the transcript holds, is the one the listener names.
    await waitFor(
      "the relaunched process to hold the owner role",
      async () => {
        const recorded = await second.claimRecordedFor(OWNER_ROLE);
        const held = await roleHolder(live, OWNER_ROLE);
        return (
          recorded !== undefined &&
          recorded !== killedClaim &&
          held?.holder === owner &&
          held.client_instance_id === recorded
        );
      },
      async () => {
        await second.send({ op: "heartbeat" });
      }
    );
    await waitFor("the relaunched process to show the alert posted while the pod was down", () =>
      second.shown(whileDown)
    );
    const afterRelaunch = await post("after-relaunch");
    await waitFor("the relaunched process to show the alert posted after it took the role", () =>
      second.shown(afterRelaunch)
    );
    expect(await registeredTopics(live, owner)).toContain(ALERTS_TOPIC);

    await bystanderShownNoAlert(second);
  }, 240_000);

  test("a claim on a new session after a relaunch follows the role's topic again", async () => {
    useRowGuard(240_000);
    const live = requireStack();
    const before = `ses_rt_controller_a_${RUN}`;
    const after = `ses_rt_controller_b_${RUN}`;
    const env = { ENVOY_ROLE_TOPICS: ROLE_TOPICS };

    const first = await start("controller-1", env);
    await first.send({ op: "start", session: before });
    const claimed = await first.send({
      op: "tool",
      name: "envoy_role_set",
      args: { role: CONTROLLER_ROLE },
    });
    // The fact as data: the sentence beside it is the tool's wording, which a reword may change.
    expect(ToolResultSchema.parse(claimed.result).details.following).toEqual([ALERTS_TOPIC]);
    // Registered by the claim itself, not left to the next heartbeat, which this row never ticks.
    expect(await registeredTopics(live, before)).toContain(ALERTS_TOPIC);
    const firstAlert = await post("controller-first");
    await waitFor("the first controller session to show its alert", () => first.shown(firstAlert));

    // The relaunch: the process ends, and a new process starts a new session that takes the role.
    await first.close();
    const second = await start("controller-2", env);
    await second.send({ op: "start", session: after });
    expect(await registeredTopics(live, after)).not.toContain(ALERTS_TOPIC);
    await second.send({ op: "tool", name: "envoy_role_set", args: { role: CONTROLLER_ROLE } });
    expect(await registeredTopics(live, after)).toContain(ALERTS_TOPIC);
    const secondAlert = await post("controller-second");
    await waitFor("the new controller session to show its alert", () => second.shown(secondAlert));

    await bystanderShownNoAlert(second);
  }, 240_000);

  test("a session that resumes while another session holds its role is shown none of the role's backlog", async () => {
    useRowGuard(240_000);
    const live = requireStack();
    const holder = `ses_rt_left_${RUN}`;
    const taker = `ses_rt_taker_${RUN}`;
    const env = { ENVOY_ROLE_TOPICS: ROLE_TOPICS };

    // A session takes the role, follows its topic, and its process is killed: nothing closes the
    // topic, so the listener's row for that session still holds it, and the transcript holds its
    // follow stamp and the claim record.
    const held = await start("left-1", env);
    await held.send({ op: "start", session: holder });
    await held.send({ op: "tool", name: "envoy_role_set", args: { role: CONTROLLER_ROLE } });
    expect(await registeredTopics(live, holder)).toContain(ALERTS_TOPIC);
    const transcript = await held.branch();
    await held.kill();

    // Another session takes the role, so the resumed one cannot have it back. It must stay live
    // until the row ends: a soft claim supersedes a holder past the live window
    // (packages/envoy/cmd/listener/api.go, decideSoftClaim), so a taker the row left at its one
    // registration lost the role to the resume whenever the steps below took longer than
    // LIVE_WINDOW, as they did in a starved pod. Its heartbeat ticks each second meanwhile.
    const other = await start("left-taker", env);
    let keepLiveError: unknown;
    const keepLive = setInterval(() => {
      other.send({ op: "heartbeat" }).catch((error: unknown) => {
        keepLiveError ??= error;
      });
    }, 1_000);
    try {
      await other.send({ op: "start", session: taker });
      await waitFor(
        "the other session to hold the controller role",
        async () => (await roleHolder(live, CONTROLLER_ROLE))?.holder === taker,
        async () => {
          await other.send({ op: "tool", name: "envoy_role_set", args: { role: CONTROLLER_ROLE } });
        }
      );
      // The role's backlog, stored after the killed process's stamp and before the resume: its
      // holder's to read.
      const backlog = await post("left-backlog");
      await waitFor("the role's holder to show the backlog", () => other.shown(backlog));

      // The killed session's id resumes from its whole transcript. This row checks the end state:
      // its row loses the role's topic, the taker still holds the role, and it was shown none of
      // the alerts. That the resume opens nothing where another session holds the role is checked
      // by `envoy.test.ts`'s "a resumed session opens a recorded role's topics before its first
      // registration only where no other session holds the role", which reads the first
      // registration's topics; this row passed with that check removed, because the refused claim
      // closed the topics before the consumer reached the backlog.
      const resumed = await start("left-2", env);
      await resumed.send({ op: "start", session: holder, branch: transcript });
      await waitFor(
        "the resumed session's row to lose the role's topic",
        async () => !(await registeredTopics(live, holder)).includes(ALERTS_TOPIC),
        async () => {
          await resumed.send({ op: "heartbeat" });
        }
      );
      expect((await roleHolder(live, CONTROLLER_ROLE))?.holder).toBe(taker);

      // It was shown neither the backlog nor a post after it resumed; the role's holder is shown
      // both.
      const afterResume = await post("after-resume");
      await waitFor("the role's holder to show the alert", () => other.shown(afterResume));
      await shownNoAlert(resumed, holder, other);

      await bystanderShownNoAlert(other);
    } finally {
      clearInterval(keepLive);
    }
    if (keepLiveError !== undefined) throw keepLiveError;
  }, 240_000);

  test("a session resumed from its transcript is shown what the stream kept while it was down", async () => {
    useRowGuard(240_000);
    const live = requireStack();
    const owner = `ses_rt_transcript_${RUN}`;
    const launch = {
      ENVOY_ROLE_TOPICS: ROLE_TOPICS,
      ENVOY_SESSION_ROLE: OWNER_ROLE,
      ENVOY_SESSION_ROLE_SESSION: owner,
    };
    const first = await start("transcript-1", launch);
    await first.send({ op: "start", session: owner });
    await waitFor("the owner's registration of the alert topic", async () =>
      (await registeredTopics(live, owner)).includes(ALERTS_TOPIC)
    );
    const beforeKill = await post("transcript-before-kill");
    await waitFor("the first process to show the alert posted before the kill", () =>
      first.shown(beforeKill)
    );
    // The transcript a resumed process restores in full, the alert topic's follow stamp in it.
    const transcript = await first.branch();
    await first.kill();

    const whileDown = await post("transcript-while-down");
    // The pod is down for longer than the follow clock's allowance, as an evicted pod is: a
    // follow the resumed process stamped only at its claim would answer done a post the stream
    // stored this much earlier, so the post below reaches the session only through the stamp the
    // transcript restored.
    await span(
      FOLLOW_CLOCK_ALLOWANCE_MS + 1_000,
      "the pod down for longer than the follow clock's allowance"
    );

    const second = await start("transcript-2", launch);
    await second.send({ op: "start", session: owner, branch: transcript });
    await waitFor(
      "the resumed process to show the alert posted while the pod was down",
      () => second.shown(whileDown),
      async () => {
        await second.send({ op: "heartbeat" });
      }
    );
    expect(await registeredTopics(live, owner)).toContain(ALERTS_TOPIC);

    await bystanderShownNoAlert(second);
  }, 240_000);

  test("a post sent after the relaunch, while the killed process's claim still stands, reaches the session once its claim lands", async () => {
    useRowGuard(240_000);
    const live = requireStack();
    const owner = `ses_rt_standing_${RUN}`;
    const env = { ENVOY_ROLE_TOPICS: ROLE_TOPICS };

    // The role comes from the model's `envoy_role_set`, so the resumed process claims it softly
    // from the transcript's record, and the listener refuses it naming this same session id for
    // as long as the killed process's claim stands (the live window).
    const first = await start("standing-1", env);
    await first.send({ op: "start", session: owner });
    await first.send({ op: "tool", name: "envoy_role_set", args: { role: CONTROLLER_ROLE } });
    expect(await registeredTopics(live, owner)).toContain(ALERTS_TOPIC);
    const transcript = await first.branch();
    const killedClaim = await first.claimRecordedFor(CONTROLLER_ROLE);
    // The relaunched process is started before the kill, and the killed one registers last
    // before it goes, so the steps the precondition below needs inside the live window are the
    // resume and the post alone.
    const second = await start("standing-2", env);
    await first.send({ op: "heartbeat" });
    await first.kill();

    await second.send({ op: "start", session: owner, branch: transcript });
    // Posted at once, while the killed process's claim still stands under this id: a resumed
    // process that closed the role's topics at that refusal would drop it.
    const meanwhile = await post("standing-meanwhile");
    // The precondition the post depends on: the listener still names the killed process's claim.
    const standing = await roleHolder(live, CONTROLLER_ROLE);
    expect(standing?.holder).toBe(owner);
    expect(standing?.client_instance_id).toBe(killedClaim);

    // The killed process's claim lapses, and a pass's claim lands for this process.
    await waitFor(
      "the resumed process to hold the controller role",
      async () => {
        const recorded = await second.claimRecordedFor(CONTROLLER_ROLE);
        const held = await roleHolder(live, CONTROLLER_ROLE);
        return (
          recorded !== undefined &&
          recorded !== killedClaim &&
          held?.holder === owner &&
          held.client_instance_id === recorded
        );
      },
      async () => {
        await second.send({ op: "heartbeat" });
      }
    );
    await waitFor("the resumed process to show the post sent while the claim stood", () =>
      second.shown(meanwhile)
    );

    await bystanderShownNoAlert(second);
  }, 240_000);
});
