Store a refusal in one statement, and hold a page to the limit of waiting deletions (INFRA-7364)

- A refusal of many writers' edits is stored, and their rows are cut, with
  one statement each, and no longer with three for each writer.
- The list of a document's waiting parts is read once with its newer rows.
- A page's message waits while the rows of another process are read, which
  may hold more waiting deletions than a page may leave.

Omp-Session: 01a2c09a-68b8-71e6-b718-24508eef5626
Legion-Role: implementer
