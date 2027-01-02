refactor(dispatch): what reads the served schema asks one function for it (INFRA-8402)

The variable that holds the served manifest moves with the block type, and a second
variable under its old name would not follow an install. The code that stays, and
its tests, call servedManifest.

Omp-Session: 01a2d4b7-f617-77cc-8500-b137bf0c01fe
Legion-Role: implementer
