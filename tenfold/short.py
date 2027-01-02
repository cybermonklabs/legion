"""short.py <path of block_index_timed_test.go> <milliseconds>: each step of the server gives way for that long in every row."""
import sys
F, ms = sys.argv[1], int(sys.argv[2]); s = open(F).read()
a = "	h.service = blockIndexServiceOn(t, storetest.SecondProcess(t, h.database))\n"
assert s.count(a) == 1, s.count(a)
s = s.replace(a, a + f"""	limits := h.service.store.Pool.TurnLimits()
	limits.GiveWay = {ms} * time.Millisecond
	h.service.store.Pool.SetTurnLimitsForTest(limits)
	say("TICK each step gives way for %s", h.service.store.Pool.TurnLimits().GiveWay)
""")
open(F, "w").write(s)
