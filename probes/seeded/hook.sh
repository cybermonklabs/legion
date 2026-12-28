#!/usr/bin/env bash
# hook.sh FILE: put fillrace.go.txt's hook into the references-published test at FILE.
exec python3 - "$1" "$(dirname "$(readlink -f "$0")")/fillrace.go.txt" << 'PYTHON'
import sys
path, hook = sys.argv[1:]
text = open(path).read()
def sub(old, new):
    global text
    assert text.count(old) == 1, (text.count(old), old)
    text = text.replace(old, new)
sub('import (\n', 'import (\n\t"context"\n\t"fmt"\n\t"time"\n')
sub('builds.startPrevious(t, nil)', 'builds.startPrevious(t, probeFill(t, builds))')
sub('\ttestwait.Until(t, "the previous keyword fill', '\tprobeRelease()\n\ttestwait.Until(t, "the previous keyword fill')
open(path, 'w').write(text + open(hook).read())
PYTHON
