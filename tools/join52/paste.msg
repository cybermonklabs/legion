Keep a document under its limit when two processes take pastes at one moment (INFRA-7364)

Each process judges a paste by the text that it holds. Before it stores an
edit that adds more than 1,024 bytes, it now reads the rows that other
processes stored first. Where the text then passes the limit, the room
starts again without the paste, and its page's next send is judged against
the whole text.

Omp-Session: 01a2c09a-68b8-71e6-b718-24508eef5626
Legion-Role: implementer
