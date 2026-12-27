"""Count what pgvector 0.8.7's HNSW vacuum repairs, for the copy measurement.

Adds counters to RepairGraph (elements checked, elements repaired, size of the deletion set) and
prints them at INFO with the index name, as `upkeep hnsw repair index=... deleting=... checked=...
repaired=...`, which cycle.py reads.  Behaviour is unchanged; with -DHNSW_BENCH the three passes
print their own durations, with -DHNSW_VACUUM_PROGRESS RepairGraph prints its progress.  Each edit
must match exactly once, so a pgvector whose vacuum moved stops the build instead of measuring a
different path.  The anchors are the same in v0.8.5 and v0.8.7.
usage: instrument.py <pgvector source dir>
"""
import sys

path = sys.argv[1] + "/src/hnswvacuum.c"
src = open(path).read()
edits = [
    ("\tBlockNumber blkno = HNSW_HEAD_BLKNO;\n\n\t/*\n\t * Wait for inserts to complete. Inserts before this point may have\n",
     "\tBlockNumber blkno = HNSW_HEAD_BLKNO;\n\tint64\t\tupkeep_checked = 0;\n\tint64\t\tupkeep_repaired = 0;\n\n\t/*\n\t * Wait for inserts to complete. Inserts before this point may have\n"),
    ("\t\t\t/* Check if any neighbors point to deleted values */\n\t\t\tif (!NeedsUpdated(vacuumstate, element))\n\t\t\t\tcontinue;\n",
     "\t\t\t/* Check if any neighbors point to deleted values */\n\t\t\tupkeep_checked++;\n\t\t\tif (!NeedsUpdated(vacuumstate, element))\n\t\t\t\tcontinue;\n\t\t\tupkeep_repaired++;\n"),
    ("#endif\n\t}\n}\n\n/*\n * Confirm graph was repaired\n */",
     "#endif\n\t}\n\n\telog(INFO, \"upkeep hnsw repair index=%s deleting=%u checked=\" INT64_FORMAT \" repaired=\" INT64_FORMAT,\n\t\t RelationGetRelationName(index), vacuumstate->deleting->members, upkeep_checked, upkeep_repaired);\n}\n\n/*\n * Confirm graph was repaired\n */"),
]
for old, new in edits:
    n = src.count(old)
    if n != 1:
        sys.exit(f"instrument: expected one match, found {n}: {old[:60]!r}")
    src = src.replace(old, new)
open(path, "w").write(src)
print("instrumented", path)
