chore: merge main with the recipient lookups and the role holder's read into the absence change (INFRA-9354)

`Direct` also reads who holds a role. While no absence is known, that read fails as the read of one
session does.

Omp-Session: 01a2b84c-1ea4-740f-bb09-a750c10b2f4c
Legion-Role: implementer
