import hashlib
import json
from pathlib import Path
import sys


RUNNER_SHA256 = "509b7a522d7f2e63ac4f8ae71e3c9e0179fd04306599d50e55cf912a73c641f9"
TABLE_SHA256 = "7dcd868db3f97137b9fd006de9f768c28fbcf1dcee8b16f346d44a1703ecf4e9"


def pin_fixture(tools, local, runner):
    table = runner.with_name("pkgcache-env.json")
    table.write_text('{"env": {}}\n')
    helper = (tools / "runtime/frozen-remote-test.sh").read_text()
    for approved, fixture in ((RUNNER_SHA256, runner), (TABLE_SHA256, table)):
        assert helper.count(approved) == 1, approved
        helper = helper.replace(approved, hashlib.sha256(fixture.read_bytes()).hexdigest())
    destination = local / "runtime/frozen-remote-test.sh"
    destination.parent.mkdir(parents=True, exist_ok=True)
    destination.write_text(helper)
    return runner.parent


def check_receipt(path, runner):
    receipt = json.loads(path.read_text())
    assert receipt == {
        "schema": "frozen-remote-test/v1",
        "kind": "external-runtime-inputs",
        "runner": {"file": "legion-remote-test.sh", "sha256": hashlib.sha256(runner.read_bytes()).hexdigest()},
        "table": {
            "file": "pkgcache-env.json",
            "sha256": hashlib.sha256(runner.with_name("pkgcache-env.json").read_bytes()).hexdigest(),
            "source": "deployed /opt/legion-remote-test/pkgcache-env.json",
            "source_revision": None,
        },
    }, receipt


if __name__ == "__main__":
    print(pin_fixture(*(Path(value).resolve() for value in sys.argv[1:])))
