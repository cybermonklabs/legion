import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { type DispatchGate, openDispatchGate } from "./host-records-dispatch-gate";
import { withCorrection } from "./host-records-later-copies";
import type { PiHost } from "./host-records-pi-host";
import { piTag } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { type Json, record, until } from "./host-records-runtime";

const PIXEL =
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==";
const WAITS_MS = 3_000;
const QUIET_MS = 15_000;

async function picture({ relay, rig }: PiScenarios): Promise<string> {
  const issue = await relay.ensureIssue("BEHIND", "A picture that loads slowly");
  const name = `pixel-${randomUUID()}.png`;
  const form = new FormData();
  form.set("name", name);
  form.set("file", new File([Buffer.from(PIXEL, "base64")], name, { type: "image/png" }));
  const answer = await fetch(`${rig.dispatch}/api/v1/issues/${issue}/artifacts`, {
    method: "POST",
    headers: { "X-Dispatch-User": "host-records-proof" },
    body: form,
    signal: AbortSignal.timeout(30_000),
  });
  const raw = await answer.text();
  assert(answer.ok, `The picture's upload: HTTP ${answer.status}: ${raw}`);
  const { artifact, version } = JSON.parse(raw) as Json;
  return `![pixel](dispatch://${issue}/artifact/${artifact.slug}@v${version.number})`;
}

/** Sends a message whose picture the session's route to Dispatch holds back, and waits until the host asks for it. */
async function heldPicture(
  scenarios: PiScenarios,
  host: PiHost,
  gate: DispatchGate,
  words: string
): Promise<{ id: string; delivery: Json }> {
  const image = await picture(scenarios);
  const asked = gate.pictures.length;
  gate.become("holds-pictures");
  const sent = await scenarios.personMail(host, `${words}\n\n${image}`, "steer", words);
  await until("the host to ask for the picture", () =>
    gate.pictures.length > asked ? true : undefined
  );
  return sent;
}

/**
 * A message waits behind another one whose picture still loads.
 * A Stop takes back both, so neither a person's words show nor a command runs.
 * Without a Stop, a command whose words are corrected while it waits runs once, also where the corrected copy waits behind a second picture.
 */
export async function piBehindAPicture(scenarios: PiScenarios, dir: string): Promise<void> {
  const { model, relay, rig, selection, door } = scenarios;
  const isOnBase = process.env.HOST_RECORDS_STAYS_ON_BASE === "1";
  const gate = await openDispatchGate(rig, selection.placement, dir);
  const host = scenarios.pi(dir);
  host.reachDispatchBy(gate);
  const faults: string[] = [];
  const stopWatch = relay.watchTurns(host.id);
  try {
    await host.start(false, isOnBase ? rig.basePlugin : undefined);
    for (const kind of ["words", "command"] as const) {
      const { busy, turnId } = await scenarios.busyTurn(host);
      const [front, words, mark] = [piTag("with-a-picture"), piTag("behind"), randomUUID()];
      const first = await heldPicture(scenarios, host, gate, front);
      const second =
        kind === "words"
          ? await scenarios.personMail(host, words)
          : await scenarios.personMail(host, door.command(mark), "steer", mark);
      await Bun.sleep(WAITS_MS);
      const ranBefore = door.ran(mark);
      const stopping = relay.interrupt(host.id, turnId);
      await Bun.sleep(WAITS_MS);
      gate.become("open");
      const answer = await stopping;
      model.release(busy);
      await Bun.sleep(QUIET_MS);
      const result = {
        kind,
        ranBefore,
        outcome: answer.outcome,
        isFrontNamed: answer.withdrawn?.includes(first.id) ?? null,
        isBehindNamed: answer.withdrawn?.includes(second.id) ?? null,
        frontRows: (await scenarios.rows(host, front)).length,
        behindRows: (await scenarios.rows(host, words)).length,
        ran: door.ran(mark),
        told: (await scenarios.told(host, second.id)).attempts,
      };
      record(join(dir, "behind-a-picture.jsonl"), result);
      await host.capture(`stopped-${kind}`);
      assert.equal(ranBefore, 0, "The command did not wait behind the picture");
      if (result.outcome !== "stopped") faults.push(`${kind}: the Stop ended as ${result.outcome}`);
      if (result.frontRows > 0) faults.push(`${kind}: the message with the picture shows`);
      if (result.behindRows > 0) faults.push(`${kind}: the words behind it show`);
      if (result.ran > 0) faults.push(`${kind}: the command behind it ran after the Stop`);
    }
    for (const isBehindTwo of [false, true]) {
      const kind = isBehindTwo ? "corrected-command-behind-a-second" : "corrected-command";
      const [front, next, old, corrected] = [
        piTag("with-a-picture"),
        piTag("with-a-second-picture"),
        randomUUID(),
        randomUUID(),
      ];
      const from = gate.pictures.length;
      await heldPicture(scenarios, host, gate, front);
      const command = await scenarios.personMail(host, door.command(old), "steer", old);
      if (isBehindTwo)
        await scenarios.personMail(
          host,
          `${next}\n\n${await picture(scenarios)}`,
          "steer",
          next
        );
      const [edited] = await host.dispatchSql(
        `with edited as (update public.messages set body = '${door.command(corrected).replaceAll("'", "''")}', edited_at = now() where id = '${command.id}' returning edited_at) select row_to_json(edited) from edited`
      );
      await relay.deliverDirectly(
        host.id,
        withCorrection(
          command.delivery,
          door.command(corrected),
          new Date(edited!.edited_at).toISOString(),
          { event_id: randomUUID(), source_event_id: randomUUID() }
        )
      );
      await Bun.sleep(WAITS_MS);
      const ranBefore = door.ran(old) + door.ran(corrected);
      if (isBehindTwo) {
        gate.letGo(gate.pictures[from]!);
        await until("the first of the two commands to run", () =>
          door.ran(old) + door.ran(corrected) > 0 ? true : undefined
        );
        await Bun.sleep(WAITS_MS);
      }
      const ranWithOneLetGo = door.ran(old) + door.ran(corrected);
      gate.become("open");
      await Bun.sleep(QUIET_MS);
      const { attempts, replies } = await scenarios.told(host, command.id);
      const result = {
        kind,
        ranBefore,
        ranWithOneLetGo,
        ranOld: door.ran(old),
        ranCorrected: door.ran(corrected),
        frontRows: (await scenarios.rows(host, front)).length,
        attempts,
        replies: replies.length,
      };
      record(join(dir, "behind-a-picture.jsonl"), result);
      await host.capture(kind);
      assert.equal(ranBefore, 0, "The command did not wait behind the picture");
      if (result.ranOld + result.ranCorrected !== 1)
        faults.push(
          `${kind}: it ran ${result.ranOld} times with the old words and ${result.ranCorrected} times with the corrected ones`
        );
      if (result.replies > 1) faults.push(`${kind}: the person has ${result.replies} answers`);
    }
  } finally {
    stopWatch();
    gate.close();
  }
  assert.deepEqual(faults, [], "A message that waited behind a picture escaped the Stop, or ran twice");
}
