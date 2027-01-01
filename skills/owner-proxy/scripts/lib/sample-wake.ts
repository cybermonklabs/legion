import { asObject } from "./json.ts";
import {
  fixSample,
  neutralSampleAsk,
  sampleRequestKey,
  storedCommitment,
  validCandidate,
} from "./sample-commitment.ts";
import { askReceipt, settleSampleAsk } from "./sample-dispatch.ts";
import { attemptKey, readSampleJournal } from "./sample-journal.ts";
import {
  checkShare,
  chooseSamples,
  drawKey,
  drawStatus,
  identityOf,
  nonEmpty,
  policyKey,
  recordSampleWake,
  sampleIdentityKey,
} from "./sample-population.ts";
import type {
  SampleIdentity,
  SampleOpenOutcome,
  SampleRecoveryNeed,
  SampleWake,
  SampleWakePorts,
  SampleWakeResult,
  SamplingRecord,
} from "./sample-types.ts";

function checkWake(wake: SampleWake) {
  checkShare(wake.share);
  const names = [wake.wakeId, wake.owner, wake.issue, wake.authScope, wake.session];
  if (!names.every(nonEmpty) || !Number.isFinite(Date.parse(wake.wokeAt))) {
    throw new Error("A sample wake needs its wake, owner, issue, auth scope, session and time");
  }
  for (const item of wake.candidates) {
    if (!validCandidate(item)) throw new Error(`Invalid sample candidate ${item?.key}`);
  }
}

export async function runSampleWake(
  wake: SampleWake,
  ports: SampleWakePorts
): Promise<SampleWakeResult> {
  const { journal, dispatch } = ports;
  const now = ports.now ?? (() => new Date().toISOString());
  const random = ports.random ?? Math.random;
  const prior = readSampleJournal(await journal.read());
  checkWake(wake);
  const fresh = wake.recordedOnly
    ? []
    : wake.candidates.filter(
        (item) =>
          drawStatus(prior, sampleIdentityKey(item), policyKey(item.mode, wake.share)) === "undrawn"
      );
  if (fresh.length && prior.populations.has(wake.wakeId)) {
    const keys = fresh.map(({ key }) => key).join(", ");
    throw new Error(`Sampling wake ${wake.wakeId} already recorded its population; not ${keys}`);
  }
  for (const [wakeId, { record }] of wake.recordedOnly ? [] : prior.populations) {
    if (prior.selections.has(wakeId)) continue;
    const drawn = chooseSamples(record.eligible, record.share, random);
    const selected = drawn.map(({ item }) => identityOf(item));
    await journal.append({ type: "selection", wakeId, selected });
  }
  if (fresh.length) {
    const { wakeId, wokeAt, share } = wake;
    const persist = (record: SamplingRecord) => journal.append(record);
    await recordSampleWake({ wakeId, wokeAt, share, items: fresh }, persist, random);
  }

  const state = readSampleJournal(await journal.read());
  const candidates = new Map(wake.candidates.map((item) => [sampleIdentityKey(item), item]));
  const openedDraws = new Set(
    state.opened.map(({ wakeId, sample }) => drawKey(wakeId, sample.item))
  );
  const result: SampleWakeResult = {
    wakeId: wake.wakeId,
    selected: [],
    opened: [],
    answers: [],
    voided: [],
    lapsed: [],
    pending: [],
    blocked: [],
  };
  const failures: unknown[] = [];

  const advance = async (wakeId: string, identity: SampleIdentity, key: string) => {
    let commitment = state.fixed.get(key);
    if (!commitment) {
      const id = sampleIdentityKey(identity);
      const item = candidates.get(id);
      const row = state.populations.get(wakeId)?.eligible.get(id);
      if (
        !item ||
        !row ||
        row.project !== item.project ||
        row.source !== item.source ||
        row.arrivedAt !== item.arrivedAt ||
        row.mode !== item.mode ||
        row.verdict !== item.verdict.category
      ) {
        result.lapsed.push(identity);
        return;
      }
      const sample = fixSample(
        { ...item, sourceObservedAt: row.sourceObservedAt, samplingWakeId: wakeId },
        now()
      );
      await journal.append({ type: "fixed", wakeId, sample: structuredClone(sample) });
      commitment = storedCommitment(sample, readSampleJournal(await journal.read()).fixed.get(key));
    }
    const attempts = state.openings.get(key) ?? [];
    const first = attempts[0];
    const reached = attempts.filter(({ attempt }) => !state.refusals.has(attemptKey(key, attempt)));
    const blocked = (needs: SampleRecoveryNeed) => {
      result.pending.push(identity);
      result.blocked.push({ wakeId, identity, ask: null, needs });
    };
    if (state.unknown.has(key)) return blocked("dispatch_ask_by_request_key");
    const sent = reached.at(-1);
    const saved =
      sent && (await journal.nativeOutcome?.(sent.key, sent.authScope, sent.request.issue));
    if (sent && saved?.status !== "opened") {
      await journal.append({
        type: "unknown",
        wakeId,
        identity,
        key: sent.key,
        attempt: sent.attempt,
        ...(saved === undefined && { unconfirmed: true }),
      });
      return blocked("dispatch_ask_by_request_key");
    }
    if (first && first.authScope !== wake.authScope) return blocked("original_auth_scope");
    const owner = first?.request.asked_of ?? wake.owner;
    const request =
      sent?.request ?? neutralSampleAsk(commitment.item, owner, first?.request.issue ?? wake.issue);
    const requestKey = first?.key ?? sampleRequestKey(wakeId, identity);
    const attempt = attempts.length + 1;
    let outcome: SampleOpenOutcome | undefined = saved;
    if (!outcome) {
      await journal.append({
        type: "opening",
        wakeId,
        identity,
        attempt,
        hash: commitment.hash,
        key: requestKey,
        request,
        authScope: wake.authScope,
        session: wake.session,
        at: now(),
      });
      outcome = await dispatch.open(request, requestKey);
    }
    if (outcome?.status === "refused") {
      const reason = nonEmpty(outcome.reason)
        ? outcome.reason
        : "Dispatch refused before sending the sample ask";
      await journal.append({ type: "refused", wakeId, identity, key: requestKey, attempt, reason });
      result.pending.push(identity);
      return;
    }
    if (outcome?.status === "unknown") {
      await journal.append({ type: "unknown", wakeId, identity, key: requestKey, attempt });
      return blocked("dispatch_ask_by_request_key");
    }
    if (outcome?.status !== "opened" || typeof outcome.id !== "string") {
      throw new Error(`Dispatch gave no outcome for sample request ${requestKey}`);
    }
    const { id } = outcome;
    const writers = saved ? reached.map(({ session }) => session) : [wake.session];
    const read = asObject(await dispatch.read(id));
    const receipt = askReceipt(read, id, request, writers);
    await journal.append({
      type: "opened",
      wakeId,
      identity,
      hash: commitment.hash,
      ask: receipt.ask,
      session: receipt.session,
      openedAt: receipt.openedAt,
      openedEventId: receipt.openedEventId,
    });
    const sample = { ...commitment, ask: receipt.ask, openedAt: receipt.openedAt };
    result.opened.push(sample);
    const { openedEventId, session, row } = receipt;
    await settleSampleAsk(
      { wakeId, sample, session, request, openedEventId },
      row,
      journal,
      result
    );
  };

  for (const [wakeId, selected] of state.selections) {
    for (const identity of selected) {
      if (wakeId === wake.wakeId) result.selected.push(identity);
      const key = drawKey(wakeId, identity);
      if (openedDraws.has(key)) continue;
      try {
        await advance(wakeId, identity, key);
      } catch (error) {
        failures.push(error);
      }
    }
  }

  for (const draw of state.opened) {
    if (state.settled.has(draw.sample.ask)) continue;
    try {
      const id = draw.sample.ask.slice(draw.sample.ask.lastIndexOf("/") + 1);
      const read = asObject(await dispatch.read(id));
      const { sample, request, session } = draw;
      const receipt = askReceipt(read, id, request, [session]);
      if (receipt.openedAt !== sample.openedAt || receipt.openedEventId !== draw.openedEventId) {
        throw new Error(`Dispatch ask ${id} no longer matches its recorded receipt`);
      }
      await settleSampleAsk(draw, receipt.row, journal, result);
    } catch (error) {
      failures.push(error);
    }
  }

  if (failures.length) {
    const reasons = failures.map((error) => (error instanceof Error ? error.message : error));
    throw new AggregateError(failures, `Sampling failed: ${reasons.join("; ")}`);
  }
  return result;
}
