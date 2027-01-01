import assert from "node:assert/strict";
import { join } from "node:path";
import { withCorrection } from "./host-records-later-copies";
import { piTag } from "./host-records-pi-rows";
import type { PiScenarios } from "./host-records-pi-scenarios";
import { type Json, record } from "./host-records-runtime";

const TAKEN_MS = 4_000;
const QUIET_MS = 10_000;

/** What a person reads of one attempt says that its words did not run. */
function saysNotRun({ withdrawn, error }: Json): boolean {
  return withdrawn === true || /not (run|sent|shown)/i.test(error ?? "");
}

/**
 * The agent works, its session's store is silent, and a person sends a message and corrects it before the agent has either.
 * Then a Stop comes, and the store answers again. No words may show of which Dispatch says that they did not run.
 */
export async function piCorrectedThenStopped(scenarios: PiScenarios, dir: string): Promise<void> {
  const { model, relay, rig } = scenarios;
  const contradictions: string[] = [];
  for (const stop of ["while-the-store-is-silent", "once-it-answers"] as const) {
    const host = scenarios.pi(join(dir, stop), { storage: "sql" });
    await host.start();
    const stopWatch = relay.watchTurns(host.id);
    const [older, corrected] = [piTag("older"), piTag("corrected")];
    const { busy, turnId } = await scenarios.busyTurn(host);
    const release = await host.holdDatabase();
    let answer: Promise<Json> | undefined;
    let id = "";
    let refusal = "";
    const stopped = (): Promise<Json> =>
      relay
        .interrupt(host.id, turnId)
        .catch((error: unknown): Json => ({ unanswered: String(error).slice(0, 300) }));
    try {
      const sent = await scenarios.personMail(host, older);
      id = sent.id;
      assert(/^[0-9a-f-]{36}$/.test(id));
      const edit = await fetch(`${rig.dispatch}/api/v1/messages/${id}`, {
        method: "PATCH",
        headers: { "content-type": "application/json", "X-Dispatch-User": "host-records-proof" },
        body: JSON.stringify({ body: corrected }),
        signal: AbortSignal.timeout(30_000),
      });
      refusal = `${edit.status} ${(await edit.text()).slice(0, 200)}`;
      const [row] = await host.dispatchSql(
        `with edited as (update public.messages set body = '${corrected}', edited_at = now() where id = '${id}' returning edited_at) select row_to_json(edited) from edited`
      );
      const { attempt } = await relay.retryPerson(id);
      await relay.deliverDirectly(
        host.id,
        withCorrection(
          { data: relay.laterAttempt(sent.delivery.data, attempt) },
          corrected,
          new Date(row!.edited_at).toISOString()
        )
      );
      await Bun.sleep(TAKEN_MS);
      if (stop === "while-the-store-is-silent") {
        answer = stopped();
        await Bun.sleep(TAKEN_MS);
      }
    } finally {
      await release();
    }
    answer ??= stopped();
    const ended = await answer;
    model.release(busy);
    await Bun.sleep(QUIET_MS);
    const read = async (): Promise<Json> => {
      const { attempts, replies } = await scenarios.told(host, id);
      return {
        attempts,
        replies,
        rows: {
          older: (await scenarios.rows(host, older)).length,
          corrected: (await scenarios.rows(host, corrected)).length,
        },
        frames: relay.deliveries
          .filter((each) => each.session === host.id && each.data.includes(id))
          .map((each) => relay.answers(each).at(-1)?.data),
      };
    };
    const first = await read();
    await Bun.sleep(4 * QUIET_MS);
    const later = await read();
    const result = { stop, edit: refusal, stopped: ended, first, later };
    record(join(dir, "corrected-then-stopped.jsonl"), result);
    console.log(`LIST corrected-then-stopped ${JSON.stringify(result)}`);
    stopWatch();
    await host.capture("stopped");
    for (const [index, name] of ["older", "corrected"].entries()) {
      const attempt = (later.attempts as Json[])[index];
      if (attempt !== undefined && saysNotRun(attempt) && later.rows[name] > 0)
        contradictions.push(`${stop}: attempt ${attempt.attempt} is told as not run, and the ${name} words show`);
    }
    if ((later.replies as string[]).some((reply) => /not run/i.test(reply)) && later.rows.older + later.rows.corrected > 0)
      contradictions.push(`${stop}: a reply says that the message did not run, and its words show`);
  }
  assert.deepEqual(contradictions, [], "Dispatch says of words that they did not run, and the agent has them");
}
