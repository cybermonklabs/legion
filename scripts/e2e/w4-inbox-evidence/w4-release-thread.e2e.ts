/** @stack real The Inbox opens one seeded issue-message conversation through the Dispatch server. */
import type { Response } from "@playwright/test";
import { setLiveSessions } from "./agents";
import { createIssue, createProject } from "./api";
import { inboxRow, readingView, selectRow } from "./inbox-pane";
import { holdReadMarks, replyRowId, seedMessageThread, THREAD_SESSION } from "./inbox-threads";
import { expect, test } from "./test";
import { asUser } from "./users";

test("one Inbox press reads only the selected issue-message conversation", async ({ browser }) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Two message conversations" });
  const selected = await seedMessageThread(issue.key, "Chosen root", "Chosen reply");
  const other = await seedMessageThread(issue.key, "Other root", "Other reply");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 700, height: 900 });
    await holdReadMarks(page);
    await page.goto("/");
    await expect(inboxRow(page, replyRowId(selected))).toBeVisible();
    await expect(inboxRow(page, replyRowId(other))).toBeVisible();
    await expect(readingView(page)).toHaveCount(0);

    const requests: string[] = [];
    const responses: Response[] = [];
    const prefix = `/api/v1/issues/${issue.key}/messages`;
    const target = `${prefix}/${selected}`;
    const isMessageRead = (method: string, url: string) => {
      const path = new URL(url).pathname;
      return method === "GET" && (path === prefix || path.startsWith(`${prefix}/`));
    };
    page.on("request", (request) => {
      if (isMessageRead(request.method(), request.url())) requests.push(new URL(request.url()).pathname);
    });
    page.on("response", (response) => {
      if (isMessageRead(response.request().method(), response.url())) responses.push(response);
    });
    await selectRow(page, replyRowId(selected));
    await expect(readingView(page).getByText("Chosen root", { exact: true })).toBeVisible();
    await expect(readingView(page).getByText("Chosen reply", { exact: true })).toBeVisible();
    const answers = await Promise.all(responses.map(async (response) => ({
      path: new URL(response.url()).pathname,
      status: response.status(),
      body: await response.json(),
    })));
    await test.info().attach("issue-message-open", {
      body: JSON.stringify({ selected, other, requests, answers }, null, 2),
      contentType: "application/json",
    });
    expect(requests).toEqual([target]);
    expect(answers.map(({ path, status }) => ({ path, status }))).toEqual([{ path: target, status: 200 }]);
    expect(answers[0]?.body).toMatchObject({
      message: { id: selected, body: "Chosen root" },
      replies: [{ body: "Chosen reply" }],
    });
  } finally {
    await context.close();
  }
});
