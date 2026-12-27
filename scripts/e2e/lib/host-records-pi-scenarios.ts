import assert from "node:assert/strict";
import { readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import type { Host, Rig } from "./host-records-host";
import type { Model } from "./host-records-model";
import type { Schedule, Selection } from "./host-records-options";
import { PiModelDoor } from "./host-records-pi-doors";
import type { PiAccess } from "./host-records-pi-follows";
import { PiHost, type PiRig, type PiStart } from "./host-records-pi-host";
import { piEntries, piTag } from "./host-records-pi-rows";
import { ownPiSchedules } from "./host-records-pi-schedules";
import type { Relay } from "./host-records-relay-wire";
import { command, type Json, jsonl, matching, Refusal, until } from "./host-records-runtime";
import { Scenarios } from "./host-records-scenarios";

export type PiContext = {
  rig: Rig;
  model: Model;
  relay: Relay;
  selection: Selection;
  stackCommand: (operation: string) => Promise<void>;
  access?: PiAccess;
};
export type Told = { attempts: Json[]; replies: string[] };

/** Packs pi-envoy and installs the pinned Oh My Pi, or names what the worker image carries. */
export async function openPiScenarios(context: PiContext): Promise<PiScenarios> {
  const { rig, selection } = context;
  const confirms = process.env.HOST_RECORDS_PI_UNCONFIRMED !== "1";
  if (selection.placement === "pod") {
    const ompPin = readFileSync(join(rig.root, ".omp-pin"), "utf8").trim().split("@").at(-1)!;
    return new PiScenarios(
      {
        ...rig,
        plugin: "/opt/legion/pi-envoy/dist/envoy.js",
        basePlugin: undefined,
        omp: "/opt/omp/bin/omp",
        natives: "/home/legion/.omp/natives",
        ompPin,
        confirms,
      },
      context
    );
  }
  const work = join(rig.work, "pi");
  await command([
    "bash",
    join(rig.root, "scripts/e2e/lib/host-records-pi-install.sh"),
    work,
    ...(selection.base ? [join(rig.work, "base-source")] : []),
  ]);
  return new PiScenarios(
    {
      ...rig,
      ...(JSON.parse(readFileSync(join(work, "pi-rig.json"), "utf8")) as Pick<
        PiRig,
        "plugin" | "basePlugin" | "omp" | "natives" | "ompPin"
      >),
      confirms,
    },
    context
  );
}

export class PiScenarios extends Scenarios {
  declare readonly rig: PiRig;
  readonly door: PiModelDoor;
  readonly access?: PiAccess;
  constructor(rig: PiRig, context: PiContext) {
    super(rig, context.model, context.relay, context.selection, context.stackCommand);
    this.access = context.access;
    const pod = context.selection.placement === "pod";
    this.door = new PiModelDoor(
      context.model,
      join(rig.work, "pi-model-door.jsonl"),
      pod ? "0.0.0.0" : "127.0.0.1",
      pod ? process.env.HOST_RECORDS_ADVERTISE_HOST! : "127.0.0.1",
      async (marker) => {
        for (const host of this.hosts as PiHost[])
          if (host.active && (await host.journal()).includes(marker)) return true;
        return false;
      },
      () => rig.confirms
    );
  }
  host(dir: string, _terminal = false, id?: string, run?: string): PiHost {
    return this.pi(dir, {}, id, run);
  }
  pi(dir: string, start: PiStart = {}, id?: string, run?: string): PiHost {
    const host = new PiHost(
      this.rig,
      this.model,
      this.door.url,
      dir,
      this.selection.placement,
      start,
      id,
      run
    );
    this.hosts.push(host);
    return host;
  }
  async run(schedule: Schedule, dir: string): Promise<void> {
    const unsaved = this.door.unsaved.length;
    const own = ownPiSchedules[`${schedule.case}/${schedule.name}`];
    if (own) {
      try {
        await own(this, dir);
      } finally {
        for (const host of this.hosts) if (host.active) await host.capture("final");
      }
    } else {
      await super.run(schedule, dir);
      if (schedule.name === "two-losses-quiet-control") {
        const [host, quiet] = this.hosts.slice(-2) as [PiHost, PiHost];
        await this.gapsShown(host, 2);
        await this.gapsShown(quiet, 0);
      }
    }
    assert.deepEqual(
      this.door.unsaved.slice(unsaved),
      [],
      "The provider was sent a message before the session's store held it"
    );
  }
  async committed(host: Host, delivery: Json): Promise<Json> {
    const completion = await super.committed(host, delivery);
    const { confirmation } = completion.payload;
    if (!this.rig.confirms)
      assert.equal(
        confirmation,
        "unconfirmed-host",
        "A release without the confirmed calls kept a record that says it was confirmed"
      );
    else if (confirmation !== "confirmed")
      throw new Refusal(
        `The pinned Oh My Pi ${this.rig.ompPin} has no confirmed entry calls, so pi-envoy kept a "${confirmation}" record; take the released fork pin first`
      );
    return completion;
  }
  async records(host: PiHost, kind: string): Promise<Json[]> {
    return jsonl(await host.stored("records")).filter((row) => row.kind === kind);
  }
  /** The newest record of an attempt: what a person was told of a Stop can follow a withdrawal that was saved late. */
  async outcome(host: PiHost, messageId: string, attempt = 1): Promise<Json | undefined> {
    return (await this.records(host, "completion")).findLast(
      (row) =>
        row.payload.identity.person?.id === messageId &&
        row.payload.identity.person.attempt === attempt
    );
  }
  async rows(host: PiHost, words: string): Promise<Json[]> {
    return matching(await host.stored("transcript"), host.id, words);
  }
  /** Each recorded gap names the one card that told it, and that card is in the journal. */
  async gapsShown(host: PiHost, expected: number): Promise<void> {
    const gaps = await this.records(host, "gap");
    assert.equal(
      gaps.length,
      expected,
      `The session recorded ${gaps.length} losses, expected ${expected}`
    );
    const lines = gaps.map((gap) => gap.payload.effect.row.location.entryId);
    assert.equal(new Set(lines).size, expected, "Two losses share one line");
    const entries = piEntries(await host.journal());
    for (const line of lines)
      assert.equal(
        entries.filter((entry) => entry.id === line && entry.type === "custom_message").length,
        1,
        `The loss's line ${line} is not one stored card`
      );
  }
  async eventCount(host: PiHost): Promise<number> {
    return jsonl(await host.file("events")).length;
  }
  /** Sends a person's message from Dispatch and waits until its frame leaves the relay. */
  async personMail(
    host: PiHost,
    body: string,
    mode = "steer",
    marker = body
  ): Promise<{ id: string; delivery: Json }> {
    const floor = this.relay.deliveries.length;
    const sent = await this.relay.person(host.id, body, mode);
    return { id: sent.id, delivery: await this.relay.delivery(host.id, marker, floor) };
  }
  /** Kills the running executables, takes the pod and its disk away where there is one, and resumes the session. */
  async restart(host: PiHost, between: () => Promise<void> = async () => {}): Promise<void> {
    const uid = host.uid;
    await host.kill();
    if (host.placement === "local")
      rmSync(join(host.root, "proof", "control.json"), { force: true });
    await between();
    await host.start(true);
    if (host.placement === "pod")
      assert.notEqual(host.uid, uid, "A restart reused the old pod and its disk");
  }
  /** Brings a handled message again at a new sequence of the stream. */
  async again(host: PiHost, delivery: Json, words: string, rows = 1): Promise<void> {
    const floor = this.relay.deliveries.length;
    await this.relay.replay(delivery, host.id);
    await this.relay.done(await this.relay.delivery(host.id, words, floor));
    assert.equal(
      (await this.rows(host, words)).length,
      rows,
      "A repeat changed what the conversation shows"
    );
  }
  async follow(host: PiHost, topic: string): Promise<void> {
    await host.prompt(`HOST-RECORDS-FOLLOW:${topic}`);
    await this.awaitFollow(host.id, topic, true);
  }
  async tool(host: PiHost, name: string, input: Json, marker = ""): Promise<void> {
    await host.prompt(`${marker} HOST-RECORDS-TOOL:${name}:${JSON.stringify(input)}`);
  }
  async topics(session: string): Promise<string[]> {
    const response = await fetch(`${this.rig.listener}/v1/interests/${session}`, {
      signal: AbortSignal.timeout(10_000),
    });
    if (response.status === 404) return [];
    assert(response.ok, `GET /v1/interests/${session}: HTTP ${response.status}`);
    return ((await response.json()) as Json).topics ?? [];
  }
  async awaitFollow(session: string, topic: string, followed: boolean): Promise<void> {
    await until(
      `${session} to ${followed ? "follow" : "leave"} ${topic}`,
      async () => ((await this.topics(session)).includes(topic) === followed ? true : undefined),
      120_000
    );
  }
  /** What Dispatch holds as the end of a person's message: its attempts, and the texts that answered it. */
  async told(host: PiHost, messageId: string): Promise<Told> {
    assert(/^[0-9a-f-]{36}$/.test(messageId));
    const attempts = await host.dispatchSql(
      `select row_to_json(t) from (select attempt,state,error,command_outcome,withdrawn_at is not null as withdrawn from public.message_deliveries where message_id='${messageId}' order by attempt) t`
    );
    const thread = await this.relay.messageThread(messageId);
    return {
      attempts,
      replies: (thread.replies ?? [])
        .filter((reply: Json) => reply.in_reply_to === messageId)
        .map((reply: Json) => reply.body),
    };
  }
  /** Hands the host the frame of a later attempt, which Dispatch's own rules or the stream's duplicate window could keep back. */
  async laterAttempt(
    host: PiHost,
    delivery: Json,
    _messageId: string,
    attempt: number
  ): Promise<Json> {
    return this.relay.deliverDirectly(host.id, this.relay.laterAttempt(delivery.data, attempt));
  }
  /**
   * A message or command whose end nobody knows: Dispatch says so, and never that it ran, was refused or was not sent.
   * An answer to a message that the session had not accepted is the error of its attempt, and any other is a reply.
   */
  async toldNotKnown(host: PiHost, messageId: string): Promise<void> {
    const told = await until(
      `Dispatch to say that the result of ${messageId} is not known`,
      async () => {
        const read = await this.told(host, messageId);
        return [...read.replies, ...read.attempts.map((attempt) => attempt.error)].some((text) =>
          /not known|unknown/i.test(text ?? "")
        )
          ? read
          : undefined;
      },
      120_000
    );
    for (const attempt of told.attempts)
      assert(
        !["ran", "refused", "not_sent"].includes(attempt.command_outcome),
        `Dispatch claims "${attempt.command_outcome}" for a result nobody knows`
      );
  }
  async holder(role: string): Promise<string | undefined> {
    const response = await fetch(`${this.rig.listener}/v1/roles/${encodeURIComponent(role)}`, {
      signal: AbortSignal.timeout(10_000),
    });
    if (response.status === 404) return undefined;
    assert(response.ok, `GET /v1/roles/${role}: HTTP ${response.status}`);
    return ((await response.json()) as Json).holder || undefined;
  }
  async takeRole(host: PiHost, role: string): Promise<void> {
    await this.tool(host, "envoy_role_set", { role });
    await until(
      `${host.id} to hold ${role}`,
      async () => ((await this.holder(role)) === host.id ? true : undefined),
      120_000
    );
  }
  /** Starts a reply that stays open, and names the turn a Stop can end. */
  async busyTurn(host: PiHost): Promise<{ busy: string; turnId: string }> {
    const busy = piTag("stop-busy");
    this.model.hold(busy);
    await host.prompt(busy);
    await until(
      "the reply that holds the agent busy",
      () => (this.door.requests(busy).length > 0 ? true : undefined),
      120_000
    );
    const turn = await this.relay.heldTurn(host);
    return { busy, turnId: turn.frame.turnId };
  }
  note(host: PiHost, name: string, value: Json): void {
    writeFileSync(join(host.dir, `${name}.json`), JSON.stringify(value, null, 2), { mode: 0o600 });
  }
}
