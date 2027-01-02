"""disk.py <path of block_index_timed_test.go>: each measurement also prints the blocks that Postgres read into its memory
meanwhile, and how long those reads took (track_io_timing is on)."""
import sys
F = sys.argv[1]; s = open(F).read()
def one(s, a, b):
    assert s.count(a) == 1, (a[:80], s.count(a)); return s.replace(a, b)
s = one(s, """	made.size = h.size
	runtime.GC()
""", """	made.size = h.size
	testwait.Span(t, statsReportBusy, "a backend that is at work reports its counts at most once a second")
	blocksBefore, hitsBefore, readingBefore := h.blocksRead(t)
	runtime.GC()
""")
s = one(s, """	h.measured = append(h.measured, &made)
	made.print()
""", """	h.measured = append(h.measured, &made)
	blocks, hits, reading := h.blocksRead(t)
	say("TICK %s: %d blocks of 8 kB came from outside Postgres's memory in %.0f ms, %d were there", made.name(), blocks-blocksBefore,
		reading-readingBefore, hits-hitsBefore)
	made.print()
""")
s = one(s, """func (h *lockHolds) deadlocks(t *testing.T) int64 {
""", """func (h *lockHolds) blocksRead(t *testing.T) (blocks, hits int64, milliseconds float64) {
	t.Helper()
	if err := h.database.Pool.QueryRow(context.Background(),
		`select blks_read, blks_hit, blk_read_time from pg_stat_database where datname = current_database()`).Scan(&blocks, &hits, &milliseconds); err != nil {
		t.Fatalf("read the count of blocks: %v", err)
	}
	return blocks, hits, milliseconds
}

func (h *lockHolds) deadlocks(t *testing.T) int64 {
""")
open(F, "w").write(s)
