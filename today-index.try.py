"""Today's statement, which may not scan a whole table. It changes no line of it."""
ROWS = [85, 31, 61, 24, 86, 104, 96, 60, 35, 109]
SETTINGS = ["set local enable_seqscan = off"]


def change(which, sql, row):
    return sql
