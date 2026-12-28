/** @stack real the selected and recorded document versions must agree. */
import { getArtifact, getAsk } from "./api";
import { holdFirstRequest } from "./editor";
import { frameAndTask } from "./focus";
import { inboxPane, paneScroller } from "./inbox-pane";
import { inboxAt, seedInbox } from "./inbox-reading-pane";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const note = "Approve the retry budget shown in version four.";

async function pressReviewControls(page: Page) {
  const pane = inboxPane(page);
  for (const name of ["Approve", "Request changes"]) {
    const button = pane.getByRole("button", { name, exact: true });
    await expect(button).toBeVisible();
    await button.click({ force: true });
    await expect(page.getByRole("dialog", { name: "Request changes" })).toHaveCount(0);
  }
  await paneScroller(page).focus();
  await page.keyboard.press("a");
  await page.keyboard.press("Shift+R");
  await frameAndTask(page);
  await expect(page.getByRole("dialog", { name: "Request changes" })).toHaveCount(0);
}

for (const scenario of ["held read", "failed read", "older version"] as const) {
  // SLOW(>=2s): open the real approval and check the version approved on the server.
  test(`Inbox approval cannot act on a ${scenario}`, async ({ browser }) => {
    const { approvalArtifactId, approvalAskId } = await seedInbox();
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await page.setViewportSize({ height: 800, width: 1023 });
      const route = new RegExp(`/api/v1/artifacts/${approvalArtifactId}/versions/4(?:\\?|$)`);
      const held = scenario === "held read" ? await holdFirstRequest(page, route, { method: "GET" }) : undefined;
      if (scenario === "failed read") {
        await page.route(route, (request) => request.fulfill({ status: 500, json: { message: "Version read failed" } }));
      }
      const reviewWrites = new Map<string, unknown>();
      const answerPath = `/api/v1/asks/${approvalAskId}/answer`;
      const reviewPrefix = `/api/v1/artifacts/${approvalArtifactId}/`;
      page.on("request", (request) => {
        const path = new URL(request.url()).pathname;
        if (request.method() !== "POST") return;
        if (path !== answerPath && !(path.startsWith(reviewPrefix) && path.endsWith("/reviews"))) return;
        reviewWrites.set(request.headers()["idempotency-key"] ?? request.url(), request.postDataJSON());
      });
      const reader = { login: "alice" };
      const before = (await getArtifact(approvalArtifactId, reader)).approval;
      const initial = (await getAsk(approvalAskId, reader)).ask;
      expect(initial).toMatchObject({ approval: { version: 4 }, state: "open" });
      await page.goto(inboxAt(approvalAskId));
      const pane = inboxPane(page);
      const current = pane.locator('[data-rendered-document-version="4"]');
      const release = await held?.held;
      const picker = pane.locator("[data-approval-version]");
      try {
        if (scenario === "failed read") {
          await expect(pane.getByText("Could not read the selected document version.")).toBeVisible();
        } else if (scenario === "older version") {
          await expect(current).toBeVisible();
          await picker.selectOption("3");
          await expect(pane.locator('[data-rendered-document-version="3"]')).toBeVisible();
        } else {
          await expect(current).toHaveCount(0);
        }
        await pressReviewControls(page);
        expect(reviewWrites.size).toBe(0);
        expect((await getArtifact(approvalArtifactId, reader)).approval).toEqual(before);
        expect((await getAsk(approvalAskId, reader)).ask.state).toBe("open");
      } finally {
        await release?.continue();
      }
      if (scenario === "failed read") {
        await page.unroute(route);
        await pane.getByRole("button", { name: "Retry", exact: true }).click();
      } else if (scenario === "older version") {
        await picker.selectOption("4");
      }
      await expect(current).toBeVisible();
      await frameAndTask(page);
      expect(reviewWrites.size).toBe(0);
      await pane.getByRole("button", { name: "Add note", exact: true }).click();
      await pane.getByRole("textbox", { name: "Note (optional)", exact: true }).fill(note);
      if (scenario === "older version") {
        await paneScroller(page).focus();
        await page.keyboard.press("a");
      } else {
        await pane.getByRole("button", { name: "Approve", exact: true }).click();
      }
      await expect.poll(async () => (await getArtifact(approvalArtifactId, reader)).approval).toMatchObject({
        state: "approved",
        version: 4,
      });
      await expect.poll(async () => (await getAsk(approvalAskId, reader)).ask.answer?.text).toBe(note);
      expect([...reviewWrites.values()]).toEqual([
        expect.objectContaining({ expected_edited_at: initial.edited_at, text: note }),
      ]);
    } finally {
      await alice.close();
    }
  });
}
