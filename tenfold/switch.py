"""switch.py <path of block_index_timed_test.go> [spent]: the timed test measures on LOCK_HOLDS_DATABASE, filled already."""
import sys
F=sys.argv[1]; s=open(F).read()
def one(s,a,b):
    assert s.count(a)==1,(a[:80],s.count(a)); return s.replace(a,b)
if "LOCK_HOLDS_DATABASE" not in s:
    s=one(s,"""// blocks, then measures how long the server's own steps hold the lock of a document's issue.
""","""// blocks, then measures how long the server's own steps hold the lock of a document's issue.
// LOCK_HOLDS_DATABASE takes the place of the copies: it names a database of the same server that holds its rows
// already, and that the test writes to.
""")
    s=one(s,"""	asked, set := os.LookupEnv("LOCK_HOLDS_COPIES")
	if !set {
""","""	asked, set := os.LookupEnv("LOCK_HOLDS_COPIES")
	_, filled := os.LookupEnv("LOCK_HOLDS_DATABASE")
	if !set && !filled {
""")
    s=one(s,"""	copies, repeats = atLeastOne("LOCK_HOLDS_COPIES", asked), lockHoldRepeats
""","""	repeats = lockHoldRepeats
	if !filled {
		copies = atLeastOne("LOCK_HOLDS_COPIES", asked)
	}
""")
    s=one(s,"""	h := &lockHolds{database: storetest.Open(t)}
""","""	h := &lockHolds{database: storetest.Open(t)}
	if copies == 0 {
		h.database = storetest.Reopened(t, h.database, func(config *pgxpool.Config) { config.ConnConfig.Database = os.Getenv("LOCK_HOLDS_DATABASE") })
	}
""")
    s=one(s,"""	h.fill(t, copies)
""","""	if copies > 0 {
		h.fill(t, copies)
	}
""")
if "spent" in sys.argv[2:]:
    s=one(s,"""	hold := m.longest()
	for _, part := range hold.LargestParts(3) {""","""	for index, hold := range m.holds {
		if hold.Held() < 1500*time.Millisecond {
			continue
		}
		for _, part := range hold.LargestParts(40) {
			say("SPENT hold %d of %d, held %s: %s between=%t %.200q", index+1, len(m.holds), rounded(hold.Held()), rounded(hold.Took(part)), part.Between, squeeze(part.Statement))
		}
	}
	hold := m.longest()
	for _, part := range hold.LargestParts(3) {""")
open(F,'w').write(s)
