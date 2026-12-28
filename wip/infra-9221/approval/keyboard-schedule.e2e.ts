/** @stack real snooze write; server refusal; server refusals */
import { setTimeout as sleep } from "node:timers/promises";

import { BATCH_WINDOW_MS } from "../web/src/api/event-feed";
import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";
import { openAgents, setLiveSessions } from "./agents";
import { createAsk, createComment, createIssue, createProject, getInbox, patchIssue } from "./api";
import { recordClipboard } from "./clipboard";
import { indexedBlockAsk } from "./editor";
import { listTrigger, pickFromList } from "./filters";
import { clearAssigneeFilter, closeAssigneeFilter, pickAssignee } from "./inbox-filter";
import { inboxList, inboxPane, inboxRow, paneScroller, selectedRow, selectRow } from "./inbox-pane";
import { decisionBlock } from "./inbox-reading-pane";
import { pressOnceTheShellListens } from "./keyboard";
import {
  agentRowId,
  replyRowId,
  seedAgentThread,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import {
  askIdOf,
  goToRow,
  markFromKeyboard,
  openInbox,
  openPane,
  rowSnooze,
  seedInbox,
  seedPane,
  session,
} from "./keyboard-inbox";
import {
  answerTo,
  distinctKeys,
  dropFirstAnswer,
  runClockUntil,
  watchStoredPuts,
} from "./keyed-writes";
import { hasReadingPane } from "./reading-pane";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

function snoozeRequest(page: Page, askId: string) {
  return page.waitForRequest(
    (request) =>
      request.method() === "PUT" &&
      new URL(request.url()).pathname === `/api/v1/me/asks/${askId}/snooze`
  );
}
// SLOW(>=2s): each row seeds asks on the real stack and waits for a snooze write or its refusal.
test.describe("inbox selection", () => {
  test("x marks rows, h snoozes every marked ask into Snoozed, and Escape clears the selection", async ({
    browser,
  }, testInfo) => {
    await seedInbox();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openInbox(page);
      const rows = page.locator("[data-inbox-row]");
      const first = await askIdOf(page, 0);
      const second = await askIdOf(page, 1);
      const next = await askIdOf(page, 2);

      await markFromKeyboard(page, 2);
      await expect(rows.nth(0).getByRole("checkbox")).toBeChecked();
      await expect(rows.nth(1).getByRole("checkbox")).toBeChecked();
      await expect(rows.nth(2).getByRole("checkbox")).not.toBeChecked();
      await expect(rows.nth(0).getByRole("checkbox")).toHaveAttribute(
        "aria-label",
        /^Select CORE-\d: \w+ decision$/
      );

      const bar = page.getByRole("toolbar", { name: "Selected rows" });
      await expect(bar).toContainText("2 selected");
      const selectionShot = testInfo.outputPath("inbox-selection.png");
      await page.screenshot({ fullPage: true, path: selectionShot });
      await testInfo.attach("inbox selection", {
        contentType: "image/png",
        path: selectionShot,
      });

      const picker = listTrigger(bar, "Snooze selected asks");
      await page.keyboard.press("h");
      await expect(picker).toHaveAttribute("aria-expanded", "true");
      const writes = Promise.all([snoozeRequest(page, first), snoozeRequest(page, second)]);
      await expect(page.getByRole("combobox", { name: "Search snooze times" })).toBeFocused();
      await page.keyboard.press("Enter");
      for (const request of await writes) {
        expect(Date.parse(request.postDataJSON().snoozed_until)).toBeGreaterThan(Date.now());
      }

      await expect(page.getByRole("button", { name: /^Snoozed \(2\)/ })).toBeVisible();
      await expect(page.locator(`[data-inbox-row="${first}"]`)).toHaveCount(0);
      await expect(page.locator(`[data-inbox-row="${second}"]`)).toHaveCount(0);
      await expect(bar).toHaveCount(0);

      await expect(inboxRow(page, next)).toBeFocused();
      await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", next);
      await page.keyboard.press("x");
      await expect(bar).toContainText("1 selected");
      await page.keyboard.press("Escape");
      await expect(rows.nth(0)).not.toBeFocused();
      await expect(bar).toContainText("1 selected");
      await page.keyboard.press("Escape");
      await expect(bar).toHaveCount(0);
      await expect(rows.nth(0).getByRole("checkbox")).not.toBeChecked();

      await rows.nth(0).getByRole("checkbox").check();
      await expect(bar).toContainText("1 selected");
    } finally {
      await context.close();
    }
  });
  // SLOW(>=2s): three asks seeded, a bulk snooze written with one ask refused, and the bar cleared.
  test("a refused bulk snooze names the count and keeps the refused rows marked", async ({
    browser,
  }) => {
    await seedInbox();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openInbox(page);
      const rows = page.locator("[data-inbox-row]");
      const first = await askIdOf(page, 0);

      await page.route(`**/api/v1/me/asks/${first}/snooze`, (route) =>
        route.fulfill({
          body: JSON.stringify({ code: "INVALID_SNOOZE", error: "snoozed_until must be a moment" }),
          contentType: "application/json",
          status: 400,
        })
      );

      await markFromKeyboard(page, 2);
      const bar = page.getByRole("toolbar", { name: "Selected rows" });
      await pickFromList(listTrigger(bar, "Snooze selected asks"), "Tomorrow");

      await expect(bar).toContainText("Could not snooze 1 of 2: snoozed_until must be a moment");
      await expect(bar).toContainText("1 selected");
      await expect(rows.nth(0)).toHaveAttribute("data-inbox-row", first);
      await expect(rows.nth(0).getByRole("checkbox")).toBeChecked();
      await expect(page.getByRole("button", { name: /^Snoozed \(1\)/ })).toBeVisible();

      await bar.getByRole("button", { name: "Clear selection" }).click();
      await expect(bar).toHaveCount(0);
      await expect(rows.nth(0).getByRole("checkbox")).not.toBeChecked();
    } finally {
      await context.close();
    }
  });
  // SLOW(>=2s): three asks seeded and a bulk snooze whose refusal is held until Clear is pressed.
  test("a late bulk-snooze refusal re-marks only its refused row after Clear", async ({
    browser,
  }) => {
    await seedInbox();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openInbox(page);
      const rows = page.locator("[data-inbox-row]");
      const refusedAsk = await askIdOf(page, 0);
      const takenAsk = await askIdOf(page, 1);
      const held = Promise.withResolvers<void>();
      const requested = Promise.withResolvers<void>();
      await page.route(`**/api/v1/me/asks/${refusedAsk}/snooze`, async (route) => {
        requested.resolve();
        await held.promise;
        return route.fulfill({
          body: JSON.stringify({ code: "INVALID_SNOOZE", error: "snoozed_until must be a moment" }),
          contentType: "application/json",
          status: 400,
        });
      });

      await markFromKeyboard(page, 2);
      const bar = page.getByRole("toolbar", { name: "Selected rows" });
      await pickFromList(listTrigger(bar, "Snooze selected asks"), "Tomorrow");
      await requested.promise;
      await expect(bar).toContainText("Snoozing 2…");

      await bar.getByRole("button", { name: "Clear selection" }).click();
      await expect(bar).toContainText("Snoozing 2…");
      held.resolve();

      await expect(bar).toContainText("Could not snooze 1 of 2: snoozed_until must be a moment");
      await expect(bar).toContainText("1 selected");
      await expect(rows.nth(0)).toHaveAttribute("data-inbox-row", refusedAsk);
      await expect(rows.nth(0).getByRole("checkbox")).toBeChecked();
      await page.getByRole("button", { name: /^Snoozed \(1\)/ }).click();
      await expect(
        page.locator(`[data-inbox-row="${takenAsk}"]`).getByRole("checkbox")
      ).not.toBeChecked();
    } finally {
      await context.close();
    }
  });
  // SLOW(>=2s): three asks on two assignees, the filter narrowed, and a held refusal after Escape.
  for (const schedule of ["ordinary", "accepted-held", "after-two-frames", "after-accepted", "after-one-frame"]) test(`${schedule} Escape during a pending bulk snooze clears every mark, and a late refusal re-marks only its own`, async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const mine = await createIssue({ project: "CORE", title: "Mine to answer" });
    await patchIssue(mine.key, { assignee: "alice" });
    const refusedAsk = await createAsk(mine.key, { question: "Ship it?" }, session);
    const takenAsk = await createAsk(mine.key, { question: "Hold it?" }, session);
    const theirs = await createIssue({ project: "CORE", title: "Bob answers this" });
    await patchIssue(theirs.key, { assignee: "bob" });
    const hidden = await createAsk(theirs.key, { question: "Wait on it?" }, session);
    const context = await asUser(browser, "alice");
    const acceptedHeld = Promise.withResolvers<void>();
    const accepted = Promise.withResolvers<void>();
    const held = Promise.withResolvers<void>();
    const events: string[] = [];
    try {
      const page = await context.newPage();
      page.on("console", event => {
        if (event.text().startsWith("focus-trace ")) events.push(event.text().slice(12));
      });
      page.on("response", response => {
        if (response.url().endsWith(`/${takenAsk.id}/snooze`)) {
          events.push(`accepted response ${response.status()}`);
          accepted.resolve();
        }
      });
      if (schedule === "accepted-held") await page.route(`**/api/v1/me/asks/${takenAsk.id}/snooze`, async (route) => {
        await acceptedHeld.promise;
        return route.continue();
      });
      await page.addInitScript(() => {
        const name = (el: EventTarget | null) => el instanceof Element
          ? [el.tagName, el.getAttribute("aria-label"), el.getAttribute("data-testid"), el.getAttribute("data-inbox-row"), el.getAttribute("role")].filter(Boolean).join("/") : "-";
        const note = (which: string, target: EventTarget | null) => console.log("focus-trace " + JSON.stringify([
          Number(performance.now().toFixed(1)), which, name(target), name(document.activeElement),
          Array.from(document.querySelectorAll("[data-inbox-row]")).map(name),
          document.querySelector('[data-control="selection-bar"]')?.textContent?.slice(0, 35)
        ]));
        for (const event of ["keydown", "keyup", "focusin", "focusout", "click", "pointerdown"]) {
          document.addEventListener(event, e => note(event + (e instanceof KeyboardEvent ? " " + e.key : ""), e.target), true);
        }
        let last = "";
        new MutationObserver(() => {
          const key = [name(document.activeElement), document.querySelectorAll("[data-inbox-row]").length, document.querySelector('[data-control="selection-bar"]')?.textContent].join("-");
          if (key !== last) { last = key; note("commit", null); }
        }).observe(document, { subtree: true, childList: true, attributes: true });
      });
      const requested = Promise.withResolvers<void>();
      await page.route(`**/api/v1/me/asks/${refusedAsk.id}/snooze`, async (route) => {
        requested.resolve();
        await held.promise;
        return route.fulfill({
          body: JSON.stringify({ code: "INVALID_SNOOZE", error: "snoozed_until must be a moment" }),
          contentType: "application/json",
          status: 400,
        });
      });
      const checkbox = (askId: string) =>
        page.locator(`[data-inbox-row="${askId}"]`).getByRole("checkbox");

      await page.goto("/?assignee=everyone");
      const rows = page.locator("[data-inbox-row]");
      await expect(rows).toHaveCount(3);
      await checkbox(hidden.id).check();
      if (hasReadingPane(page)) await page.keyboard.press("j");
      await pickAssignee(page, "alice");
      await closeAssigneeFilter(page);
      await expect(rows).toHaveCount(2);
      await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());

      await markFromKeyboard(page, 2);
      const bar = page.getByRole("toolbar", { name: "Selected rows" });
      await expect(bar).toContainText("2 selected");
      await page.keyboard.press("h");
      const picker = listTrigger(bar, "Snooze selected asks");
      await expect(picker).toHaveAttribute("aria-expanded", "true");
      await pickFromList(picker, "Tomorrow");
      await requested.promise;
      await expect(bar).toContainText("Snoozing 2…");

      if (schedule === "after-accepted") await accepted.promise;
      const frame = () => page.evaluate(() => {
        const { promise, resolve } = Promise.withResolvers<void>();
        requestAnimationFrame(() => resolve());
        return promise;
      });
      if (schedule === "after-one-frame") await frame();
      if (schedule === "after-two-frames" || schedule === "after-accepted") {
        await frame();
        await frame();
      }
      await page.keyboard.press("Escape");
      await expect(bar).toBeFocused();
      await page.keyboard.press("Escape");
      await expect(bar).toContainText("Snoozing 2…");
      acceptedHeld.resolve();
      held.resolve();

      await expect(bar).toContainText("Could not snooze 1 of 2: snoozed_until must be a moment");
      await expect(bar).toContainText("1 selected");
      await expect(checkbox(refusedAsk.id)).toBeChecked();
      await page.getByRole("button", { name: /^Snoozed \(1\)/ }).click();
      await expect(checkbox(takenAsk.id)).not.toBeChecked();
      await clearAssigneeFilter(page);
      await closeAssigneeFilter(page);
      await expect(checkbox(hidden.id)).not.toBeChecked();
    } finally {
      acceptedHeld.resolve();
      held.resolve();
      console.log("schedule result", schedule, JSON.stringify(events));
      await context.close();
    }
  });
  // SLOW(>=2s): a held refusal waits out a live event, a batch window and a refetch interval.
  test("a refusal reaches the reader even when the optimistic snooze empties the view", async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Needs you" });
    const refusedAsk = await createAsk(issue.key, { question: "First decision" }, session);
    await createAsk(issue.key, { question: "Second decision" }, session);
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      const inboxReads: string[] = [];
      page.on("request", (request) => {
        if (request.method() === "GET" && new URL(request.url()).pathname === "/api/v1/inbox") {
          inboxReads.push(request.url());
        }
      });
      const snoozeEvents: string[] = [];
      page.on("websocket", (socket) => {
        if (new URL(socket.url()).pathname !== "/ws/live") return;
        socket.on("framereceived", ({ payload }) => {
          const frame = String(payload);
          if (
            frame.includes("user_state.updated") &&
            frame.includes('"login":"alice"') &&
            frame.includes('"snoozed"')
          ) {
            snoozeEvents.push(frame);
          }
        });
      });
      await page.goto("/?section=needs-you");
      const rows = page.locator("[data-inbox-row]");
      await expect(rows).toHaveCount(2);
      await page.locator("body").focus();

      let refuse: (() => void) | undefined;
      const held = new Promise<void>((resolve) => {
        refuse = resolve;
      });
      await page.route(`**/api/v1/me/asks/${refusedAsk.id}/snooze`, async (route) => {
        await held;
        return route.fulfill({
          body: JSON.stringify({ code: "INVALID_SNOOZE", error: "snoozed_until must be a moment" }),
          contentType: "application/json",
          status: 400,
        });
      });

      await markFromKeyboard(page, 2);
      if (!hasReadingPane(page)) {
        await page.keyboard.press("Escape");
      }
      await page.mouse.move(0, 0);
      const bar = page.getByRole("toolbar", { name: "Selected rows" });
      await expect(bar).toContainText("2 selected");
      inboxReads.length = 0;
      await pickFromList(listTrigger(bar, "Snooze selected asks"), "Tomorrow");

      await expect(rows).toHaveCount(0);
      await expect(bar).toHaveCount(1);
      await expect(bar).toContainText("Snoozing 2…");
      await expect(bar).not.toContainText("0 selected");

      await expect.poll(() => snoozeEvents.length).toBeGreaterThan(0);
      await sleep(BATCH_WINDOW_MS + MIN_REFETCH_INTERVAL_MS + 200);
      expect(inboxReads, "reads of the Inbox sent while the pick is out").toEqual([]);
      await expect(rows).toHaveCount(0);

      await expect(listTrigger(bar, "Snooze selected asks")).toBeDisabled();

      refuse?.();

      await expect(bar).toContainText("Could not snooze 1 of 2: snoozed_until must be a moment.");
      await expect(bar).toContainText("1 selected");
      await expect(rows).toHaveCount(1);
      await expect(rows.nth(0)).toHaveAttribute("data-inbox-row", refusedAsk.id);
    } finally {
      await context.close();
    }
  });
  // SLOW(>=2s): one ask snoozed, its band opened, then a bulk snooze refused and the band shut.
  test("a folded mark stops counting, comes back with its band, and leaves Escape a way out", async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "The only ask" });
    await createAsk(issue.key, { question: "Ship it?" }, session);
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openInbox(page, 1);
      const rows = page.locator("[data-inbox-row]");
      const bar = page.getByRole("toolbar", { name: "Selected rows" });
      const later = page.getByRole("button", { name: /^Snoozed \(1\)/ });

      await markFromKeyboard(page, 1);
      await expect(bar).toContainText("1 selected");
      await pickFromList(await rowSnooze(page, await askIdOf(page, 0)), "Tomorrow");
      await expect(later).toBeVisible();
      await expect(rows).toHaveCount(0);
      await expect(bar).toHaveCount(0);

      await later.click();
      await expect(rows).toHaveCount(1);
      await expect(rows.nth(0).getByRole("checkbox")).toBeChecked();
      await expect(bar).toContainText("1 selected");

      await page.route("**/api/v1/me/asks/*/snooze", (route) =>
        route.fulfill({
          body: JSON.stringify({ code: "INVALID_SNOOZE", error: "snoozed_until must be a moment" }),
          contentType: "application/json",
          status: 400,
        })
      );
      await rows.nth(0).focus();
      await page.keyboard.press("h");
      const picker = listTrigger(bar, "Snooze selected asks");
      await expect(picker).toHaveAttribute("aria-expanded", "true");
      await pickFromList(picker, "Next week");
      await expect(bar).toContainText("Could not snooze 1 of 1: snoozed_until must be a moment.");

      await later.click();
      await expect(rows).toHaveCount(0);
      await expect(bar).toContainText("0 selected");
      await expect(picker).toHaveCount(0);
      await expect(bar.getByRole("button", { name: "Clear selection" })).toBeVisible();

      await page.keyboard.press("Escape");
      await expect(bar).toHaveCount(0);
    } finally {
      await context.close();
    }
  });

  // SLOW(>=2s): The row snoozes two asks, waits for the bulk write to retry, and reads both moments back.
  test("a bulk pick leaves a folded row's own snooze alone", async ({ browser }) => {
    await createProject({ key: "CORE", name: "Core" });
    const first = await createIssue({ project: "CORE", title: "Deferred by hand" });
    const deferred = await createAsk(first.key, { question: "Which release?" }, session);
    const second = await createIssue({ project: "CORE", title: "Still open" });
    const live = await createAsk(second.key, { question: "Ship it?" }, session);
    const moment = async (askId: string) =>
      (await getInbox()).find((row) => row.id === askId)?.snoozed_until ?? null;
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await page.clock.install();
      await openInbox(page, 2);
      const rows = page.locator("[data-inbox-row]");
      const bar = page.getByRole("toolbar", { name: "Selected rows" });
      const path = `/api/v1/me/asks/${live.id}/snooze`;
      const firstAnswer = dropFirstAnswer(page, `**${path}`, "PUT");
      const writes = await watchStoredPuts(page, "**/api/v1/me/asks/*/snooze");

      await markFromKeyboard(page, 2);
      await expect(bar).toContainText("2 selected");

      await pickFromList(await rowSnooze(page, deferred.id), "Tomorrow");
      await expect(page.getByRole("button", { name: /^Snoozed \(1\)/ })).toBeVisible();
      await expect(rows).toHaveCount(1);
      await expect(rows.nth(0)).toHaveAttribute("data-inbox-row", live.id);
      await expect(bar).toContainText("1 selected");
      await expect.poll(() => moment(deferred.id)).toBeTruthy();
      const byHand = await moment(deferred.id);

      await page.mouse.move(0, 0);
      await page.keyboard.press("h");
      const retry = answerTo(page, "PUT", path);
      await pickFromList(listTrigger(bar, "Snooze selected asks"), "Next week");
      expect((await runClockUntil(page, retry)).status()).toBe(200);
      expect(await firstAnswer).toBe(200);
      await expect.poll(() => moment(live.id)).toBeTruthy();

      expect(await moment(deferred.id)).toBe(byHand);
      const keys = distinctKeys(writes);
      expect(writes).toHaveLength(3);
      expect(keys).toEqual([expect.any(String), expect.any(String)]);
    } finally {
      await context.close();
    }
  });

  // SLOW(>=2s): The row holds a two-ask snooze through a second pick, then waits for a retry.
  test("the bulk picker is inert while its pick is in flight", async ({ browser }) => {
    await seedInbox();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await page.clock.install();
      await openInbox(page);
      const held = Promise.withResolvers<void>();
      const path = `/api/v1/me/asks/${await askIdOf(page, 0)}/snooze`;
      const firstAnswer = dropFirstAnswer(page, `**${path}`, "PUT");
      await page.route("**/api/v1/me/asks/*/snooze", async (route) => {
        await held.promise;
        return route.fallback();
      });
      const writes = await watchStoredPuts(page, "**/api/v1/me/asks/*/snooze");

      await markFromKeyboard(page, 2);
      const bar = page.getByRole("toolbar", { name: "Selected rows" });
      const picker = listTrigger(bar, "Snooze selected asks");
      const origin = inboxRow(page, await askIdOf(page, 1));
      await expect(origin).toHaveAttribute("data-inbox-selected", "true");
      await page.keyboard.press("h");
      await expect(picker).toHaveAttribute("aria-expanded", "true");
      await expect(page.getByRole("combobox", { name: "Search snooze times" })).toBeFocused();
      await pickFromList(picker, "Tomorrow");

      await expect(bar).toContainText("Snoozing 2…");
      await expect(picker).toBeDisabled();
      await expect(origin).toBeFocused();
      // The row owns focus after its shortcut. Check the disabled picker itself takes no key.
      await picker.focus();
      await expect(picker).toBeFocused();
      await expect.poll(() => distinctKeys(writes).length).toBe(2);
      await page.keyboard.press("ArrowDown");
      await expect(picker).toHaveAttribute("aria-expanded", "false");
      expect(distinctKeys(writes)).toHaveLength(2);
      expect(writes).toHaveLength(2);

      const retry = answerTo(page, "PUT", path);
      held.resolve();
      expect((await runClockUntil(page, retry)).status()).toBe(200);
      expect(await firstAnswer).toBe(200);
      await expect(bar).toHaveCount(0);
      const keys = distinctKeys(writes);
      expect(writes).toHaveLength(3);
      expect(keys).toEqual([expect.any(String), expect.any(String)]);
    } finally {
      await context.close();
    }
  });
  // SLOW(>=2s): two asks and a comment seeded, one ask snoozed, and the server's order read back.
  test("ask positions follow the order the bands show them, not the server's", async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Two asks, two bands" });
    const deferred = await createAsk(issue.key, { question: "Alpha decision" }, session);
    const handedBack = await createAsk(issue.key, { question: "Beta decision" }, session);
    await createComment(issue.key, { ask_id: handedBack.id, body: "Looking into it." });
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openInbox(page, 2);
      const rows = page.locator("[data-inbox-row]");

      await pickFromList(await rowSnooze(page, deferred.id), "Tomorrow");
      await page.getByRole("button", { name: /^Snoozed \(1\)/ }).click();
      await expect(rows).toHaveCount(2);

      const served = (await getInbox({ login: "alice" })).map((row) => row.id);
      expect(served).toEqual([deferred.id, handedBack.id]);
      await expect(rows.nth(0)).toHaveAttribute("data-inbox-row", handedBack.id);
      await expect(rows.nth(1)).toHaveAttribute("data-inbox-row", deferred.id);

      await expect(rows.nth(0).getByRole("checkbox")).toHaveAttribute(
        "aria-label",
        "Select CORE-1, ask 1 of 2: Beta decision"
      );
      await expect(rows.nth(1).getByRole("checkbox")).toHaveAttribute(
        "aria-label",
        "Select CORE-1, ask 2 of 2: Alpha decision"
      );
    } finally {
      await context.close();
    }
  });
});
// SLOW(>=2s): a reply and an agent thread seeded, then walked, copied, dismissed and opened by key.
test("j, k and the arrows step through thread rows, o opens them, y copies only what has a reference, x selects them and e dismisses them", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const asked = await createIssue({ project: "CORE", title: "Lease handover" });
  const ask = await createAsk(asked.key, { question: "Ship the lease handover?" }, session);
  const threadIssue = await createIssue({ project: "CORE", title: "Replay budget" });
  const thread = await seedCommentThread(
    threadIssue.key,
    "How far back does a replay go?",
    "One hour, then it gives up."
  );
  const agent = await seedAgentThread({ body: "What is the rollout status?", replies: ["Green."] });

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const copied = await recordClipboard(page);
    await page.goto("/");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(3);
    await page.locator("body").focus();
    test.skip(!hasReadingPane(page), "the selection the keys move is the reading column's");
    const rows = page.locator("[data-inbox-row]");
    const order = await rows.evaluateAll((nodes) =>
      nodes.map((node) => node.getAttribute("data-inbox-row") ?? "")
    );
    expect(new Set(order)).toEqual(new Set([ask.id, replyRowId(thread), agentRowId(agent)]));

    const press = async (key: string): Promise<void> => {
      await page.keyboard.press(key);
      await expect(inboxList(page).locator(":focus")).toHaveCount(1);
    };
    await selectRow(page, order[0] ?? "");
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", order[0] ?? "");
    await selectedRow(page).focus();
    for (const next of order.slice(1)) {
      await press("j");
      await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", next);
    }
    for (const previous of [...order].reverse().slice(1)) {
      await press("k");
      await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", previous);
    }
    await press("ArrowDown");
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", order[1] ?? "");
    await press("ArrowUp");
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", order[0] ?? "");

    const threadRow = page.locator(`[data-inbox-row="${replyRowId(thread)}"]`);
    await expect(threadRow.getByRole("checkbox")).toHaveAttribute(
      "aria-label",
      "Select How far back does a replay go?"
    );
    await selectRow(page, replyRowId(thread));
    await page.locator("body").focus();
    await page.keyboard.press("x");
    const bar = page.getByRole("toolbar", { name: "Selected rows" });
    await expect(bar).toContainText("1 selected");
    await expect(bar.getByRole("button", { name: "Dismiss selected threads" })).toBeVisible();
    await page.keyboard.press("h");
    await expect(listTrigger(bar, "Snooze selected asks")).toHaveCount(0);
    await page.keyboard.press("x");
    await expect(bar).toHaveCount(0);

    await page.keyboard.press("y");
    await expect.poll(copied).toEqual([`dispatch://${threadIssue.key}/comment/${thread}`]);

    await selectRow(page, agentRowId(agent));
    await page.locator("body").focus();
    await page.keyboard.press("y");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(3);
    expect(await copied()).toEqual([`dispatch://${threadIssue.key}/comment/${thread}`]);
    await selectRow(page, ask.id);
    await page.locator("body").focus();
    await page.keyboard.press("x");
    await expect(bar).toContainText("1 selected");

    await selectRow(page, agentRowId(agent));
    await page.locator("body").focus();
    await page.keyboard.press("e");
    await expect(page.locator(`[data-inbox-row="${agentRowId(agent)}"]`)).toHaveCount(0);
    await expect(page.locator("[data-inbox-row]")).toHaveCount(2);

    await selectRow(page, replyRowId(thread));
    await page.locator("body").focus();
    await page.keyboard.press("o");
    await expect(page).toHaveURL(new RegExp(`/issues/${threadIssue.key}/comments/${thread}$`));
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): seed document questions, scroll the reading column, then step focus and return.
test("l moves the focus into the reading pane, the keyboard scrolls the document there, and Escape returns to the row l was pressed on", async ({
  browser,
}) => {
  const seed = await seedPane();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await openPane(page, seed);
    const rows = page.locator("[data-inbox-row]");
    await goToRow(page, 0);

    const scroller = paneScroller(page);
    await expect
      .poll(() => scroller.evaluate((node) => node.scrollHeight - node.clientHeight))
      .toBeGreaterThan(1000);
    const start = await scroller.evaluate((node) => ({
      height: node.clientHeight,
      top: node.scrollTop,
    }));
    await page.keyboard.press("Space");
    const down = await scroller.evaluate((node) => node.scrollTop);
    expect(down - start.top).toBeGreaterThanOrEqual(start.height / 2);
    expect(down - start.top).toBeLessThanOrEqual(start.height);
    await expect(rows.nth(0)).toBeFocused();
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.approvalAskId);
    await page.keyboard.press("Shift+Space");
    expect(await scroller.evaluate((node) => node.scrollTop)).toBeCloseTo(start.top, 0);
    await page.keyboard.press("Shift+G");
    expect(
      await scroller.evaluate((node) => node.scrollHeight - node.clientHeight - node.scrollTop)
    ).toBeLessThanOrEqual(1);
    await page.keyboard.press("g");
    await page.keyboard.press("g");
    expect(await scroller.evaluate((node) => node.scrollTop)).toBe(0);
    await expect(rows.nth(0)).toBeFocused();
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.approvalAskId);

    await page.keyboard.press("l");
    await expect(scroller).toBeFocused();
    const body = inboxPane(page).getByRole("region", { name: "Question body" });
    await expect(body).toHaveCount(1);
    await expect(body).toBeFocused();
    const drawn = await body.elementHandle();
    if (drawn === null) {
      throw new Error("the pane drew no Question body region");
    }
    expect(await scroller.evaluate((node, other) => node === other, drawn)).toBe(true);

    await expect
      .poll(() => scroller.evaluate((node) => node.scrollHeight - node.clientHeight))
      .toBeGreaterThan(1000);

    for (const key of ["PageDown", "Space", "End", "ArrowUp", "PageUp", "Home", "ArrowDown"]) {
      const before = await scroller.evaluate((node) => node.scrollTop);
      await page.keyboard.press(key);
      await expect.poll(() => scroller.evaluate((node) => node.scrollTop)).not.toBe(before);
      await expect(scroller).toBeFocused();
      await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.approvalAskId);
    }

    await page.keyboard.press("Escape");
    await expect(rows.nth(0)).toBeFocused();

    await page.keyboard.press("j");
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.cardAskId);
    await expect(selectedRow(page)).toBeFocused();
    await rows.nth(0).focus();
    await page.keyboard.press("l");
    await expect(scroller).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", seed.cardAskId);
    await expect(rows.nth(0)).toBeFocused();
  } finally {
    await context.close();
  }
});

const heldReadCases = [
  { width: 390, origin: "list" },
  { width: 1023, origin: "list" },
  { width: 1024, origin: "split pane" },
  { width: 390, origin: "open reading view" },
  { width: 1023, origin: "open reading view" },
  { width: 1024, origin: "drawer" },
] as const;

for (const { width, origin } of heldReadCases) {
  // SLOW(>=2s): use a fresh indexed decision and hold the browser's real document request.
  test(`0 chooses Other on a decision before its document read settles at ${width} from ${origin}`, async ({
    page,
  }) => {
    await createProject({ key: "KEYS", name: "Keyboard controls" });
    const options = Array.from({ length: 9 }, (_, index) => `Window ${index + 1}`);
    const block = "loading-window";
    const issue = await createIssue({
      project: "KEYS",
      spec: decisionBlock(block, "Which replay window should we use?", options).join("\n"),
      title: "Pending replay",
    });
    const ask = await indexedBlockAsk(issue.key, block);
    expect(ask.options).toHaveLength(9);
    const intercepted = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    await page.setViewportSize({ height: 900, width });
    const text = new RegExp(`/api/v1/artifacts/${issue.primary_artifact_id}/text(?:\\?|$)`);
    await page.route(
      text,
      async (route) => {
        intercepted.resolve();
        await release.promise;
        await route.continue();
      },
      { times: 1 }
    );
    const row = inboxRow(page, ask.id);
    const card = page.getByTestId(`ask-${ask.id}`);
    const other = card.getByRole("radio", { name: "Other", exact: true });
    const answer = card.locator("[data-ask-answer]");
    try {
      if (origin === "drawer") {
        await openAgents(page);
        await pressOnceTheShellListens(page, "i");
        await expect(page.getByRole("dialog", { name: "Inbox" })).toBeVisible();
      } else {
        await page.goto("/");
      }
      await expect(row).toBeVisible();
      if (origin === "open reading view" || origin === "split pane") {
        await selectRow(page, ask.id);
      }
      if (origin !== "list") await intercepted.promise;
      if (origin === "drawer") await expect(other).not.toBeChecked();
      else await expect(other).toHaveCount(0);
      const stop = origin === "open reading view" ? page.getByTestId("inbox-pane-scroller") : row;
      await stop.focus();
      await expect(stop).toBeFocused();
      await page.keyboard.press("0");
      await intercepted.promise;
      if (origin === "drawer") {
        await expect(other).toBeChecked();
        await expect(answer).toBeFocused();
      } else {
        await expect(other).toHaveCount(0);
      }
    } finally {
      release.resolve();
    }
    await expect(other).toBeChecked();
    await expect(answer).toBeFocused();
    await page.keyboard.type("Use the new window.");
    await expect(answer).toHaveValue("Use the new window.");
  });
}

// SLOW(>=2s): index a real decision block, then exercise the same options in all Inbox layouts.
test("k-other-key: nine picks the ninth option and zero picks Other and focuses its draft", async ({
  page,
}) => {
  await createProject({ key: "KEYS", name: "Keyboard controls" });
  const block = "mirror-window";
  const issue = await createIssue({
    project: "KEYS",
    spec: decisionBlock(
      block,
      "Which window does the mirror replay?",
      Array.from({ length: 9 }, (_, index) => `Window ${index + 1}`)
    ).join("\n"),
    title: "Mirror replay",
  });
  const ask = await indexedBlockAsk(issue.key, block);
  expect(ask.options).toHaveLength(9);
  expect(ask.options?.[8]?.label).toBe("Window 9");
  for (const width of [390, 1023, 1024]) {
    await test.step(`${width} px: the ninth option and Other get different keys`, async () => {
      await page.setViewportSize({ height: 900, width });
      await page.goto("/");
      const row = inboxRow(page, ask.id);
      await expect(row).toBeVisible();
      const card = page.getByTestId(`ask-${ask.id}`);
      if (width >= 1024) {
        await selectRow(page, ask.id);
        await expect(card.getByRole("radio", { name: "Window 9" })).toBeVisible();
      }
      await row.focus();
      await page.keyboard.press("9");
      const other = card.getByRole("radio", { name: "Other" });
      const answer = card.locator("[data-ask-answer]");
      await expect(card.getByRole("radio", { name: "Window 9" })).toBeChecked();
      await expect(other).not.toBeChecked();
      await expect(card.locator("label:has(input[type=radio]) kbd")).toHaveText(
        ["1", "2", "3", "4", "5", "6", "7", "8", "9", "0"]
      );
      await expect(card.locator("label:has(input[type=radio]) kbd").last()).toBeVisible();

      if (width < 1024) {
        await page.goto("/");
        await expect(row).toBeVisible();
        await row.focus();
        await page.keyboard.press("0");
        await expect(other).toBeChecked();
        await expect(answer).toBeFocused();
        await card.getByRole("radio", { name: "Window 9" }).click();
        await expect(other).not.toBeChecked();
        await page.getByRole("button", { name: "Back to the Inbox list", exact: true }).focus();
        await page.keyboard.press("0");
        await expect(other).toBeChecked();
        await expect(answer).toBeFocused();
        await card.getByRole("radio", { name: "Window 9" }).click();
        await expect(other).not.toBeChecked();
      }

      await other.click();
      await expect(other).toBeChecked();
      await expect(answer).toBeFocused();
      const draft = "Wait until the mirror is current.";
      await answer.fill(draft);
      await card.getByRole("radio", { name: "Window 9" }).focus();
      await other.click();
      await expect(other).toBeChecked();
      await expect(answer).toBeFocused();
      await expect(answer).toHaveValue(draft);

      await card.getByRole("radio", { name: "Window 9" }).focus();
      await page.keyboard.press("0");
      await expect(other).toBeChecked();
      await expect(answer).toBeFocused();
      await expect(answer).toHaveValue(draft);

      const ninth = card.getByRole("radio", { name: "Window 9" });
      await ninth.click();
      await expect(other).not.toBeChecked();
      await ninth.focus();
      await page.keyboard.down("0");
      await expect(other).toBeChecked();
      await expect(answer).toBeFocused();
      await page.keyboard.down("0");
      await page.keyboard.up("0");
      await expect(answer).toHaveValue("Wait until the mirror is current.");
      await page.keyboard.press("End");
      await page.keyboard.press("0");
      await expect(answer).toHaveValue("Wait until the mirror is current.0");
    });
  }
});

// SLOW(>=2s): create a multiple-choice ask, then activate Other by click and digit.
test("the Other checkbox still toggles in a multiple-choice Inbox question", async ({ page }) => {
  await setLiveSessions([{ session_id: session.actor.id, title: "Mirror coordinator" }]);
  await createProject({ key: "KEYS", name: "Keyboard controls" });
  const issue = await createIssue({ project: "KEYS", title: "Mirror rollout locations" });
  const ask = await createAsk(
    issue.key,
    {
      multiple: true,
      options: [{ label: "North" }, { label: "South" }],
      question: "Where should it run?",
    },
    session
  );
  await page.setViewportSize({ height: 900, width: 390 });
  await page.goto(`/?item=${ask.id}`);
  const card = page.getByTestId(`ask-${ask.id}`);
  const north = card.getByRole("checkbox", { name: "North" });
  const other = card.getByRole("checkbox", { name: "Other" });
  const answer = card.locator("[data-ask-answer]");
  await north.click();
  await other.click();
  await expect(other).toBeChecked();
  await expect(answer).toBeFocused();
  await answer.fill("Keep a spare in the east.");
  await other.click();
  await expect(other).not.toBeChecked();
  await expect(north).toBeChecked();
  await north.focus();
  await page.keyboard.press("3");
  await expect(other).toBeChecked();
  await expect(north).toBeChecked();
  await expect(answer).toBeFocused();
  await expect(answer).toHaveValue("");
  await north.focus();
  await page.keyboard.press("3");
  await expect(other).not.toBeChecked();
  await expect(north).toBeChecked();
});
