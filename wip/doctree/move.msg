refactor(dispatch): the block type and its rules are a package of their own, doctree (INFRA-8402)

Node, its marks and attributes, the facts of the editor's schema, the limits of a tree
and the encoding of a tree for the page move from pmdoc to doctree. doctree imports
neither Yjs nor the reader and writer of Markdown, and a depguard list keeps it so.

pmdoc keeps the names that its callers use as aliases, in doctree_names.go. Each moved
declaration is the same text, but for the capital letter of a name that pmdoc reads and
for the field names in literals of moved structs.

Omp-Session: 01a2d4b7-f617-77cc-8500-b137bf0c01fe
Legion-Role: implementer
