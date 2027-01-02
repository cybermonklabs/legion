Test a removal that waits in both kinds of build (INFRA-7364)

A build that records the sizes of waiting edits stores nothing for a
removal that the document already holds; one that does not record them
stores it again. Neither names the person whose page sent it.

Omp-Session: 01a2c09a-68b8-71e6-b718-24508eef5626
Legion-Role: implementer
