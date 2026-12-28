/** @stack real The browser uses Dispatch's seeded people, Inbox read, and live events. */
import { createComment, createIssue, createProject } from "./api";
import { compactInboxLink, inboxCountText, replyRowId, sidebarInbox } from "./inbox-threads";
import { expect, test } from "./test";
import { expectLoadSettled, watchTraffic } from "./traffic";
import { asUser } from "./users";

test("the same two tabs update the desktop rail, compact header and navigation drawer", async ({ browser }, info) => {
  await createProject({ key: "CORE", name: "Core" }, { login: "carol" });
  const issue = await createIssue({ project: "CORE", title: "Rollout notes" }, { login: "alice" });
  const quiet = await createIssue({ project: "CORE", title: "A quiet page" }, { login: "carol" });
  const root = await createComment(issue.key, { body: "Is the canary green?" }, { login: "alice" });

  const context = await asUser(browser, "alice", { viewport: { height: 950, width: 1440 } });
  try {
    const desktop = await context.newPage();
    const compact = await context.newPage();
    await compact.setViewportSize({ height: 950, width: 800 });
    const desktopTraffic = watchTraffic(desktop);
    const compactTraffic = watchTraffic(compact);
    await Promise.all([desktop.goto(`/issues/${quiet.key}`), compact.goto(`/issues/${quiet.key}`)]);
    await Promise.all([expectLoadSettled(desktopTraffic), expectLoadSettled(compactTraffic)]);
    const opener = compact.getByRole("button", { name: "Open navigation" });
    const closer = compact.getByRole("button", { name: "Close navigation" });
    const desktopRail = sidebarInbox(desktop);
    const header = compactInboxLink(compact);
    const drawer = sidebarInbox(compact);
    const observed = {
      desktopRail: [] as (string | null)[],
      header: [] as (string | null)[],
      drawer: [] as (string | null)[],
    };
    const showDrawer = async () => {
      await opener.press("Enter");
      await expect(closer).toBeFocused();
    };
    const hideDrawer = async () => {
      await compact.keyboard.press("Escape");
      await expect(closer).toBeHidden();
      await expect(opener).toBeFocused();
    };

    await expect(desktopRail, "desktop rail before the write").toHaveText(inboxCountText(0));
    await expect(header, "compact header before the write").toHaveText(inboxCountText(0));
    observed.desktopRail.push(await desktopRail.textContent());
    observed.header.push(await header.textContent());
    await showDrawer();
    await expect(drawer, "navigation drawer before the write").toHaveText(inboxCountText(0));
    observed.drawer.push(await drawer.textContent());
    if (process.env.W4_STALE_COMPACT_COUNT === "1") {
      await compact.route(
        (url) => url.pathname === "/api/v2/me/inbox" && url.searchParams.get("shape") === "counts",
        (route) => route.abort()
      );
    }
    const compactDocuments: string[] = [];
    compact.on("request", (request) => {
      if (request.isNavigationRequest() && request.resourceType() === "document") {
        compactDocuments.push(new URL(request.url()).pathname);
      }
    });

    await createComment(issue.key, { body: "Green.", reply_to: root.id }, { login: "bob" });
    await expect(desktopRail, "desktop rail after the reply").toHaveText(inboxCountText(1));
    observed.desktopRail.push(await desktopRail.textContent());
    await info.attach("desktop rail rose before inspecting the compact tab", {
      body: JSON.stringify({ text: observed.desktopRail[1], issue: issue.key }),
      contentType: "application/json",
    });
    await expect(drawer, "open navigation drawer after the reply").toHaveText(inboxCountText(1));
    observed.drawer.push(await drawer.textContent());
    await hideDrawer();
    await expect(header, "compact header after the reply").toHaveText(inboxCountText(1));
    observed.header.push(await header.textContent());
    await showDrawer();

    await desktop.goto(`/?item=${encodeURIComponent(replyRowId(root.id))}`);
    await expect(desktop.getByText("Green.").first()).toBeVisible();
    await expect(desktopRail, "desktop rail after reading the reply").toHaveText(inboxCountText(0));
    await expect(drawer, "open navigation drawer after reading in the other tab").toHaveText(inboxCountText(0));
    observed.desktopRail.push(await desktopRail.textContent());
    observed.drawer.push(await drawer.textContent());
    await hideDrawer();
    await expect(header, "compact header after reading in the other tab").toHaveText(inboxCountText(0));
    observed.header.push(await header.textContent());
    expect(compactDocuments).toEqual([]);
    await info.attach("count movement", {
      body: JSON.stringify({ ...observed, compactDocuments }),
      contentType: "application/json",
    });
  } finally {
    await context.close();
  }
});
