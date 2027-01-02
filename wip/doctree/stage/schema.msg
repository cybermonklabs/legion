refactor(dispatch): the two files of the document schema are a package (INFRA-8402)

pmdoc/schema holds blocks.json and block-node-types.json as bytes, and pmdoc reads
them from there. The files keep their paths; their Bazel labels are now
pmdoc/schema:blocks.json and pmdoc/schema:block-node-types.json. The build of a
server with a newer schema changes that package in the place of pmdoc.

Omp-Session: 01a2d4b7-f617-77cc-8500-b137bf0c01fe
Legion-Role: implementer
