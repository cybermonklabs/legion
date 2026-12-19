import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "bazel"))
import tags_mod  # noqa: E402


def compiled():
    return tags_mod.TAGS
