from pathlib import Path
import os
import subprocess
import tempfile

work = Path(__file__).resolve().parent
repo = Path(os.environ["W19_SOURCE_ROOT"])
base = 'fa855bddcfaa3d2868b0f6045f0bfb3006a4cb44'
previous_tree = 'ff3bd5a622af8b8357c63e0cf4021787dc7d62e9'
folder = 'packages/dispatch/web/src/features/inbox/'
spec = 'packages/dispatch/e2e/inbox-threads.e2e.ts'


def git(*args, data=None, env=None):
    return subprocess.check_output(['git', *args], cwd=repo, input=data, env=env)


def replace(text, before, after):
    assert text.count(before) == 1, before
    return text.replace(before, after)


with tempfile.TemporaryDirectory(prefix='headline-visible-', dir=work) as directory:
    env = dict(os.environ, GIT_INDEX_FILE=str(Path(directory) / 'index'))
    git('read-tree', previous_tree, env=env)

    def read(path):
        return git('show', f':{path}', env=env).decode()

    def stage(path, text):
        blob = git('hash-object', '-w', '--stdin', data=text.encode()).decode().strip()
        git('update-index', '--cacheinfo', f'100644,{blob},{path}', env=env)

    path = folder + 'reading-view-slots.tsx'
    slots = read(path)
    start = slots.index('export function PaneHead(')
    stage(path, slots[:start] + '''export function PaneHead({
  children,
  heading,
}: {
  children: ReactNode;
  heading?: ReactNode;
}): ReactNode {
  const slots = useContext(ReadingViewSlotsContext);
  if (slots === null) {
    return (
      <header className="relative flex flex-wrap items-center gap-x-2 gap-y-1">
        {heading}
        {children}
      </header>
    );
  }
  return (
    <>
      {heading === undefined ? null : <header className="relative min-w-0">{heading}</header>}
      {slots.menu === null
        ? null
        : createPortal(
            <EnclosingPanel.Provider value={slots.holdPanels}>
              <header className="flex flex-wrap items-center gap-x-3 gap-y-2">{children}</header>
            </EnclosingPanel.Provider>,
            slots.menu
          )}
    </>
  );
}
''')
    path = folder + 'ReadingPaneHead.tsx'
    pane = read(path)
    for start_text, intro in (('    <PaneHead>\n      {}\n', '    <PaneHead\n'), ('    <PaneHead key={thread.thread_id}>\n      {}\n', '    <PaneHead\n      key={thread.thread_id}\n')):
        start = pane.index(start_text)
        first = start + len(start_text)
        last = pane.index('\n      />\n', first) + len('\n      />\n')
        heading = pane[first:last]
        assert heading.startswith('      <CardHeading')
        indented = '\n'.join('  ' + line for line in heading.rstrip('\n').split('\n'))
        pane = pane[:start] + intro + '      heading={\n' + indented + '\n      }\n    >\n' + pane[last:]
    stage(path, pane)

    test = read(spec)
    before = '''    const scope = strip ? page.locator("[data-inbox-more-menu]") : pane;
    if (strip) {
      const more = page.locator("[data-inbox-reading-bar]").getByRole("button", { name: "More", exact: true });
      await expect(more).toHaveCount(1);
      await more.click();
      const copy = scope.getByRole("button", { name: /^Copy reference / });
      await expect(copy).toHaveCount(1);
      await expect(copy).toBeVisible();
    }
    const picker = listTrigger(scope, `Priority of ${issue.key}`);
'''
    after = '''    const more = page
      .locator("[data-inbox-reading-bar]")
      .getByRole("button", { name: "More", exact: true });
    if (strip) await expect(more).toHaveAttribute("aria-expanded", "false");
    const owner = pane.getByRole("link", { name: `${issue.key} Replay budget`, exact: true });
    await expect(owner, `visible issue heading at ${width} px`).toBeVisible();
    const head = owner.locator("xpath=ancestor::header[1]");
    const picker = listTrigger(head, `Priority of ${issue.key}`);
    await expect(picker, `visible priority at ${width} px`).toBeVisible();
    await expect(head.getByRole("img", { name: "In progress", exact: true })).toBeVisible();
'''
    test = replace(test, '  const issue = await createIssue({ priority: 3, project: "CORE", title: "Replay budget" });\n', '  const issue = await createIssue({ priority: 3, project: "CORE", title: "Replay budget" });\n  await patchIssue(issue.key, { status: "in_progress" });\n')
    test = replace(test, before, after)
    test = replace(test, '    await expect(pane.getByText("Try the mirror.")).toBeVisible();\n', '''    await expect(pane.getByText("Try the mirror.")).toBeVisible();
    if (strip) {
      await expect(more).toHaveAttribute("aria-expanded", "false");
      await more.click();
      const menu = page.locator("[data-inbox-more-menu]");
      const copy = menu.getByRole("button", { name: /^Copy reference / });
      await expect(copy).toHaveCount(1);
      await expect(copy).toBeVisible();
      await expect(listTrigger(menu, `Priority of ${issue.key}`)).toHaveCount(0);
    }
''')
    test = replace(test, '''  const splitOwner = inboxPane(page).getByRole("link", { exact: true, name });
  await expectWordBoundaryTitle(splitOwner, issue.key, title);
  const stripOwner = page.locator("[data-inbox-reading-title]").getByRole("link", { exact: true, name });
  for (const width of [1024, 390]) {
    await page.setViewportSize({ height: 844, width });
    await expectWordBoundaryTitle(stripOwner, issue.key, title);
  }
''', '''  const owner = inboxPane(page).getByRole("link", { exact: true, name });
  for (const width of [1440, 1024, 390]) {
    await page.setViewportSize({ height: 844, width });
    await expectWordBoundaryTitle(owner, issue.key, title);
  }
''')
    stage(spec, test)
    tree = git('write-tree', env=env).decode().strip()
    git('diff', '--cached', '--check', base, env=env)
    (work / 'heading-visible.patch').write_bytes(git('diff', '--binary', '--cached', base, env=env))
    (work / 'heading-visible-test.patch').write_bytes(
        git('diff', '--binary', '--cached', previous_tree, '--', spec, env=env)
    )
    (work / 'heading-visible.tree').write_text(tree + '\n')
    print(tree)
    print(git('diff', '--cached', '--stat', previous_tree, env=env).decode(), end='')
