import os
from pathlib import Path
import subprocess
import tempfile

work = Path(__file__).resolve().parent
repo = Path(os.environ["W19_SOURCE_ROOT"])
base = 'fa855bddcfaa3d2868b0f6045f0bfb3006a4cb44'
previous = '65b49aeaa63739e43994a95061eb0fc264cbd10e'
folder = 'packages/dispatch/web/src/features/inbox/'


def git(*args, data=None, env=None):
    return subprocess.check_output(['git', *args], input=data, env=env, cwd=repo)


def replace(text, before, after):
    assert text.count(before) == 1, before
    return text.replace(before, after)


with tempfile.TemporaryDirectory(prefix='heading-scroller-', dir=work) as directory:
    env = dict(os.environ, GIT_INDEX_FILE=str(Path(directory) / 'index'))
    git('read-tree', previous, env=env)

    def read(name):
        return git('show', ':' + folder + name, env=env).decode()

    def stage(name, text):
        oid = git('hash-object', '-w', '--stdin', data=text.encode()).decode().strip()
        git('update-index', '--cacheinfo', f'100644,{oid},{folder + name}', env=env)

    name = 'reading-view-slots.tsx'
    slots = read(name)
    slots = replace(slots, 'export const CardReferenceInHead =', 'export const CompactPaneHeadingTarget = createContext<HTMLElement | null>(null);\nexport const CardReferenceInHead =')
    slots = replace(slots, '''  const slots = useContext(ReadingViewSlotsContext);
  if (slots === null) {''', '''  const slots = useContext(ReadingViewSlotsContext);
  const headingTarget = useContext(CompactPaneHeadingTarget);
  if (slots === null) {''')
    slots = replace(slots, '      {heading === undefined ? null : <header className="relative min-w-0">{heading}</header>}', '''      {heading === undefined || headingTarget === null
        ? null
        : createPortal(<header className="relative mb-3 min-w-0">{heading}</header>, headingTarget)}''')
    stage(name, slots)

    name = 'PaneDocument.tsx'
    pane = read(name)
    pane = replace(pane, 'type RefObject, useCallback, useEffect', 'type RefObject, useCallback, useContext, useEffect')
    import_end = pane.index('\n\n', pane.rindex('import ', 0, pane.index('export function PaneFrame(')))
    pane = pane[:import_end] + '\nimport { CompactPaneHeadingTarget, ReadingViewSlotsContext } from "./reading-view-slots";' + pane[import_end:]
    pane = replace(pane, '''  sectionBar?: SectionBar;
}): ReactNode {
  return (''', '''  sectionBar?: SectionBar;
}): ReactNode {
  const slots = useContext(ReadingViewSlotsContext);
  const [headingTarget, setHeadingTarget] = useState<HTMLDivElement | null>(null);
  return (''')
    pane = replace(pane, '      {head}\n      {}', '''      <CompactPaneHeadingTarget value={headingTarget}>{head}</CompactPaneHeadingTarget>
      {}''')
    pane = replace(pane, '        tabIndex={0}\n      >\n        {}', '''        tabIndex={0}
      >
        {slots === null ? null : <div ref={setHeadingTarget} />}
        {}''')
    stage(name, pane)

    name = 'Inbox.test.tsx'
    tests = read(name)
    start = tests.index('test("Inbox shows an alert when Mark all read is stopped"')
    end = tests.index('\n});', start)
    block = tests[start:end]
    block = replace(block, '''    await user.click(await screen.findByRole("button", { name: "More" }));''', '''    const header = document.querySelector<HTMLElement>("[data-inbox-header-line]");
    if (header === null) throw new Error("The Inbox header line did not render");
    await user.click(await within(header).findByRole("button", { name: "More" }));''')
    stage(name, tests[:start] + block + tests[end:])

    tree = git('write-tree', env=env).decode().strip()
    git('diff', '--cached', '--check', base, env=env)
    (work / 'heading-scroller.patch').write_bytes(git('diff', '--binary', '--cached', base, env=env))
    (work / 'heading-scroller.tree').write_text(tree + '\n')
    print(tree)
    print(git('diff', '--cached', '--stat', previous, env=env).decode(), end='')
