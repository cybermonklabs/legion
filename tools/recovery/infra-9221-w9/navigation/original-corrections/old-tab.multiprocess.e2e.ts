import * as api from './api';
import { processPinCookie, responseAttributionHeader, webDistOf } from './harness-processes';
import { stackValue } from './harness-ports';
import { seedNavColumn } from './nav-seed';
import { startProcess, stopProcess } from './process-control';
import { sql } from './psql';
import { recordTabReloads, tabReloads } from './shell';
import { expect, type Browser, type Page, test } from './test';
import { readDist } from './two-builds-pair';
import { signIn } from './users';

const a = readDist(webDistOf('a'));
const b = readDist(webDistOf('b'));
const tooltip = /^\/assets\/TooltipPopup-[A-Za-z0-9_-]+\.js$/;
const account = /^\/assets\/AccountActions-[A-Za-z0-9_-]+\.js$/;
const entry = 'head > script[type="module"][src^="/assets/"]';
const inbox = (tab: Page) => tab.getByRole('heading', { name: 'Inbox', exact: true, level: 1 });
const attribution = responseAttributionHeader.toLowerCase();
const search = (tab: Page) => tab.getByRole('button', { name: 'Search', exact: true });
const opener = (tab: Page) => tab.getByRole('button', { name: 'Dispatch', exact: true });

async function inOldTab(
  browser: Browser,
  pattern: RegExp,
  ages: number[],
  action: (tab: Page, observe404: () => Promise<void>) => Promise<void>,
) {
  expect(a.entry).not.toBe(b.entry);
  const chunk = [...a.files.keys()].filter(path => pattern.test(path));
  expect(chunk, 'one optional chunk in outgoing build').toHaveLength(1);
  expect(b.files.has(chunk[0]), 'optional chunk withheld from survivor').toBe(false);
  await seedNavColumn(api);
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const tab = await context.newPage();
  let stopped = false;
  try {
    await context.addCookies([{ name: processPinCookie, url: api.baseUrl, value: 'a' }]);
    await signIn(context, 'alice');
    const before = await fetch(new URL(chunk[0], api.baseUrl), {
      headers: { 'X-Dispatch-E2E-Process': 'a' },
    });
    expect(before.status).toBe(200);
    expect(JSON.parse(before.headers.get(responseAttributionHeader) ?? '{}')).toMatchObject({ process: 'a' });
    await before.arrayBuffer();
    const early: string[] = [];
    tab.on('request', request => {
      const path = new URL(request.url()).pathname;
      if (path === chunk[0]) early.push(path);
    });
    const opened = await tab.goto('/');
    expect(JSON.parse(opened?.headers()[attribution] ?? '{}')).toMatchObject({ process: 'a' });
    await expect(inbox(tab)).toBeVisible();
    await expect(tab.locator(entry)).toHaveAttribute('src', a.entry);
    await tab.waitForLoadState('networkidle');
    expect(early, 'the old tab has started and has yet to request the optional chunk').toEqual([]);
    const reloads = await recordTabReloads(tab, ages);
    let documents = 0;
    const pageErrors: string[] = [];
    tab.on('pageerror', error => pageErrors.push(error.message));
    tab.on('request', request => {
      if (request.isNavigationRequest() && request.frame() === tab.mainFrame()) documents++;
    });
    await stopProcess('a');
    stopped = true;
    const testDatabase = stackValue(process.env, 'DATABASE_URL');
    if (process.env.PLAYWRIGHT_BASE_URL || !testDatabase || !['127.0.0.1', 'localhost'].includes(new URL(testDatabase).hostname)) {
      throw new Error('The missing asset fixture requires this job’s loopback test database');
    }
    const key = chunk[0].slice(1);
    const paths = `path IN ('${key}', '${key}.br', '${key}.gz')`;
    const readRetained = `SELECT path FROM dashboard_assets WHERE ${paths} ORDER BY path`;
    const retained = (await sql(readRetained)).split('\n').filter(Boolean);
    expect(retained, 'the outgoing build published the selected asset').toContain(key);
    await sql(
      'BEGIN',
      `DELETE FROM dashboard_build_assets WHERE ${paths}`,
      `DELETE FROM dashboard_assets WHERE ${paths}`,
      'COMMIT',
    );
    expect(await sql(readRetained), 'only the selected asset and its compressed copies are absent').toBe('');
    console.log('OLD_TAB_RETENTION_FAULT', JSON.stringify(retained));
    const survivor = await fetch(new URL('/', api.baseUrl));
    expect(survivor.status).toBe(200);
    expect(JSON.parse(survivor.headers.get(responseAttributionHeader) ?? '{}')).toMatchObject({ process: 'b' });
    expect(await survivor.text()).toContain(`src="${b.entry}"`);
    let seen = false;
    const failed = tab.waitForResponse(response => new URL(response.url()).pathname === chunk[0]);
    await action(tab, async () => {
      const response = await failed;
      expect(response.status()).toBe(404);
      expect(JSON.parse(response.headers()[attribution] ?? '{}')).toMatchObject({ process: 'b' });
      seen = true;
      await tab.evaluate(() => {
        const { promise, resolve } = Promise.withResolvers<void>();
        requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
        return promise;
      });
      await expect(tab.locator(entry)).toHaveAttribute('src', a.entry);
      expect(await tabReloads(tab)).toEqual(reloads);
      expect(documents, 'the old document did not reload').toBe(0);
      expect(pageErrors, 'the old document had no uncaught errors').toEqual([]);
      console.log('OLD_TAB_404', chunk[0], a.entry, b.entry, JSON.stringify(ages));
    });
    expect(seen, 'one real missing asset response observed').toBe(true);
    expect(early, 'exactly one browser request for the selected optional asset').toHaveLength(1);
    const serverResponse = await fetch((await failed).url(), {
      headers: { 'X-Dispatch-E2E-Process': 'b' },
    });
    expect(serverResponse.status).toBe(404);
    expect(JSON.parse(serverResponse.headers.get(responseAttributionHeader) ?? '{}')).toMatchObject({ process: 'b' });
    expect(await serverResponse.json()).toMatchObject({ code: 'STATIC_NOT_FOUND' });
    console.log('OLD_TAB_HTTP_BODY', chunk[0], 'b', 'STATIC_NOT_FOUND');
  } finally {
    await context.close();
    if (stopped) await startProcess('a');
  }
}

for (const input of ['keyboard', 'pointer'] as const) {
  for (const ages of [[], [3, 2, 1]]) {
    test(`old tab tooltip ${input} with ${ages.length} prior reloads`, async ({ browser }) => {
      await inOldTab(browser, tooltip, ages, async (tab, observe404) => {
        if (input === 'keyboard') await opener(tab).press('Tab');
        else await search(tab).hover();
        await observe404();
        await expect(search(tab)).toBeVisible();
        if (input === 'keyboard') await expect(search(tab)).toBeFocused();
        await expect(tab.getByRole('tooltip')).toHaveCount(0);
        expect(await search(tab).getAttribute('aria-describedby')).toBeNull();
        await tab.keyboard.press('Escape');
        await expect(inbox(tab)).toBeVisible();
        await tab.getByRole('navigation', { name: 'Navigation' }).getByRole('link', { name: /^Agents/ }).click();
        await expect(tab).toHaveURL(/\/agents$/);
        await expect(tab.getByRole('heading', { name: 'Agents', exact: true, level: 1 })).toBeVisible();
      });
    });
  }
}

test('old tab offers retained Sign out after the account module 404', async ({ browser }) => {
  await inOldTab(browser, account, [], async (tab, observe404) => {
    await opener(tab).press('Enter');
    await observe404();
    const signOut = tab.getByRole('button', { name: 'Sign out', exact: true });
    await expect(signOut).toBeFocused();
    await expect(inbox(tab)).toBeVisible();
    const response = tab.waitForResponse(result => result.request().method() === 'POST' && new URL(result.url()).pathname === '/auth/logout');
    await signOut.press('Enter');
    expect((await response).ok()).toBe(true);
    await expect(tab.getByRole('link', { name: 'Sign in with Google' })).toBeVisible();
  });
});
