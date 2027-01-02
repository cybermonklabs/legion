import { afterEach, expect, test } from "bun:test";
import { newestMessage } from "@legion/pi-shared/test/omp-harness";
import { createCardDeliveryFixture, text } from "../test/card-delivery-fixture";
import { handOversIn } from "../test/stored-records";

const { cleanupRow, skip, startSession } = createCardDeliveryFixture();
afterEach(cleanupRow);

test.skipIf(skip)("PROBE an omp -p run with an unread message carries out its prompt", async () => {
  const session = await startSession();
  await session.command({ type: "prompt", message: "Start case p." });
  const first = await session.nextTurn("the first model request");
  first.reply([text("Started.")]);
  await session.settled();
  await session.command({ type: "prompt", message: "Go on with case p." });
  const cut = await session.nextTurn("the request that the stop cuts off");
  const card = await session.card("p1");
  await session.until("the plugin to hand the card to Oh My Pi", async () =>
    handOversIn(await session.journal()).length >= 1 ? true : undefined
  );
  let isOver = false;
  const answering = (async () => {
    const answered = new Set<number>([first.index, cut.index]);
    while (!isOver) {
      for (const turn of session.turns) {
        if (answered.has(turn.index)) continue;
        answered.add(turn.index);
        turn.reply([text("Done.")]);
      }
      await new Promise<void>((resolve) => setImmediate(resolve));
    }
  })();
  const run = await session.printRun("Do the person's task.");
  isOver = true;
  await answering;
  const after = session.turns.slice(cut.index + 1);
  const asked = after.map(({ request }) => newestMessage(request.body));
  console.log("PROBE", JSON.stringify({ ...run, asked }));
  expect(asked.map((words) => words.includes("Do the person's task."))).toEqual([true]);
  expect(JSON.stringify(after[0]?.request.body)).toContain(card);
  expect(run.exit).toBe(0);
});
