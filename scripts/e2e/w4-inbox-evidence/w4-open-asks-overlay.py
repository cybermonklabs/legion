import pathlib
import subprocess
import sys

tree = '677af33705b561c138ab1381cba294485c309a25'
path = 'packages/dispatch/e2e/project.stub.e2e.ts'
file = subprocess.check_output(['git', 'show', f'{tree}:{path}'], text=True)
anchor = '''    await expect(page.getByRole("link", { name: `Artifact · ${scene.issue}` })).toHaveAttribute(
      "href",
      new RegExp(`^/issues/${scene.issue}/artifacts/source-doc#b-`)
    );'''
extension = anchor + '''
    const asksResponse = page.waitForResponse((response) => {
      const url = new URL(response.url());
      return response.request().method() === "GET" &&
        url.pathname === `/api/v1/issues/${scene.issue}/asks` && url.search === "?state=open";
    });
    await page.goto(`/issues/${scene.issue}/artifacts`);
    await page.getByRole("tab", { name: "Dashboard", exact: true }).click();
    expect((await asksResponse).status()).toBe(200);'''
if file.count(anchor) != 1:
    raise SystemExit('Expected exactly one Artifacts journey anchor')
pathlib.Path(sys.argv[1]).write_text(file.replace(anchor, extension))
