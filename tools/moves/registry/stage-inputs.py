#!/usr/bin/env python3
"""Stage the selected registry comparison from the current checkout, before Bazel runs."""

import argparse
import os
import subprocess
import tarfile
import tempfile
from pathlib import Path


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("base", help="full commit ID of the change base")
    parser.add_argument("head", help="full commit ID of the selected head")
    parser.add_argument("mode", choices=("head", "merged-range"))
    parser.add_argument("archive", type=Path, help="output .tar file")
    args = parser.parse_args()
    if not args.base:
        parser.error("a base is required; a no-base run needs no archive")

    source = Path(__file__).resolve().parents[1] / "internal/registryinputs/main.go"
    env = dict(
        os.environ,
        LEGION_BASE_SHA=args.base,
        REGISTRY_HEAD_SHA=args.head,
        REGISTRY_MODE=args.mode,
        CGO_ENABLED="0",
        GOARCH="",
        GOENV="off",
        GOEXPERIMENT="",
        GOFLAGS="",
        GOOS="",
        GOPROXY="off",
        GOSUMDB="off",
        GOTOOLCHAIN="local",
        GOWORK="off",
    )
    env.pop("CI_COMPARISON_KIND", None)
    args.archive.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=args.archive.parent) as temporary:
        staged = Path(temporary)
        subprocess.run(["go", "run", source, Path.cwd(), staged], env=env, check=True)
        files = [staged / name for name in ("snapshot.json", "comparison.json", "trees.pack")]
        files.extend(sorted(staged.glob("modules/*/go.sum")))
        archive = staged / "registry-inputs.tar"
        with tarfile.open(archive, "w") as tar:
            for file in files:
                with file.open("rb") as content:
                    info = tarfile.TarInfo(file.relative_to(staged).as_posix())
                    info.size = file.stat().st_size
                    info.mode = 0o644
                    tar.addfile(info, content)
        archive.replace(args.archive)


if __name__ == "__main__":
    main()
