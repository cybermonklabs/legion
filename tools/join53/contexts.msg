Move the context marks out of websocket.go (INFRA-7364)

The file passed 1,000 lines. The marks that a context carries for a load,
a closing room and a comment's anchor move to a file of their own,
unchanged.

Omp-Session: 01a2c09a-68b8-71e6-b718-24508eef5626
Legion-Role: implementer
