import os
from pathlib import Path
import subprocess
import tarfile
import tempfile

work = Path(__file__).resolve().parent
root = Path(os.environ["W19_SOURCE_ROOT"])
base = 'fa855bddcfaa3d2868b0f6045f0bfb3006a4cb44'
paired_tree = 'a439864109d3ec65a68420b8d0c45151709028a8'
folder = 'packages/dispatch/web/src/features/inbox/'
spec = 'packages/dispatch/e2e/inbox-threads.e2e.ts'


def git(*args, data=None, env=None):
    return subprocess.check_output(['git', *args], cwd=root, input=data, env=env)


def replace_one(text, old, new):
    assert text.count(old) == 1, old
    return text.replace(old, new)


with tarfile.open(work / 'heading-contract-results.tar.gz') as archive:
    fixtures = archive.extractfile('heading-contract-results/response-fixtures.patch').read()

with tempfile.TemporaryDirectory(prefix='heading-next-', dir=work) as directory:
    env = dict(os.environ, GIT_INDEX_FILE=str(Path(directory) / 'index'))
    git('read-tree', base, env=env)
    git('apply', '--cached', str(work / 'heading-current.patch'), env=env)
    git('apply', '--cached', '-', data=fixtures, env=env)
    assert git('write-tree', env=env).decode().strip() == paired_tree

    def read(path):
        return git('show', f':{path}', env=env).decode()

    def stage(path, content):
        blob = git('hash-object', '-w', '--stdin', data=content.encode()).decode().strip()
        git('update-index', '--add', '--cacheinfo', f'100644,{blob},{path}', env=env)

    stage(spec, (work / 'inbox-threads.e2e.ts').read_text())
    path = folder + 'reading-view-slots.tsx'
    slots, heading = read(path).split('\nexport function CardHeading(', maxsplit=1)
    imports = [
        'import type { AskUrgency, InboxThreadType } from "../../api/types";\n',
        'import { PriorityErrorTarget } from "../../components/list/priority";\n',
        'import { StatusGlyph } from "../../components/list/status";\n',
        'import { UrgencyBadge } from "../../components/list/urgency";\n',
        'import { RowKindIcon } from "./RowMarks";\n',
    ]
    for row in imports:
        slots = replace_one(slots, row, '')
    slots = replace_one(slots, 'useContext, useState', 'useContext')
    stage(path, slots)
    stage(folder + 'CardHeading.tsx', 'import { type ReactNode, useState } from "react";\n\n' + ''.join(imports) + '\nexport function CardHeading(' + heading)
    path = folder + 'Inbox.tsx'
    text = replace_one(read(path), 'PHONE_VIEWPORT_QUERY, READING_PANE_QUERY, useMediaQuery', 'PHONE_VIEWPORT_QUERY, useMediaQuery')
    text = replace_one(text, 'import { CardHeading, CardReferenceInHead } from "./reading-view-slots";', 'import { CardHeading } from "./CardHeading";\nimport { CardReferenceInHead } from "./reading-view-slots";')
    stage(path, text)
    path = folder + 'ReadingPaneHead.tsx'
    stage(path, replace_one(read(path), 'import { CardHeading, PaneHead, ReadingViewSlotsContext } from "./reading-view-slots";', 'import { CardHeading } from "./CardHeading";\nimport { PaneHead, ReadingViewSlotsContext } from "./reading-view-slots";'))
    path = folder + 'ThreadRowCard.tsx'
    stage(path, replace_one(read(path), 'import { CardHeading } from "./reading-view-slots";', 'import { CardHeading } from "./CardHeading";'))
    path = folder + 'CardReferenceMenu.tsx'
    stage(path, replace_one(read(path), '        }\n      }}\n    >\n      <IconButton', '        }\n      }}\n      role="group"\n    >\n      <IconButton'))

    tree = git('write-tree', env=env).decode().strip()
    patch = git('diff', '--cached', '--binary', base, env=env)
    git('diff', '--cached', '--check', base, env=env)
    (work / 'heading-next.patch').write_bytes(patch)
    (work / 'heading-next.tree').write_text(tree + '\n')
    print(tree)
    print(git('diff', '--cached', '--stat', base, env=env).decode(), end='')
