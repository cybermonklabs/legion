import hashlib
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile


tools = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else Path(__file__).resolve().parent.parent
paths = (
    "step2-m9/page/cpagefz.sh",
    "step2-m9/page/shard32.sh",
    "step2-m9/write-lag/clag/clag-body.sh",
    "step2-m9/write-lag/clag/make-clag.sh",
)
with tempfile.TemporaryDirectory() as directory:
    work = Path(directory)
    frozen = work / "frozen"
    source = work / "source"
    (frozen / "inputs").mkdir(parents=True)
    shutil.copy2(tools / "collect-inputs.sh", frozen / "collect-inputs.sh")
    for path in paths:
        target = source / path
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(tools / "inputs" / path, target)
    result = subprocess.run(["bash", str(frozen / "collect-inputs.sh"), *paths],
                            env={**os.environ, "INPUTS_SOURCE": str(source)}, text=True, capture_output=True)
    assert result.returncode == 0, result.stdout + result.stderr
    for path in paths:
        assert (frozen / "inputs" / path).read_bytes() == (source / path).read_bytes(), path
    before = {path: hashlib.sha256((frozen / "inputs" / path).read_bytes()).hexdigest() for path in (*paths, "SOURCES")}
    for path in paths:
        original = (source / path).read_text()
        (source / path).write_text("obsolete source\n")
        result = subprocess.run(["bash", str(frozen / "collect-inputs.sh"), *paths],
                                env={**os.environ, "INPUTS_SOURCE": str(source)}, text=True, capture_output=True)
        assert result.returncode != 0 and "Synchronize its active source" in result.stderr, (path, result.stdout, result.stderr)
        assert before == {name: hashlib.sha256((frozen / "inputs" / name).read_bytes()).hexdigest() for name in before}, path
        (source / path).write_text(original)
    path = "step2-m9/write-lag/clag/make-clag.sh"
    target = source / path
    original = target.read_text()
    target.write_text(original.replace('frozen_remote_test "$out.remote-test.receipt" --ref ', '"$here/../../../legion-remote-test.sh" --ref '))
    result = subprocess.run(["bash", str(frozen / "collect-inputs.sh"), *paths],
                            env={**os.environ, "INPUTS_SOURCE": str(source)}, text=True, capture_output=True)
    assert result.returncode != 0 and "Synchronize its active source" in result.stderr, result.stdout + result.stderr
    assert before == {name: hashlib.sha256((frozen / "inputs" / name).read_bytes()).hexdigest() for name in before}

print("PASS browser-collect-test: synchronized runtime sources collect byte-for-byte, obsolete or vendored-runner sources fail before copies or hashes change")
