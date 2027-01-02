"""reread_ctl.py <tree of Reread> <out>: one control for the three rules of recovery and for Reread: each check and the hook's layer taken out."""
import pathlib
import sys

TREE, OUT = map(pathlib.Path, sys.argv[1:])


def without(name, *cuts):
    text = (TREE / name).read_text()
    for start, end, new in cuts:
        assert text.count(start) == 1, (name, text.count(start), start)
        at = text.index(start)
        to = text.index(end, at) + len(end) if end else at + len(start)
        text = text[:at] + new + text[to:]
    path = OUT / name
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text)


without(
    "api/request_key_sight.go",
    ("			{\"BeforeClaim\",", "\n", ""),
    ("			{\"KeepsDecision\",", "\n", ""),
    ("		if row.Keyed().Resumes &&", "\n		}\n", ""),
    ("		if row.Reread != nil &&", "\n		}\n", ""),
    ("		if route.Hooks.Reread != nil && (", "{\n", "		if false {\n"),
)
without("api/operation_layers.go", ("	if reread := route.Hooks.Reread; reread != nil {\n", "\n	}\n", ""))
