import sys
from pathlib import Path

import yaml

REPO_ROOT = Path(__file__).resolve().parents[2]
sys.path[:0] = [str(Path(__file__).resolve().parent), str(REPO_ROOT / "bazel")]
import patterns  # noqa: E402
from build_tags import compiled  # noqa: E402
