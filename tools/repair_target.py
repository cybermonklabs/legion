# repair_target.py <folder with the two files at the head of #20252> <cases at a time>
import sys
d, width = sys.argv[1], sys.argv[2]
words = {"4": "four", "3": "three", "2": "two"}[width]
p = d + "/packages/envoy/cmd/dispatch/BUILD.bazel"; t = open(p).read()
a = '''    dict(
        cases = ["TestSettingsReachTheirReaders"],
        rule = dict(
            name = "dispatch_settings_readers_test",
            size = "small",
            timeout = "short",
            of = "dispatch_test",
            deadline = 60,
            services = ["postgres_dispatch"],
'''
assert t.count(a) == 1
t = t.replace(a, a.replace("    dict(\n        cases =", '    dict(\n        args = ["-test.parallel=%s"],\n        cases =' % width).replace('"postgres_dispatch"', '"postgres_dispatch_large"'))
open(p, "w").write(t)
p = d + "/docs/testing/bazel-test-services.md"; t = open(p).read()
a = "so eight cases at once can fill 1 GiB.\n"
assert t.count(a) == 1
t = t.replace(a, a + "So `//packages/envoy/cmd/dispatch:dispatch_settings_readers_test` runs %s cases at a time: a case keeps up to six databases to its end, so eight cases at once can fill 1 GiB.\n" % words)
open(p, "w").write(t)
