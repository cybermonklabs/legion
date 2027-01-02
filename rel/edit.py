
import pathlib, sys
root = pathlib.Path(sys.argv[1]); cases = sys.argv[2].split(',')
b = root/"packages/envoy/cmd/dispatch/BUILD.bazel"
s = b.read_text()
at = """] + [
    dict(
        cases = _LIVE_TESTS["deploys_test"],"""
assert s.count(at) == 1
part = """    dict(
        cases = CASES,
        rule = dict(
            name = "click_side_test",
            size = "large",
            timeout = "long",
            of = "dispatch_test",
            case_caps = "//bazel/casecap/fragments:packages/envoy/cmd/dispatch/click_side_test.tsv",
            data = _LIVE_DATA,
            deadline = 840,
            env = _LIVE_ENV | {"ENVOY_TEST_BINARIES": json.encode(_LIVE_BINARIES)},
            tags = [
                "cpu:2",
                "resources:memory:2400",
            ],
            tools = ["bun"],
        ),
    ),
"""
part = part.replace("CASES", "[" + ", ".join('"%s"' % c for c in cases) + "]")
b.write_text(s.replace(at, "] + [\n" + part + at))
c = root/"bazel/casecap/fragments/packages/envoy/cmd/dispatch/click_side_test.tsv"
c.write_text("\n".join(sorted('["%s"]\t600' % c for c in cases)) + "\n")
