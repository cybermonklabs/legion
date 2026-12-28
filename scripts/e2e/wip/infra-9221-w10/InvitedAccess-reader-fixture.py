from hashlib import sha256
from pathlib import Path
import sys


original = Path(__file__).with_name("invited-01-group.e2e.ts")
source = original.read_bytes()
assert sha256(source).hexdigest() == "0af8da32ff398db8757461a8c97b8328b8a8a3ba2fd37a1214c8dfcd94a240e1"
fixture = source.decode()


def replace(old: str, new: str) -> None:
    global fixture
    assert fixture.count(old) == 1, old
    fixture = fixture.replace(old, new)


replace('function passkeySignIn(page: Page) {', '''async function expectProjectLists(page: Page, who: string, keys: string[]): Promise<void> {
  await expectProjects(page, keys);
  for (const [limit, offset] of [[50, 0], [1, 0], [1, 1]]) {
    const response = await page.request.get(`/api/v2/projects?limit=${limit}&offset=${offset}&include=default_assignee`, { maxRedirects: 0 });
    expect(response.status(), `${who}: project page ${limit}/${offset}`).toBe(200);
    const body = await response.json();
    expect(body).toMatchObject({ total: keys.length, limit, offset });
    expect(body.items.map(({ key }: { key: string }) => key)).toEqual(keys.slice(offset, offset + limit));
    if (who.startsWith("restricted")) expect(JSON.stringify(body)).not.toMatch(/OTHER|Other work/);
  }
  console.log("READER_PROJECTS", who, JSON.stringify(keys));
}

function projectLinks(page: Page) {
  return page.getByRole("navigation", { name: "Navigation", exact: true }).locator('a[href^="/projects/"]');
}

function passkeySignIn(page: Page) {''')
replace('      await expectProjects(adminPage, [otherProject.key, invitedProject.key]);\n      console.log("ADMIN_CONTROL', '''      const switchRows = "select count(*) from public.row_security_switch where turned_on_at is not null and seen_at is not null";
      expect(await sqlAt(database, [switchRows])).toBe("0");
      await sqlAt(database, [
        "update public.row_security_switch set turned_on_at = clock_timestamp(), seen_at = null",
        "update public.row_security_switch set seen_at = clock_timestamp()",
      ]);
      expect(await sqlAt(database, [switchRows])).toBe("1");
      const noViewer = await sqlAt(database, ["begin; set local role dispatch_app; select current_user, count(*) from projects; rollback"]);
      expect(noViewer.split("\\n")).toContain("dispatch_app|0");
      await expectProjectLists(adminPage, "admin-before", [otherProject.key, invitedProject.key]);
      console.log("ADMIN_CONTROL''')
replace('''        for (const api of ["/api/v1/projects", "/api/v2/projects"]) {
          const held = await outsiderPage.request.get(api, {maxRedirects:0});
          console.log("HELD_PROJECTS",round,api,held.status());
          expect(held.status()).toBe(403);
        }
        const links = outsiderPage.getByRole("navigation",{name:"Navigation",exact:true}).locator('a[href^="/projects/"]');
        await expect(links).toHaveCount(0);''', '''        await expectProjectLists(outsiderPage, `restricted-${round}`, [invitedProject.key]);
        await expect(projectLinks(outsiderPage)).toHaveCount(1);
        await expect(projectLinks(outsiderPage)).toHaveAttribute("href", `/projects/${invitedProject.key}`);''')
replace('      await outsiderContext.clearCookies();', '''      await expectProjectLists(outsiderPage, "restricted-after-removal", []);
      await outsiderPage.reload();
      await expect(outsiderPage.getByRole("link", { name: outsider, exact: true })).toBeVisible();
      await expect(projectLinks(outsiderPage)).toHaveCount(0);
      await expectProjectLists(adminPage, "admin-after-removal", [otherProject.key, invitedProject.key]);
      await outsiderContext.clearCookies();''')
replace('      console.log("GROUP_REMOVED', '''      for (const path of ["/api/v1/projects", "/api/v2/projects"]) {
        expect((await prior.request.get(path, { maxRedirects: 0 })).status()).toBe(401);
      }
      console.log("GROUP_REMOVED''')

sys.stdout.write(fixture)
