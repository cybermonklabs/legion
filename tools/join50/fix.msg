fix(dispatch): a version names nobody for a text that was refused before it was stored (INFRA-7364)

One row can hold a heading's id and a text that waits for another edit. When
another process has refused the text, the append takes it out of the row. The
row then no longer names the writer of the text, unless what it still holds is
that person's text or removal.

Omp-Session: 01a2c09a-68b8-71e6-b718-24508eef5626
Legion-Role: implementer
