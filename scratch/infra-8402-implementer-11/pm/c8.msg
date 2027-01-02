fix(proof-editor): keep a paragraph whose mark edge has no reference as it was

A control character has no character reference, so a mark beside it can stay unreadable after the writer moved its spaces. The writer now leaves such a paragraph as the serializer writes it, instead of spelling its other edges. A letter that the serializer writes as a reference counts as one for the mark on its other side too.

Omp-Session: 01a2d4b9-dc82-7a70-a8c9-4751ed15681b
Legion-Role: implementer
