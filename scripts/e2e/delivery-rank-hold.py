"""Install the same window hold used by the manual proof in an archived evaluator."""

from pathlib import Path
import sys


def replace_once(text, before, after):
    if text.count(before) != 1:
        raise ValueError(f"delivery-rank hold needs exactly one {before!r}")
    return text.replace(before, after)


evaluator, hook = map(Path, sys.argv[1:])
original = evaluator.read_text()
imports = replace_once(original, "import (\n", 'import (\n\t"os"\n\t"path/filepath"\n')
anchor = "\tverdicts := evaluation.Heads\n"
patched = replace_once(imports, anchor, anchor + "\tdeliveryRankWindowHold(verdicts)\n")
evaluator.write_text(patched + "\n" + hook.read_text())
