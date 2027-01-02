perf(dispatch): the state of an agent looks for the person's row once for each of their conversations

The statement looked into user_threads for each reply of an agent, also in conversations of other people. For a person with 4,000 replies in two conversations, a page of marks took 12 ms longer than before the rows moved, and for a person with 412 agents that many people use, the state of their agents took 6 ms longer.

A page now keeps the replies to the person's own posts first. One look for each conversation follows, and its rows join the replies. Postgres expects one reply here and would run a left join as a loop, so the join is a full one: each of its rows has a reply.

INFRA-10516

Omp-Session: 01a2d4f8-22db-729e-ae87-f78dd9d1dcfa
Legion-Role: implementer
