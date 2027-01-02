import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { createHmac, randomUUID } from "node:crypto";
import { mkdirSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import { FOLLOW_CLOCK_ALLOWANCE_MS } from "@legion/envoy-client/host/follows";
import {
  type EnvoyStack,
  envoyStackEnabled,
  startEnvoyStack,
  useEnvoyStackDirectory,
} from "@legion/envoy-client/test/envoy-stack";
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
const ROLE_TOPICS = JSON.stringify({
  [OWNER_ROLE]: [ALERTS_TOPIC],
  [CONTROLLER_ROLE]: [ALERTS_TOPIC],
});
const LIVE_WINDOW = "5s";
const RUN = randomUUID().replaceAll("-", "").slice(0, 12);

const AnswerSchema = z.looseObject({
  id: z.string().optional(),
  ok: z.boolean().optional(),
  error: z.string().optional(),
  ready: z.boolean().optional(),
});
type Answer = z.infer<typeof AnswerSchema>;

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

const RegistrySchema = z.object({ topics: z.array(z.string()) });

const RoleSchema = z.object({
  holder: z.string(),
  client_instance_id: z.string().optional(),
});

const ToolResultSchema = z.looseObject({
  details: z.looseObject({ following: z.array(z.string()).default([]) }),
});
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
      Bun.resolveSync("@legion/pi-shared/test/host-stub", import.meta.dir),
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

  async shown(marker: string): Promise<boolean> {
    const answer = await this.send({ op: "deliveries" });
    return JSON.stringify(answer.deliveries ?? []).includes(marker);
  }

  async claimRecordedFor(role: string): Promise<string | undefined> {
    const { entries } = EntriesSchema.parse(await this.send({ op: "entries" }));
    return entries.findLast(
      (entry) => entry.customType === "envoy-role-claim" && entry.data?.role === role
    )?.data?.client_instance_id;
  }

  async branch(): Promise<readonly unknown[]> {
    return EntriesSchema.parse(await this.send({ op: "entries" })).entries;
  }

  async close(): Promise<void> {
    this.child.stdin.end();
    await settled(`the ${this.label} client to exit`, this.child.exited);
  }

  forget(): void {
    this.child.kill("SIGKILL");
  }

  async kill(): Promise<void> {
    this.child.kill("SIGKILL");
    await this.child.exited;
  }
}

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

async function registeredTopics(stack: EnvoyStack, session: string): Promise<readonly string[]> {
  const response = await fetch(`${stack.envoyUrl}/v1/registry/${session}`);
  if (response.status === 404) return ["(not registered)"];
  if (!response.ok) {
    throw new Error(`GET /v1/registry/${session}: ${response.status} ${await response.text()}`);
  }
  return RegistrySchema.parse(await response.json()).topics;
}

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
    stack = await startEnvoyStack({
      work: stackDirectory,
      privateProjectsSynced: true,
      listenerEnv: {
        ENVOY_WEBHOOKS: "slack",
        ENVOY_SLACK_SIGNING_SECRET: SIGNING_SECRET,
        ENVOY_SESSION_LIVE_WINDOW: LIVE_WINDOW,
        ENVOY_ROLE_CLAIM_REAP_INTERVAL: "2s",
      },
    });
    bystander = await start("bystander", {
      ENVOY_ROLE_TOPICS: ROLE_TOPICS,
      ENVOY_SESSION_ROLE: UNRELATED_ROLE,
      ENVOY_SESSION_ROLE_SESSION: BYSTANDER,
    });
    await bystander.send({ op: "start", session: BYSTANDER });
  });

  afterAll(async () => {
    for (const client of clients) client.forget();
    await stack?.stop();
  });

  const expectShownAlerts = async (
    witness: OmpClient,
    witnessSession: string,
    sender: OmpClient,
    owed: readonly string[]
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
    expect(shown).toEqual([...owed]);
  };

  const bystanderShownNoAlert = async (sender: OmpClient): Promise<void> => {
    if (bystander === undefined) throw new Error("the bystander did not start");
    await expectShownAlerts(bystander, BYSTANDER, sender, []);
    expect(await registeredTopics(requireStack(), BYSTANDER)).not.toContain(ALERTS_TOPIC);
  };

  // If this test fails because it is brittle, delete it.
  test("a session pod's role keeps its topic when the pod is killed and its session relaunched", async () => {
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

    const transcript = await first.branch();
    const killedClaim = await first.claimRecordedFor(OWNER_ROLE);
    await first.kill();
    const whileDown = await post("while-down");
    await span(
      FOLLOW_CLOCK_ALLOWANCE_MS + 1_000,
      "the pod down for longer than the follow clock's allowance"
    );

    const second = await start("owner-2", launch);
    await second.send({ op: "start", session: owner, branch: transcript });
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
  });

  test("a claim on a new session after a relaunch follows the role's topic again", async () => {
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
    expect(ToolResultSchema.parse(claimed.result).details.following).toEqual([ALERTS_TOPIC]);
    expect(await registeredTopics(live, before)).toContain(ALERTS_TOPIC);
    const firstAlert = await post("controller-first");
    await waitFor("the first controller session to show its alert", () => first.shown(firstAlert));

    await first.close();
    const second = await start("controller-2", env);
    await second.send({ op: "start", session: after });
    expect(await registeredTopics(live, after)).not.toContain(ALERTS_TOPIC);
    await second.send({ op: "tool", name: "envoy_role_set", args: { role: CONTROLLER_ROLE } });
    expect(await registeredTopics(live, after)).toContain(ALERTS_TOPIC);
    const secondAlert = await post("controller-second");
    await waitFor("the new controller session to show its alert", () => second.shown(secondAlert));

    await bystanderShownNoAlert(second);
  });

  test("a session that resumes while another session holds its role is shown the posts stored before it learnt so, and none after", async () => {
    const live = requireStack();
    const holder = `ses_rt_left_${RUN}`;
    const taker = `ses_rt_taker_${RUN}`;
    const env = { ENVOY_ROLE_TOPICS: ROLE_TOPICS };

    const held = await start("left-1", env);
    await held.send({ op: "start", session: holder });
    await held.send({ op: "tool", name: "envoy_role_set", args: { role: CONTROLLER_ROLE } });
    expect(await registeredTopics(live, holder)).toContain(ALERTS_TOPIC);
    const transcript = await held.branch();
    await held.kill();

    const other = await start("left-taker", env);
    await other.send({ op: "start", session: taker });
    await waitFor(
      "the other session to hold the controller role",
      async () => (await roleHolder(live, CONTROLLER_ROLE))?.holder === taker,
      async () => {
        await other.send({ op: "tool", name: "envoy_role_set", args: { role: CONTROLLER_ROLE } });
      }
    );
    const backlog = await post("left-backlog");
    await waitFor("the role's holder to show the backlog", () => other.shown(backlog));

    const resumed = await start("left-2", env);
    await resumed.send({ op: "start", session: holder, branch: transcript });
    await waitFor("the resumed session to show the alert stored before it started", () =>
      resumed.shown(backlog)
    );
    expect((await roleHolder(live, CONTROLLER_ROLE))?.holder).toBe(taker);
    await waitFor(
      "the resumed session to save the end of the role's topic",
      async () =>
        (await resumed.branch()).some((entry) =>
          JSON.stringify(entry).includes(`"ended":{"${ALERTS_TOPIC}"`)
        ),
      async () => {
        await resumed.send({ op: "heartbeat" });
      }
    );
    await span(
      FOLLOW_CLOCK_ALLOWANCE_MS + 1_000,
      "the role's end behind by more than the follow clock's allowance"
    );
    const later = `later message ${RUN}`;
    await other.send({
      op: "tool",
      name: "envoy_send",
      args: { session_id: holder, message: later },
    });
    await waitFor("the resumed session to show the later message", () => resumed.shown(later));
    await resumed.send({ op: "heartbeat" });
    expect(await registeredTopics(live, holder)).toContain(ALERTS_TOPIC);

    const afterResume = await post("after-resume");
    await waitFor("the role's holder to show the alert", () => other.shown(afterResume));
    await expectShownAlerts(resumed, holder, other, [backlog]);

    await bystanderShownNoAlert(other);
  });

  // If this test fails because it is brittle, delete it.
  test("a post sent after the relaunch, while the killed process's claim still stands, reaches the session once its claim lands", async () => {
    const live = requireStack();
    const owner = `ses_rt_standing_${RUN}`;
    const env = { ENVOY_ROLE_TOPICS: ROLE_TOPICS };

    const first = await start("standing-1", env);
    await first.send({ op: "start", session: owner });
    await first.send({ op: "tool", name: "envoy_role_set", args: { role: CONTROLLER_ROLE } });
    expect(await registeredTopics(live, owner)).toContain(ALERTS_TOPIC);
    const transcript = await first.branch();
    const killedClaim = await first.claimRecordedFor(CONTROLLER_ROLE);
    await first.kill();

    const second = await start("standing-2", env);
    await second.send({ op: "start", session: owner, branch: transcript });
    const meanwhile = await post("standing-meanwhile");
    const standing = await roleHolder(live, CONTROLLER_ROLE);
    expect(standing?.holder).toBe(owner);
    expect(standing?.client_instance_id).toBe(killedClaim);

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
  });
});
