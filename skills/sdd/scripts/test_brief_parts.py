"""Checks of the Legion parts that brief-parts.sh fetches and keeps in a worker brief."""

import json
import os
import subprocess
from collections.abc import Callable
from pathlib import Path

import pytest

SCRIPT = Path(__file__).with_name("brief-parts.sh")
APPROVE = " <!-- review_on_github: approve -->"
COMMENT = " <!-- review_on_github: comment -->"
LEGION_COMMIT = "a" * 40
LEGION_REPO = "cybermonklabs/legion"
ROLES_PATH = "packages/daemon/internal/prompts/roles"
REMOTE_MECHANICS = "## How you run\n\n- Text from Legion's mechanics fragment.\n"
ServeLegion = Callable[[str, str | None], subprocess.CompletedProcess[str]]


def run(tmp_path: Path, mode: str, text: str) -> subprocess.CompletedProcess[str]:
    part = tmp_path / "part.md"
    part.write_text(text)
    return subprocess.run(["bash", str(SCRIPT), mode, str(part)], capture_output=True, text=True)


def cut(tmp_path: Path, text: str) -> subprocess.CompletedProcess[str]:
    return run(tmp_path, "--cut", text)


def whole(above: str) -> str:
    return f"# Reviewer\n\n## Principles\n\n{above}\n## Working with Legion\n\n- daemon step\n"


def test_keeps_the_approve_variant_without_its_marker_and_drops_the_rest(tmp_path: Path) -> None:
    done = cut(tmp_path, whole(f"- plain\n- approve line{APPROVE}\n- comment line{COMMENT}\n"))
    assert done.returncode == 0, done.stderr
    assert done.stdout == "# Reviewer\n\n## Principles\n\n- plain\n- approve line\n\n"


@pytest.mark.parametrize(
    ("text", "why"),
    [
        ("# Reviewer\n\n- plain\n", '0 "## Working with Legion" headings'),
        (whole("- plain\n") + "## Working with Legion\n", '2 "## Working with Legion" headings'),
        ("\n## Working with Legion\n\n- daemon step\n", "no text above"),
        (whole("- maybe line <!-- review_on_github: maybe -->\n"), "names neither approve nor comment"),
        (whole("- an <!-- aside --> in text\n"), "still holds <!--"),
    ],
)
def test_stops_on_a_role_file_it_does_not_read(tmp_path: Path, text: str, why: str) -> None:
    done = cut(tmp_path, text)
    assert done.returncode == 1
    assert done.stdout == ""
    assert why in done.stderr
    assert "role prompt unavailable" in done.stderr


def test_a_common_part_keeps_its_approve_variant_and_drops_its_comment_variant(tmp_path: Path) -> None:
    done = run(tmp_path, "--approve", f"## In every role\n\n- plain\n- approve line{APPROVE}\n- comment line{COMMENT}\n")
    assert done.returncode == 0, done.stderr
    assert done.stdout == "## In every role\n\n- plain\n- approve line\n"


def test_a_stray_comment_in_a_common_part_stops(tmp_path: Path) -> None:
    done = run(tmp_path, "--approve", "## In every role\n\n- an <!-- aside --> in text\n")
    assert done.returncode == 1
    assert done.stdout == ""
    assert "still holds <!--" in done.stderr
    assert "role prompt unavailable" in done.stderr


def test_no_local_worker_mechanics_copy() -> None:
    assert not os.path.lexists(SCRIPT.parent.parent / "references" / "worker-mechanics.md")


@pytest.fixture
def legion(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> ServeLegion:
    # Only replace the network boundary. Unknown URLs return 404, including a wrong commit.
    curl = tmp_path / "curl"
    _ = curl.write_text("""#!/usr/bin/env bash
fixture="${0%/*}/${6#https://}"
if [[ -f "$fixture" ]]; then
  cat "$fixture" > "$3"
  printf 200
else
  printf 404
fi
""")
    curl.chmod(0o755)
    monkeypatch.setenv("PATH", f"{tmp_path}{os.pathsep}{os.environ['PATH']}")

    def serve(layout: str, mechanics: str | None) -> subprocess.CompletedProcess[str]:
        listing = tmp_path / f"api.github.com/repos/{LEGION_REPO}/contents/{ROLES_PATH}?ref={LEGION_COMMIT}"
        listing.parent.mkdir(parents=True)
        raw = tmp_path / f"raw.githubusercontent.com/{LEGION_REPO}/{LEGION_COMMIT}/{ROLES_PATH}"
        role_dir = raw / "core" if layout == "core" else raw
        role_dir.mkdir(parents=True)
        names = ["core", "mechanics"] if layout == "core" else ["common.md", "implementer.md", "mechanics"]
        listing.write_text(json.dumps([{"name": name} for name in names]))
        (role_dir / "common.md").write_text("# Common\n")
        role = "# Implementer\n"
        if layout == "whole":
            role += "\n## Working with Legion\n\n- daemon step\n"
        (role_dir / "implementer.md").write_text(role)
        if mechanics is not None:
            (raw / "mechanics").mkdir()
            (raw / "mechanics" / "interactive.md").write_text(mechanics)
        return subprocess.run(
            ["bash", str(SCRIPT), "implement", LEGION_COMMIT], capture_output=True, text=True
        )

    return serve


@pytest.mark.parametrize("layout", ["core", "whole"])
def test_appends_legion_mechanics_at_the_role_commit(legion: ServeLegion, layout: str) -> None:
    done = legion(layout, REMOTE_MECHANICS)
    assert done.returncode == 0, done.stderr
    assert done.stdout == f"# Common\n\n# Implementer\n\n{REMOTE_MECHANICS}"


@pytest.mark.parametrize(
    ("mechanics", "why"),
    [
        (None, "HTTP 404"),
        ("", "empty body"),
        ("\n\t \n", "no text for approve"),
        (f"- for comment-only projects{COMMENT}\n", "no text for approve"),
    ],
)
def test_unavailable_legion_mechanics_prints_no_brief(
    legion: ServeLegion, mechanics: str | None, why: str
) -> None:
    done = legion("core", mechanics)
    assert done.returncode == 1
    assert done.stdout == ""
    assert "mechanics/interactive.md" in done.stderr
    assert why in done.stderr
