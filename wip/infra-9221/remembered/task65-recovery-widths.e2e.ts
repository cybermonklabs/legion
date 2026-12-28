/** @stack real the Inbox restores signed-in views and keeps a selected server-backed ask through a fold and reload. */
import type { Locator, Page } from "@playwright/test";
import { openAgents, setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject, devSignInPath, patchIssue } from "./api";
import { barAction, displayChoice, openDisplayMenu, shutDisplayMenu } from "./filters";
import { clearAssigneeFilter, closeAssigneeFilter, hidePhoneOptions, openFilterFields } from "./inbox-filter";
import { inboxList, inboxPane, inboxRow, readingView, readingViewOf } from "./inbox-pane";
import { asSession, THREAD_SESSION } from "./inbox-threads";
import { chooseView, drawnIds } from "./inbox-view";
import { pressOnceTheShellListens } from "./keyboard";
import { READING_PANE_WIDTH } from "./reading-pane";
import { expect, test } from "./test";
import { asUser } from "./users";

const project = "KEEP";
const remembered = { assignee: "everyone", group: "project", sort: "urgency", urgency: "high" };
const cleared = { ...remembered, assignee: null, urgency: null };

async function seed() {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: project, name: "Remembered view" });
  const issue = await createIssue({ project, title: "Replay order" });
  await patchIssue(issue.key, { assignee: "alice", priority: 0 });
  const high = await createAsk(issue.key, { question: "Replay the mirror?", urgency: "high" }, asSession());
  const low = await createAsk(issue.key, { question: "Rotate the records?", urgency: "low" }, asSession());
  return { high: high.id, low: low.id };
}

function view(page: Page) {
  const query = new URL(page.url()).searchParams;
  return {
    assignee: query.get("assignee"),
    group: query.get("group"),
    sort: query.get("sort"),
    urgency: query.get("urgency"),
  };
}

async function revealNavigation(page: Page, action: Locator): Promise<void> {
  const trigger = page.getByRole("button", { exact: true, name: "Open navigation" });
  await expect(action.or(trigger).first()).toBeVisible();
  if (!(await action.isVisible())) await trigger.click();
  await expect(action).toBeVisible();
}

async function switchLogin(page: Page, login: string, next: string) {
  const signOut = page.getByRole("button", { exact: true, name: "Sign out" });
  await revealNavigation(page, signOut);
  await signOut.click();
  const signIn = page.getByRole("link", { name: "Sign in with Google" });
  await expect(signIn).toBeVisible();
  const href = await signIn.getAttribute("href");
  expect(new URL(href ?? "", page.url()).searchParams.get("next")).toBe(next);
  await page.route("**/auth/start?*", async (route) => {
    const start = new URL(route.request().url());
    const dev = new URL(devSignInPath(login), start);
    dev.searchParams.set("next", start.searchParams.get("next") ?? "/");
    await route.fulfill({ headers: { location: dev.href }, status: 302 });
  }, { times: 1 });
  await signIn.click();
  await expect.poll(async () => {
    const response = await page.request.get(new URL("/auth/whoami", page.url()).href);
    return response.ok() ? (await response.json()).login : null;
  }).toBe(login);
}

async function pickView(page: Page, section: string, value: string) {
  await chooseView(page, section, value);
  await shutDisplayMenu(page);
  await hidePhoneOptions(page);
}

async function saveAliceView(page: Page) {
  await clearAssigneeFilter(page);
  await closeAssigneeFilter(page);
  const filter = await openFilterFields(page);
  await filter.getByRole("button", { name: /^Filter by urgency/ }).click();
  const urgencies = page.getByRole("listbox", { name: "Urgency options" });
  await urgencies.getByRole("option", { name: /^High(?:,|$)/ }).click();
  await page.keyboard.press("Escape");
  await expect(urgencies).toHaveCount(0);
  await page.keyboard.press("Escape");
  await expect(filter).toHaveCount(0);
  await hidePhoneOptions(page);
  await pickView(page, "Sort by", "urgency");
  await pickView(page, "Group by", "project");
}

async function expectRemembered(page: Page, high: string, low: string) {
  await expect.poll(() => view(page)).toEqual(remembered);
  await expect(inboxRow(page, high)).toBeVisible();
  await expect(inboxRow(page, high)).toHaveAttribute("data-inbox-group", project);
  await expect(inboxRow(page, low)).toHaveCount(0);
}

// SLOW(>=2s): fold a selected real ask, reload while folded, then widen over the restored split.
test("the remembered Inbox keeps its open item after a 1279 px reload and a 1280 px split", async ({ browser }) => {
  expect(READING_PANE_WIDTH).toBe(1280);
  const { high, low } = await seed();
  const context = await asUser(browser, "alice", { viewport: { width: 1440, height: 900 } });
  try {
    const page = await context.newPage();
    await page.goto("/");
    await saveAliceView(page);
    await expectRemembered(page, high, low);
    await inboxRow(page, high).locator("time").first().click();
    await expect(inboxRow(page, high)).toHaveAttribute("aria-current", "true");
    const params = (url: URL) => url.pathname === "/" && url.searchParams.get("item") === high &&
      Object.entries(remembered).every(([key, value]) => url.searchParams.get(key) === value);
    const detail = inboxPane(page).getByTestId(`ask-${high}`);
    await expect(detail).toBeVisible();
    await expect(page).toHaveURL(params);
    await page.setViewportSize({ width: READING_PANE_WIDTH - 1, height: 900 });
    await expect(readingViewOf(page, high)).toBeVisible();
    await expect(inboxList(page)).not.toBeVisible();
    await expect(page).toHaveURL(params);
    await page.reload();
    await expect(readingViewOf(page, high)).toBeVisible();
    await expect(inboxList(page)).not.toBeVisible();
    await expect(detail).toBeVisible();
    await expect(page).toHaveURL(params);
    await page.setViewportSize({ width: READING_PANE_WIDTH, height: 900 });
    await expect(page.getByTestId("inbox-pane-divider")).toBeVisible();
    await expect(readingView(page)).toHaveCount(0);
    await expect(inboxRow(page, high)).toBeVisible();
    await expect(inboxRow(page, high)).toHaveAttribute("aria-current", "true");
    await expect(detail).toBeVisible();
    await expect(page).toHaveURL(params);
  } finally {
    await context.close();
  }
});

for (const width of [390, 1024, 1440] as const) {
  // SLOW(>=2s): round-trip the signed-in view through actual navigation, two tabs, a shared link and a second login.
  test(`the remembered Inbox keeps page, drawer and accounts separate at ${width} px`, async ({ browser }) => {
    const { high, low } = await seed();
    const context = await asUser(browser, "bob", { viewport: { width, height: 900 } });
    try {
      const page = await context.newPage();
      await page.goto("/");
      await pickView(page, "Group by", "none");
      await expect.poll(() => view(page).group).toBe("none");
      await switchLogin(page, "alice", "/");
      await saveAliceView(page);
      await expectRemembered(page, high, low);
      const divider = page.getByTestId("inbox-pane-divider");
      if (width >= READING_PANE_WIDTH) await expect(divider).toBeVisible();
      else await expect(divider).toHaveCount(0);

      await openAgents(page);
      const sidebarInbox = page.getByRole("navigation", { name: "Navigation" })
        .getByRole("link", { name: /^Inbox/ });
      await revealNavigation(page, sidebarInbox);
      await sidebarInbox.click();
      await expectRemembered(page, high, low);
      await page.evaluate(() => history.replaceState(history.state, "", "/"));
      await page.reload();
      await expectRemembered(page, high, low);
      const other = await context.newPage();
      await other.goto("/");
      await expectRemembered(other, high, low);
      await other.goto("/?urgency=low&assignee=everyone");
      await expect.poll(() => view(other)).toEqual({ assignee: "everyone", group: null, sort: null, urgency: "low" });
      await expect(inboxRow(other, low)).toBeVisible();
      await expect(inboxRow(other, high)).toHaveCount(0);
      await other.goto("/");
      await expectRemembered(other, high, low);
      await other.close();

      await openAgents(page);
      const agentsAddress = page.url();
      await pressOnceTheShellListens(page, "i");
      const drawer = page.getByRole("dialog", { exact: true, name: "Inbox" });
      const drawerHigh = drawer.locator(`[data-inbox-row="${high}"]`);
      await expect(drawerHigh).toHaveAttribute("data-inbox-group", project);
      await expect(drawer.locator(`[data-inbox-row="${low}"]`)).toHaveCount(0);
      await expect(page).toHaveURL(agentsAddress);
      await displayChoice(await openDisplayMenu(page, "View", drawer), "Group by", "priority").click();
      await expect(drawerHigh).toHaveAttribute("data-inbox-group", "P0");
      await shutDisplayMenu(page, drawer);
      await drawer.getByRole("button", { exact: true, name: "Close" }).click();
      await page.goto("/");
      await expect(inboxRow(page, high)).toHaveAttribute("data-inbox-group", "P0");
      await pickView(page, "Group by", "project");
      await expectRemembered(page, high, low);

      if (width === 390) {
        const filters = await openFilterFields(page);
        const chips = filters.getByRole("button", { name: /^Remove .* filter$/ });
        await expect(chips).toHaveCount(2);
        await chips.first().click();
        await expect(chips).toHaveCount(1);
        await chips.first().click();
        await expect(chips).toHaveCount(0);
        await page.keyboard.press("Escape");
        await hidePhoneOptions(page);
        await expect.poll(() => view(page)).toEqual(cleared);
      } else {
        await page.goto("/?urgency=low");
        await expect(inboxRow(page, low)).toBeVisible();
        await (await barAction(page, "Clear filters")).click();
        await expect.poll(() => view(page)).toEqual({ ...cleared, group: "priority", sort: "newest" });
        await expect.poll(() => drawnIds(page)).toEqual([low, high]);
      }
      await switchLogin(page, "bob", "/");
      await expect.poll(() => view(page)).toEqual({ ...cleared, group: "none", sort: null });
      await switchLogin(page, "alice", "/");
      await expect.poll(() => view(page)).toEqual(cleared);
      await expect(inboxRow(page, high)).toHaveAttribute("data-inbox-group", project);
      await expect.poll(() => drawnIds(page)).toEqual([high, low]);
    } finally {
      await context.close();
    }
  });
}
