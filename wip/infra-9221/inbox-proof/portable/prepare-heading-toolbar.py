import os
from pathlib import Path
import subprocess
import tempfile

work = Path(__file__).resolve().parent
repo = Path(os.environ["W19_SOURCE_ROOT"])
base = 'fa855bddcfaa3d2868b0f6045f0bfb3006a4cb44'
previous = '28b01cec38ed7394f5bc1f1547f8cb2f21942fe0'
folder = 'packages/dispatch/web/src/features/inbox/'


def replace(text, before, after):
    assert text.count(before) == 1, before
    return text.replace(before, after)


with tempfile.TemporaryDirectory(prefix='heading-toolbar-', dir=work) as directory:
    env = dict(os.environ, GIT_INDEX_FILE=str(Path(directory) / 'index'), GIT_NO_LAZY_FETCH='1')

    def git(*args, data=None):
        return subprocess.check_output(['git', *args], input=data, env=env, cwd=repo)

    def read(name):
        return git('show', ':' + folder + name).decode()

    def stage(name, text):
        oid = git('hash-object', '-w', '--stdin', data=text.encode()).decode().strip()
        git('update-index', '--cacheinfo', f'100644,{oid},{folder + name}')

    git('read-tree', previous)
    name = 'Inbox.test.tsx'
    tests = read(name)
    tests = replace(tests, 'import { focusableIn, focusLost, pressMadeIn }', '''import { CONTROL, controlIn } from "../../components/control-names";
import { focusableIn, focusLost, pressMadeIn }''')
    tests = replace(tests, '''    const header = document.querySelector<HTMLElement>("[data-inbox-header-line]");
    if (header === null) throw new Error("The Inbox header line did not render");
    await user.click(await within(header).findByRole("button", { name: "More" }));
    const markAll = await screen.findByRole("menuitem", { name: "Mark all read" });
    jest.useFakeTimers();
    await userOnFakeClock().click(markAll);
    await stopTheLateWrite(queryClient);

    expect(screen.getByRole("alert").textContent).toBe(MARK_ALL_STOPPED_TEXT);
  } finally {
    realClock();''', '''    const more = await waitFor(() => {
      const trigger = controlIn(document, CONTROL.moreMenu);
      if (trigger === null) throw new Error("The list's More button did not render");
      return trigger;
    });
    await user.click(more);
    const markAll = await screen.findByRole("menuitem", { name: "Mark all read" });
    jest.useFakeTimers();
    try {
      await userOnFakeClock().click(markAll);
      await stopTheLateWrite(queryClient);

      expect(screen.getByRole("alert").textContent).toBe(MARK_ALL_STOPPED_TEXT);
    } finally {
      realClock();
    }
  } finally {''')
    stage(name, tests)

    name = 'CardReferenceMenu.tsx'
    menu = read(name)
    menu = replace(menu, '''    <div
      className="inline-flex min-w-0 max-w-full items-start"''', '''    <fieldset aria-label="Card reference" className="inline-flex min-w-0 max-w-full items-start"''')
    menu = replace(menu, '      role="group"\n', '')
    menu = replace(menu, '''      </div>
    </div>
  );''', '''      </div>
    </fieldset>
  );''')
    menu = replace(menu, '''    <fieldset aria-label="Card reference" className="inline-flex min-w-0 max-w-full items-start"''', '''    <fieldset
      aria-label="Card reference"
      className="inline-flex min-w-0 max-w-full items-start"''')
    stage(name, menu)

    tree = git('write-tree').decode().strip()
    git('diff', '--cached', '--check', base)
    (work / 'heading-toolbar.patch').write_bytes(git('diff', '--binary', '--cached', base))
    (work / 'heading-toolbar.tree').write_text(tree + '\n')
    print(tree)
    print(git('diff', '--cached', '--stat', previous).decode(), end='')
