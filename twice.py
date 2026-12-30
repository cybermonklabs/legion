"""twice.py: when a row of the replay may miss its number of texts and only be labelled. The one rule of replay.py, which counts, and of verdict.py, which judges."""
def counted_twice(row):
    """How many texts the row is short of only because a text that its words find is also one of those that its meaning finds, or 0.
    Its words must find all that production's found, its two parts together at least the wanted number, and no more than one text in a hundred may be missing."""
    total, words, want = row.get('total') or 0, row.get('total_by_words') or 0, row['matching']
    if row.get('status') != 200 or row.get('degraded') or not row['union_known'] or total >= want: return 0
    if words < row['by_words'] or row['words_known'] and not row['by_words'] and words: return 0
    return want - total if words + row['found_by_meaning'] >= want and (want - total) * 100 <= want else 0
