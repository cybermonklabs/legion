// c-not-lost-local's served rows: step (13)'s gone-session group, under its named test "a gone
// session preserves an unresolved or taken-but-unsaved handoff without Retry".
import { UNDECIDED_LINE } from "./served-rows-held";
import type { RowContext } from "./served-rows-run";
import { check, sleep, token, waitFor } from "./served-rows-stack";
import type { LiveView } from "./served-rows-view";

export const NOT_DELIVERED =
  "Not delivered: the session ended without confirming a transcript write or storing a reply.";

/** Waits past the run's gone horizon for the live view's row of `id` to show `text`, reading
 *  each 2 s, and gives what the row and Dispatch held then. */
async function pastHorizon(
  ctx: RowContext,
  view: LiveView,
  id: string,
  text: string,
  capMs: number
) {
  const started = Date.now();
  const shown = await view
    .until(
      "the row's text past the gone horizon",
      async () => ((await view.rowOf(id))?.notices ?? []).some((n) => n.includes(text)),
      capMs
    )
    .catch(() => false);
  return {
    shown,
    afterMs: Date.now() - started,
    row: await view.rowOf(id),
    attempt: await ctx.dispatch.latest(id),
  };
}

/**
 * The first no-resume kill of step (13): F is handed over to a Claude Code that is frozen, so it
 * holds no take evidence, after Dispatch read F's handoff record (decision 1(a)) and the stdin
 * handoff; the bridge is killed and nothing resumes it. Beyond the gone horizon F stays not yet
 * known: its row reads the undecided input's held line, never "Not delivered", with no Retry, and
 * a reload keeps it.
 */
export async function goneUndecided(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  session.freeze();
  const f = token("F");
  const sent = await view.send(`Gone row F: reply with ${f}.`);
  const handover = await waitFor(
    "F's handover record",
    () =>
      session
        .journalFile()
        .find((record) => record.kind === "handover" && record.message === sent.id),
    30_000
  );
  const recorded = await waitFor(
    "Dispatch to read F's handoff record",
    async () => (await ctx.dispatch.latest(sent.id))?.handed_over_at ?? undefined,
    30_000,
    200
  ).catch(() => undefined);
  ctx.facts.handover = handover;
  ctx.facts.handedOverAt = recorded;
  check(
    recorded !== undefined,
    "Dispatch reads F's handoff record before the bridge hands F over",
    await ctx.dispatch.latest(sent.id)
  );
  await sleep(1000);
  await session.crash();
  const killedAt = Date.now();
  const past = await pastHorizon(ctx, view, sent.id, UNDECIDED_LINE, 150_000);
  await sleep(30_000);
  await view.reload();
  await view.shot("gone-undecided");
  const reloaded = await view.rowOf(sent.id);
  ctx.facts.killedAt = killedAt;
  ctx.facts.past = past;
  ctx.facts.reloaded = reloaded;
  check(
    past.shown,
    "beyond the gone horizon F's row reads that the session has not confirmed it",
    past
  );
  check(
    reloaded !== undefined &&
      reloaded.notices.some((n) => n.includes(UNDECIDED_LINE)) &&
      !reloaded.notices.some((n) => n.includes("Not delivered")) &&
      !reloaded.controls.some((c) => /retry/i.test(c)),
    "F never becomes not delivered and offers no Retry, also after a reload",
    reloaded
  );
  check(session.userRows(f).length === 0, "F reached no transcript row of the frozen Claude Code", {
    rows: session.userRows(f).length,
  });
}

/**
 * The no-resume G row of step (13): a later Send G that the bridge held behind a running turn and
 * never handed to Claude Code; the bridge is killed and nothing resumes it. Beyond the gone
 * horizon G reads "Not delivered …" as never handed over, not kept not yet known by a mark
 * written before the bridge's handoff (decision 1(a)), and the Send of the running turn, which
 * Claude Code took, is not.
 */
export async function goneNeverHanded(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  const f = token("F");
  // F's model answer starts and stalls: its first bytes make Claude Code echo F, so F is taken and
  // the plugin hands G to the bridge, while F's step has not ended, so the bridge holds G for the
  // next step. (Past a tool call's answer the step ends, and the bridge hands G over mid-turn.)
  ctx.provider.plan(f, { kind: "stall" });
  const sentF = await view.send(`Gone row F, a running turn: reply with ${f}.`);
  await waitFor("the stand-in to stall F's answer", () => ctx.provider.holding(f), 60_000);
  await waitFor(
    "the bridge to take F by its echo",
    () => session.lines(/Envoy delivery \S+ is taken: its echo/, sentF.clickedAt).length > 0,
    60_000,
    200
  );
  const g = token("G");
  const sentG = await view.send(`Gone row G, behind the running turn: reply with ${g}.`);
  await waitFor(
    "the bridge to queue G behind the running turn",
    () => session.lines(/Envoy delivery \S+ waits for the next step/, sentG.clickedAt).length > 0,
    30_000
  );
  await sleep(2000);
  const beforeKill = {
    f: await ctx.dispatch.latest(sentF.id),
    g: await ctx.dispatch.latest(sentG.id),
  };
  await session.crash();
  const killedAt = Date.now();
  const past = await pastHorizon(ctx, view, sentG.id, NOT_DELIVERED, 150_000);
  await view.reload();
  await view.shot("gone-never-handed");
  const reloaded = { g: await view.rowOf(sentG.id), f: await view.rowOf(sentF.id) };
  const handoverG = session
    .journalFile()
    .find((record) => record.kind === "handover" && record.message === sentG.id);
  ctx.facts.beforeKill = beforeKill;
  ctx.facts.killedAt = killedAt;
  ctx.facts.past = past;
  ctx.facts.reloaded = reloaded;
  check(
    handoverG === undefined && beforeKill.g?.handed_over_at == null,
    "G was never handed over and Dispatch holds no handoff record of it",
    {
      handoverG,
      g: beforeKill.g,
    }
  );
  check(past.shown, "beyond the gone horizon G reads Not delivered, as never handed over", past);
  check(
    reloaded.g !== undefined && !reloaded.g.notices.some((n) => n.includes(UNDECIDED_LINE)),
    "G is not kept not yet known past the gone horizon",
    reloaded.g
  );
  check(session.userRows(g).length === 0, "G reached no transcript row", {
    rows: session.userRows(g).length,
  });
}
