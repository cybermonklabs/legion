dispatch: a check is compared by what it says, not by its spelling

A joined approval held the SHA-256 of each check as the Go copy writes it,
and a result held that of the check's stored text. Another writer of the
Verification document changes both for a check that nobody edited, so the
switch to the editor's code would have ended proofs of unchanged checks.

An approval now also holds a sum of each check's tree, as
verification_words beside verification_basis. The release before this one
compares the whole basis, so the new sums stay outside it. An approval
without them is compared as before. A result's text is compared by its tree
where the bytes differ.

The places and texts of checks and blocks come from the stored bytes. A
callout in a list keeps its place when a newly installed block schema would
write it otherwise; before, the parse for footnotes lost it.

The other strict readers of stored text take the chosen codec too. Where it
gives no answer, they answer that and store nothing.

Omp-Session: 01a2d4b9-dc82-7a70-a8c9-4751ed15681b
Legion-Role: implementer
