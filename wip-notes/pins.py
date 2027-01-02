# pins.py <root> <commit>: both pins and the test's own copy, from whatever they are now. One commit, to be taken out again for F.
import re, sys
root, commit = sys.argv[1:3]
assert re.fullmatch("[0-9a-f]{40}", commit), "give the full commit"
p, t = f"{root}/packages/envoy/scripts/dispatch-build-pins.txt", f"{root}/packages/envoy/cmd/dispatch/twobuild_step_test.go"
pins, test = open(p).read(), open(t).read()
for name in ("ROLLBACK_FLOOR_COMMIT", "PREVIOUS_RELEASE_COMMIT"):
    pins, n = re.subn(rf"(?m)^{name}=[0-9a-f]{{40}}$", f"{name}={commit}", pins); assert n == 1, (name, n)
test, n = re.subn(r'(?m)^const rollbackFloorRelease = "[0-9a-f]{40}"$', f'const rollbackFloorRelease = "{commit}"', test); assert n == 1, ("rollbackFloorRelease", n)
open(p, "w").write(pins); open(t, "w").write(test)
