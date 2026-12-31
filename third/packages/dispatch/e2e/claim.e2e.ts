/** @stack real a claim is taken, refused and released by the server, and the page reads back what
 *  it decided */
import { setLiveSessions } from "./agents";
import { claimIssue, createIssue, createProject, getIssue, mintAgentToken } from "./api";
import { expect, test } from "./test";
import { asUser } from "./users";

test("a long holder name never widens the issue page", async ({ browser }, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Claimed by a long name" });
  const token = await mintAgentToken("claim-e2e", "alice");
  const holder = "Implementer whose session title runs on and on and on".padEnd(120, "!");
  await setLiveSessions([{ session_id: "claim-e2e-session", title: holder }]);
  await claimIssue(issue.key, {
    actor: { id: "claim-e2e-session", kind: "session", origin: { session_title: holder } },
    as: "agent",
    token,
  });

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    for (const { width, height } of [
      { height: 844, width: 390 },
      { height: 900, width: 1280 },
    ]) {
      await page.setViewportSize({ height, width });
      await page.goto(`/issues/${issue.key}`);
      const chip = page.getByTestId("issue-claim");
      await expect(chip).toBeVisible();
      await expect(chip).toHaveAttribute("title", /Claimed by Implementer whose session/);
      const pageWidths = await page.evaluate(() => ({
        clientWidth: document.documentElement.clientWidth,
        scrollWidth: document.documentElement.scrollWidth,
      }));
      expect(pageWidths.scrollWidth).toBe(pageWidths.clientWidth);
      expect(pageWidths.clientWidth).toBeLessThanOrEqual(width);
      expect(await chip.evaluate((element) => getComputedStyle(element).flexShrink)).toBe("1");
      const shot = testInfo.outputPath(`claim-long-holder-${width}.png`);
      await page.screenshot({ path: shot });
      await testInfo.attach(`long holder name (${width}px)`, {
        contentType: "image/png",
        path: shot,
      });
    }
  } finally {
    await context.close();
  }
});

test("Release beside the claim on today's issue header frees the issue", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Claimed, then released" });
  const token = await mintAgentToken("claim-e2e", "alice");
  await setLiveSessions([{ session_id: "claim-e2e-session", title: "Implementer" }]);
  await claimIssue(issue.key, {
    actor: { id: "claim-e2e-session", kind: "session", origin: { session_title: "Implementer" } },
    as: "agent",
    token,
  });

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto(`/issues/${issue.key}`);
    const attention = page.getByTestId("issue-attention");
    const chip = attention.getByTestId("issue-claim");
    const release = attention.getByRole("button", { name: `Release the claim on ${issue.key}` });
    await expect(chip).toBeVisible();
    await expect(release).toBeVisible();
    const [chipBox, releaseBox] = await Promise.all([chip.boundingBox(), release.boundingBox()]);
    expect(
      Math.abs(
        (chipBox?.y ?? 0) +
          (chipBox?.height ?? 0) / 2 -
          (releaseBox?.y ?? 0) -
          (releaseBox?.height ?? 0) / 2
      )
    ).toBeLessThan(4);

    await release.click();
    await expect.poll(async () => (await getIssue(issue.key)).claim).toBeNull();
    await expect(chip).toHaveCount(0);
    await expect(release).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a cold issue load, and a release the page and the server both show
test("on a touch screen 1440 px wide, a tap just under Release releases the claim and leaves the issue open", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Claimed" });
  const token = await mintAgentToken("claim-e2e", "alice");
  await setLiveSessions([{ session_id: "claim-e2e-session", title: "Implementer" }]);
  await claimIssue(issue.key, {
    actor: { id: "claim-e2e-session", kind: "session", origin: { session_title: "Implementer" } },
    as: "agent",
    token,
  });

  const context = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 900, width: 1440 },
  });
  const page = await context.newPage();
  try {
    await page.goto(`/issues/${issue.key}`);
    const release = page.getByRole("button", { name: `Release the claim on ${issue.key}` });
    await expect(release).toBeVisible();
    const above = await release.boundingBox();
    const below = await page.getByRole("button", { name: "Close issue" }).boundingBox();
    if (above === null || below === null) throw new Error("a button of the header is not drawn");
    const left = Math.max(above.x, below.x);
    const right = Math.min(above.x + above.width, below.x + below.width);
    expect(right, "Release stands over Close issue").toBeGreaterThan(left);

    await page.touchscreen.tap((left + right) / 2, above.y + above.height + 6);
    await expect(release).toHaveCount(0);
    expect(await getIssue(issue.key)).toMatchObject({ claim: null, status: issue.status });
  } finally {
    await context.close();
  }
});
