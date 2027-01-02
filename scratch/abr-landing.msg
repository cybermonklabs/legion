chore: merge main with the role holder's read and the agents list into the absence change (INFRA-9354)

`GET /api/v2/agents` lists the running agents alone again, and is back in `api/access`. So
`absence_unknown` stands beside that list, and the rows that said "unknown" of a session asked for by its
id are gone with `ids=`. `GET /api/v2/agents/states` answers for such a session.

`Direct` also reads who holds a role. While no absence is known, that read fails as the read of one
session does.

Omp-Session: 01a2b84c-1ea4-740f-bb09-a750c10b2f4c
Legion-Role: implementer
