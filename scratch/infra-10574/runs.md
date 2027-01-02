# Runs of INFRA-10574 reads

Archive of a run: gs://theorem-build-io-us-central1/results/legion/<run>/artifacts.tar.gz. report.json in it has every load.

## rows-long
run 20270102T070418Z-c54dad5f2d72-efcb
legion-rt-7555c-l6xsr
ROWS long conversation: 11362 rows, the same; old median 39471 ms, 15 of 20 by 39733 ms, new median 39455 ms; as fast
ROWS long conversation first rows: old median 732 ms, new median 729 ms
ROWS control long conversation: the new page that reads only the first page draws 428 rows where the old page draws 11362; the comparison fails
ROWS exit 0
ROWS long conversation requests old {"/api/v2/me/inbox":1,"/api/v1/credential-requests":2,"/api/v1/me/agents/state":1,"/api/v1/issues":1,"/api/v1/projects":1,"/api/v2/priorities":1,"/api/v1/issues/{key}":1,"/api/v1/me/state":1,"/api/v1/projects/LARGE/architecture-sources":1,"/api/v2/issues/{key}":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/issues/{key}/asks":2,"/api/v1/issues/{key}/comments":57,"/api/v1/issues/{key}/handoffs":1,"/api/v1/issues/{key}/events":2,"/api/v2/agents/states":2,"/api/v1/reference-reads":2,"read=/api/v1/asks/{id}":85,"/api/v1/asks/{id}":10,"/api/v1/me/replies":2,"/api/v1/comments/{id}":20,"read=/api/v1/comments/{id}":150,"/api/v1/me/threads/{id}/read":1}
ROWS long conversation requests new {"/api/v2/me/inbox":1,"/api/v1/credential-requests":2,"/api/v1/me/agents/state":1,"/api/v1/issues":1,"/api/v1/projects":1,"/api/v2/priorities":1,"/api/v1/issues/{key}":1,"/api/v1/me/state":1,"/api/v1/projects/LARGE/architecture-sources":1,"/api/v2/issues/{key}":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/issues/{key}/asks":2,"/api/v2/issues/{key}/comment-threads":57,"/api/v1/issues/{key}/handoffs":1,"/api/v1/issues/{key}/events":2,"/api/v2/agents/states":2,"/api/v2/reference-reads":3,"read=/api/v1/asks/{id}":85,"/api/v1/asks/{id}":25,"/api/v1/me/replies":2,"/api/v2/comments/{id}":40,"read=/api/v2/comments/{id}":130,"/api/v1/me/threads/{id}/read":1}

## rows-long50
run 20270102T070421Z-c54dad5f2d72-786a
legion-rt-rl5qb-5tckn
ROWS long conversation, 50 ms: 11362 rows, the same; old median 41799 ms, 15 of 20 by 42389 ms, new median 41683 ms; as fast
ROWS long conversation, 50 ms first rows: old median 1572 ms, new median 1566 ms
ROWS control long conversation, 50 ms: the new page that reads only the first page draws 428 rows where the old page draws 11362; the comparison fails
ROWS exit 0
ROWS long conversation, 50 ms requests old {"/api/v2/me/inbox":1,"/api/v1/credential-requests":2,"/api/v1/me/agents/state":1,"/api/v1/issues":1,"/api/v1/projects":1,"/api/v2/priorities":1,"/api/v1/issues/{key}":1,"/api/v1/me/state":1,"/api/v1/issues/{key}/comments":57,"/api/v1/issues/{key}/asks":2,"/api/v1/projects/LARGE/architecture-sources":1,"/api/v2/issues/{key}":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/issues/{key}/handoffs":1,"/api/v1/issues/{key}/events":2,"/api/v2/agents/states":2,"/api/v1/reference-reads":3,"read=/api/v1/asks/{id}":85,"/api/v1/asks/{id}":22,"/api/v1/me/replies":2,"/api/v1/comments/{id}":40,"read=/api/v1/comments/{id}":130,"/api/v1/me/threads/{id}/read":1}
ROWS long conversation, 50 ms requests new {"/api/v2/me/inbox":1,"/api/v1/credential-requests":2,"/api/v1/me/agents/state":1,"/api/v1/issues":1,"/api/v1/projects":1,"/api/v2/priorities":1,"/api/v1/issues/{key}":1,"/api/v1/me/state":1,"/api/v2/issues/{key}/comment-threads":57,"/api/v1/issues/{key}/asks":2,"/api/v1/projects/LARGE/architecture-sources":1,"/api/v2/issues/{key}":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/issues/{key}/handoffs":1,"/api/v1/issues/{key}/events":2,"/api/v2/agents/states":2,"/api/v2/reference-reads":2,"read=/api/v1/asks/{id}":85,"/api/v1/asks/{id}":22,"/api/v1/me/replies":2,"/api/v2/comments/{id}":40,"read=/api/v2/comments/{id}":130,"/api/v1/me/threads/{id}/read":1}

## rows-small
run 20270102T071447Z-cac0aa76003c-c5e4
legion-rt-g9cb4-6wzbh
ROWS small conversation: 103 rows, the same; old median 459 ms, 15 of 20 by 465 ms, new median 464 ms; as fast
ROWS small conversation first rows: old median 278 ms, new median 276 ms
ROWS small spec margin: 7 rows, the same; old median 313 ms, 15 of 20 by 316 ms, new median 316 ms; then old median 315 ms, 15 of 20 by 319 ms, new median 316 ms; as fast
ROWS small spec margin first rows: old median 311 ms, new median 313 ms
ROWS small threads tab: 20 rows, the same; old median 635 ms, 15 of 20 by 638 ms, new median 634 ms; as fast
ROWS small threads tab first rows: old median 635 ms, new median 634 ms
ROWS small comment link: 105 rows, the same; old median 489 ms, 15 of 20 by 498 ms, new median 496 ms; as fast
ROWS small comment link first rows: old median 277 ms, new median 281 ms
ROWS long threads tab: 20 rows, the same; old median 660 ms, 15 of 20 by 667 ms, new median 658 ms; as fast
ROWS long threads tab first rows: old median 660 ms, new median 658 ms
ROWS inbox FAILED Error: old inbox: 0 rows of 1 after 240 s, 0 requests open
ROWS small outline spec: 3 rows, the same; old median 325 ms, 15 of 20 by 331 ms, new median 319 ms; as fast
ROWS small outline spec first rows: old median 325 ms, new median 319 ms
ROWS small outline threads: 20 rows, the same; old median 346 ms, 15 of 20 by 359 ms, new median 347 ms; as fast
ROWS small outline threads first rows: old median 346 ms, new median 347 ms
ROWS small outline comment link: 55 rows, the same; old median 528 ms, 15 of 20 by 544 ms, new median 521 ms; as fast
ROWS small outline comment link first rows: old median 305 ms, new median 300 ms
ROWS long outline threads: 20 rows, the same; old median 448 ms, 15 of 20 by 461 ms, new median 446 ms; as fast
ROWS long outline threads first rows: old median 448 ms, new median 446 ms
ROWS control small conversation: the new page that reads only the first page draws 103 rows where the old page draws 103; THE COMPARISON SEES NOTHING
ROWS exit 1
ROWS small conversation requests old {"/api/v2/me/inbox":1,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues":1,"/api/v1/projects":1,"/api/v2/priorities":1,"/api/v1/issues/{key}":1,"/api/v1/me/state":1,"/api/v1/projects/PA7EA7C6C/architecture-sources":1,"/api/v2/issues/{key}":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/issues/{key}/asks":2,"/api/v1/issues/{key}/comments":2,"/api/v1/issues/{key}/handoffs":1,"/api/v1/issues/{key}/events":2,"/api/v2/agents/states":1,"/api/v1/me/replies":1,"/api/v1/reference-reads":1,"read=/api/v1/asks/{id}":1,"/api/v1/asks/{id}":1}
ROWS small conversation requests new {"/api/v2/me/inbox":1,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues":1,"/api/v1/projects":1,"/api/v2/priorities":1,"/api/v1/issues/{key}":1,"/api/v1/me/state":1,"/api/v1/projects/PA7EA7C6C/architecture-sources":1,"/api/v2/issues/{key}":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/issues/{key}/asks":2,"/api/v2/issues/{key}/comment-threads":2,"/api/v1/issues/{key}/handoffs":1,"/api/v1/issues/{key}/events":2,"/api/v2/agents/states":1,"/api/v1/me/replies":1,"/api/v2/reference-reads":1,"read=/api/v1/asks/{id}":1,"/api/v1/asks/{id}":1}
ROWS small spec margin requests old {"/api/v2/me/inbox":1,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues":1,"/api/v1/projects":1,"/api/v2/priorities":1,"/api/v1/issues/{key}":1,"/api/v1/me/state":1,"/api/v1/projects/PA7EA7C6C/architecture-sources":1,"/api/v2/issues/{key}":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/artifacts/{id}/text":1,"/api/v2/artifacts/{id}":1,"/api/v1/issues/{key}/asks":1,"/api/v1/issues/{key}/decisions":1,"/api/v1/me/documents/{id}/read":2,"/api/v1/issues/{key}/coverage":1,"/api/v1/issues/{key}/comments":1,"/api/v1/references":1,"/api/v2/agents/states":1,"/api/v1/reference-reads":1,"read=/api/v1/asks/{id}":1,"/api/v1/me/replies":1}
ROWS small spec margin requests new {"/api/v2/me/inbox":1,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues":1,"/api/v1/projects":1,"/api/v2/priorities":1,"/api/v1/issues/{key}":1,"/api/v1/me/state":1,"/api/v1/projects/PA7EA7C6C/architecture-sources":1,"/api/v2/issues/{key}":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/artifacts/{id}/text":1,"/api/v2/artifacts/{id}":1,"/api/v1/issues/{key}/asks":1,"/api/v1/issues/{key}/decisions":1,"/api/v1/me/documents/{id}/read":2,"/api/v1/issues/{key}/coverage":1,"/api/v2/issues/{key}/comment-threads":1,"/api/v1/references":1,"/api/v2/agents/states":1,"/api/v2/reference-reads":1,"read=/api/v1/asks/{id}":1,"/api/v1/me/replies":1}
ROWS small threads tab requests old {"/api/v2/me/inbox":2,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues":1,"/api/v1/projects":1,"/api/v2/priorities":1,"/api/v1/issues/{key}":1,"/api/v1/me/state":1,"/api/v1/projects/PA7EA7C6C/architecture-sources":1,"/api/v2/issues/{key}":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/me/replies":2,"/api/v1/issues/{key}/comments":1,"/api/v1/issues/{key}/asks":1,"/api/v1/issues/{key}/events":3,"/api/v1/comments/{id}":1}
ROWS small threads tab requests new {"/api/v2/me/inbox":2,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues":1,"/api/v1/projects":1,"/api/v2/priorities":1,"/api/v1/issues/{key}":1,"/api/v1/me/state":1,"/api/v1/projects/PA7EA7C6C/architecture-sources":1,"/api/v2/issues/{key}":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/me/replies":2,"/api/v2/issues/{key}/comment-threads":1,"/api/v1/issues/{key}/asks":1,"/api/v1/issues/{key}/events":3,"/api/v2/comments/{id}":1}
ROWS small comment link requests old {"/api/v2/me/inbox":1,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues":1,"/api/v1/projects":1,"/api/v2/priorities":1,"/api/v1/issues/{key}":1,"/api/v1/me/state":1,"/api/v1/comments/{id}":1,"/api/v1/projects/PA7EA7C6C/architecture-sources":1,"/api/v2/issues/{key}":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/issues/{key}/asks":2,"/api/v1/issues/{key}/comments":2,"/api/v1/issues/{key}/handoffs":1,"/api/v1/issues/{key}/events":2,"/api/v2/agents/states":2,"/api/v1/me/replies":1,"/api/v1/reference-reads":1,"read=/api/v1/asks/{id}":1,"/api/v1/asks/{id}":1,"/api/v2/known-sessions":1}
ROWS small comment link requests new {"/api/v2/me/inbox":1,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues":1,"/api/v1/projects":1,"/api/v2/priorities":1,"/api/v1/issues/{key}":1,"/api/v1/me/state":1,"/api/v2/comments/{id}":1,"/api/v1/projects/PA7EA7C6C/architecture-sources":1,"/api/v2/issues/{key}":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/issues/{key}/asks":2,"/api/v2/issues/{key}/comment-threads":2,"/api/v1/issues/{key}/handoffs":1,"/api/v1/issues/{key}/events":2,"/api/v2/agents/states":2,"/api/v1/me/replies":1,"/api/v2/reference-reads":1,"read=/api/v1/asks/{id}":1,"/api/v1/asks/{id}":1,"/api/v2/known-sessions":1}
ROWS long threads tab requests old {"/api/v2/me/inbox":2,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues":1,"/api/v1/projects":1,"/api/v2/priorities":1,"/api/v1/issues/{key}":1,"/api/v1/me/state":1,"/api/v1/projects/LARGE/architecture-sources":1,"/api/v2/issues/{key}":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/me/replies":2,"/api/v1/issues/{key}/comments":1,"/api/v1/issues/{key}/asks":1,"/api/v1/issues/{key}/events":3,"/api/v1/asks/{id}":1,"/api/v2/agents/states":2,"/api/v1/comments/{id}":2}
ROWS long threads tab requests new {"/api/v2/me/inbox":2,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues":1,"/api/v1/projects":1,"/api/v2/priorities":1,"/api/v1/issues/{key}":1,"/api/v1/me/state":1,"/api/v1/projects/LARGE/architecture-sources":1,"/api/v2/issues/{key}":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/me/replies":2,"/api/v2/issues/{key}/comment-threads":1,"/api/v1/issues/{key}/asks":1,"/api/v1/issues/{key}/events":3,"/api/v1/asks/{id}":1,"/api/v2/agents/states":2,"/api/v2/comments/{id}":2}
ROWS inbox FAILED Error: old inbox: 0 rows of 1 after 240 s, 0 requests open
ROWS small outline spec requests old {"/api/v2/me/inbox":1,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues/{key}":1,"/api/v1/issues/{key}/asks":2,"/api/v1/issues/{key}/decisions":1,"/api/v1/issues/{key}/coverage":1,"/api/v1/me/replies":1,"/api/v1/me/state":1,"/api/v1/issues/{key}/results":1,"/api/v1/issues/{key}/comments":1,"/api/v2/artifacts/{id}":1,"/api/v1/projects":1,"/api/v1/projects/PA7EA7C6C/architecture-sources":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/reference-targets":1}
ROWS small outline spec requests new {"/api/v2/me/inbox":1,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues/{key}":1,"/api/v1/issues/{key}/asks":2,"/api/v1/issues/{key}/decisions":1,"/api/v1/issues/{key}/coverage":1,"/api/v1/me/replies":1,"/api/v1/me/state":1,"/api/v1/issues/{key}/results":1,"/api/v1/issues/{key}/comments":1,"/api/v2/artifacts/{id}":1,"/api/v1/projects":1,"/api/v1/projects/PA7EA7C6C/architecture-sources":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/reference-targets":1}
ROWS small outline threads requests old {"/api/v2/me/inbox":1,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues/{key}":1,"/api/v1/issues/{key}/asks":3,"/api/v1/issues/{key}/decisions":1,"/api/v1/issues/{key}/coverage":1,"/api/v1/me/replies":1,"/api/v1/me/state":1,"/api/v1/issues/{key}/results":1,"/api/v1/issues/{key}/comments":2,"/api/v2/artifacts/{id}":1,"/api/v2/issues/{key}":1,"/api/v1/issues/{key}/events":1,"/api/v1/projects":1,"/api/v1/projects/PA7EA7C6C/architecture-sources":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/reference-targets":1,"/api/v2/agents/states":1}
ROWS small outline threads requests new {"/api/v2/me/inbox":1,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues/{key}":1,"/api/v1/issues/{key}/asks":3,"/api/v1/issues/{key}/decisions":1,"/api/v1/issues/{key}/coverage":1,"/api/v1/me/replies":1,"/api/v1/me/state":1,"/api/v1/issues/{key}/results":1,"/api/v1/issues/{key}/comments":1,"/api/v2/artifacts/{id}":1,"/api/v2/issues/{key}":1,"/api/v1/issues/{key}/events":1,"/api/v2/issues/{key}/comment-threads":1,"/api/v1/projects":1,"/api/v1/projects/PA7EA7C6C/architecture-sources":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/reference-targets":1,"/api/v2/agents/states":1}
ROWS small outline comment link requests old {"/api/v2/me/inbox":1,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues/{key}":1,"/api/v1/issues/{key}/asks":2,"/api/v1/issues/{key}/decisions":1,"/api/v1/issues/{key}/coverage":1,"/api/v1/me/replies":2,"/api/v1/me/state":1,"/api/v1/issues/{key}/results":1,"/api/v1/issues/{key}/comments":1,"/api/v2/artifacts/{id}":1,"/api/v1/issues/{key}/events":1,"/api/v1/projects":1,"/api/v1/projects/PA7EA7C6C/architecture-sources":1,"/api/v2/issues/{key}/subscribers":1,"/api/v2/agents/states":2,"/api/v1/reference-targets":1,"/api/v1/comments/{id}":1}
ROWS small outline comment link requests new {"/api/v2/me/inbox":1,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues/{key}":1,"/api/v1/issues/{key}/asks":2,"/api/v1/issues/{key}/decisions":1,"/api/v1/issues/{key}/coverage":1,"/api/v1/me/replies":2,"/api/v1/me/state":1,"/api/v1/issues/{key}/results":1,"/api/v1/issues/{key}/comments":1,"/api/v2/artifacts/{id}":1,"/api/v1/issues/{key}/events":1,"/api/v1/projects":1,"/api/v1/projects/PA7EA7C6C/architecture-sources":1,"/api/v2/issues/{key}/subscribers":1,"/api/v2/agents/states":2,"/api/v1/reference-targets":1,"/api/v2/comments/{id}":1}
ROWS long outline threads requests old {"/api/v2/me/inbox":1,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues/{key}":1,"/api/v1/issues/{key}/asks":3,"/api/v1/issues/{key}/decisions":1,"/api/v1/issues/{key}/coverage":1,"/api/v1/me/replies":1,"/api/v1/me/state":1,"/api/v1/issues/{key}/results":1,"/api/v1/issues/{key}/comments":2,"/api/v2/artifacts/{id}":1,"/api/v2/issues/{key}":1,"/api/v1/issues/{key}/events":1,"/api/v1/projects":1,"/api/v1/projects/LARGE/architecture-sources":1,"/api/v2/issues/{key}/subscribers":1,"/api/v2/agents/states":1,"/api/v1/reference-targets":93}
ROWS long outline threads requests new {"/api/v2/me/inbox":1,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues/{key}":1,"/api/v1/issues/{key}/asks":3,"/api/v1/issues/{key}/decisions":1,"/api/v1/issues/{key}/coverage":1,"/api/v1/me/replies":1,"/api/v1/me/state":1,"/api/v1/issues/{key}/results":1,"/api/v1/issues/{key}/comments":1,"/api/v2/artifacts/{id}":1,"/api/v2/issues/{key}":1,"/api/v1/issues/{key}/events":1,"/api/v2/issues/{key}/comment-threads":1,"/api/v1/projects":1,"/api/v1/projects/LARGE/architecture-sources":1,"/api/v2/issues/{key}/subscribers":1,"/api/v2/agents/states":1,"/api/v1/reference-targets":93}

## rows-inbox
run 20270102T071644Z-a293dad50f81-62f3
legion-rt-qlg6m-6xj4f
ROWS inbox thread: 81 rows, the same; old median 599 ms, 15 of 20 by 605 ms, new median 593 ms; as fast
ROWS inbox thread first rows: old median 551 ms, new median 545 ms
ROWS inbox document thread: 51 rows, the same; old median 860 ms, 15 of 20 by 868 ms, new median 858 ms; as fast
ROWS inbox document thread first rows: old median 530 ms, new median 528 ms
ROWS control inbox thread: the new page that reads only the first page draws 81 rows where the old page draws 81; THE COMPARISON SEES NOTHING
ROWS exit 0
ROWS inbox thread requests old {"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues":1,"/api/v1/projects":1,"/api/v2/priorities":1,"/api/v2/me/inbox":1,"/api/v1/issues/{key}":1,"/api/v1/comments/{id}":1,"/api/v1/me/replies":1,"/api/v2/agents/states":1}
ROWS inbox thread requests new {"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues":1,"/api/v1/projects":1,"/api/v2/priorities":1,"/api/v2/me/inbox":1,"/api/v1/issues/{key}":1,"/api/v2/comments/{id}":1,"/api/v1/me/replies":1,"/api/v2/agents/states":1}
ROWS inbox document thread requests old {"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues":1,"/api/v1/projects":1,"/api/v2/priorities":1,"/api/v2/me/inbox":1,"/api/v2/artifacts/{id}":2,"/api/v1/artifacts/{id}/text":2,"/api/v1/artifacts/{id}/asks":1,"/api/v1/comments/{id}":1,"/api/v1/me/replies":1,"/api/v2/agents/states":1}
ROWS inbox document thread requests new {"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues":1,"/api/v1/projects":1,"/api/v2/priorities":1,"/api/v2/me/inbox":1,"/api/v2/artifacts/{id}":2,"/api/v1/artifacts/{id}/text":2,"/api/v1/artifacts/{id}/asks":1,"/api/v2/comments/{id}":1,"/api/v1/me/replies":1,"/api/v2/agents/states":1}

## rows-inbox-control
run 20270102T073028Z-2506f7b1e18e-4557
legion-rt-qs5b7-ggkw8
ROWS inbox thread: 81 rows, the same; old median 632 ms, 15 of 20 by 638 ms, new median 621 ms; as fast
ROWS inbox thread first rows: old median 577 ms, new median 572 ms
ROWS control inbox thread: the new page that reads only the first page, and of one thread the first 20 replies, draws 71 rows where the old page draws 81; the comparison fails
ROWS exit 0
ROWS inbox thread requests old {"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues":1,"/api/v1/projects":1,"/api/v2/priorities":1,"/api/v2/me/inbox":1,"/api/v1/issues/{key}":1,"/api/v1/comments/{id}":1,"/api/v1/me/replies":1,"/api/v2/agents/states":1}
ROWS inbox thread requests new {"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues":1,"/api/v1/projects":1,"/api/v2/priorities":1,"/api/v2/me/inbox":1,"/api/v1/issues/{key}":1,"/api/v2/comments/{id}":1,"/api/v1/me/replies":1,"/api/v2/agents/states":1}

## rows-trial
run 20270102T064135Z-c54dad5f2d72-7e7b
legion-rt-pq9s7-948sd
ROWS long conversation: 11362 rows, the same; old median 40154 ms, 15 of 20 by 40417 ms, new median 40179 ms; as fast
ROWS long conversation first rows: old median 749 ms, new median 748 ms
ROWS long conversation, 50 ms: 11362 rows, the same; old median 41948 ms, 15 of 20 by 42234 ms, new median 42147 ms; as fast
ROWS long conversation, 50 ms first rows: old median 1575 ms, new median 1573 ms
ROWS small conversation: 103 rows, the same; old median 451 ms, 15 of 20 by 456 ms, new median 448 ms; as fast
ROWS small conversation first rows: old median 270 ms, new median 273 ms
ROWS small spec margin: 7 rows, the same; old median 308 ms, 15 of 20 by 312 ms, new median 307 ms; as fast
ROWS small spec margin first rows: old median 308 ms, new median 299 ms
ROWS small threads tab FAILED Error: old small threads tab: 0 rows of 1 after 240 s, 0 requests open
ROWS small comment link: 105 rows, the same; old median 492 ms, 15 of 20 by 501 ms, new median 494 ms; as fast
ROWS small comment link first rows: old median 277 ms, new median 271 ms
ROWS long threads tab FAILED Error: old long threads tab: 0 rows of 10 after 240 s, 0 requests open
ROWS inbox FAILED Error: old inbox: 0 rows of 1 after 240 s, 0 requests open
ROWS small outline spec: 3 rows, the same; old median 312 ms, 15 of 20 by 314 ms, new median 314 ms; then old median 315 ms, 15 of 20 by 316 ms, new median 312 ms; as fast
ROWS small outline spec first rows: old median 314 ms, new median 314 ms
ROWS small outline threads: 20 rows, the same; old median 334 ms, 15 of 20 by 340 ms, new median 333 ms; as fast
ROWS small outline threads first rows: old median 334 ms, new median 333 ms
ROWS small outline comment link: 55 rows, the same; old median 491 ms, 15 of 20 by 495 ms, new median 493 ms; as fast
ROWS small outline comment link first rows: old median 294 ms, new median 285 ms
ROWS long outline threads: 20 rows, the same; old median 442 ms, 15 of 20 by 459 ms, new median 444 ms; as fast
ROWS long outline threads first rows: old median 442 ms, new median 444 ms
ROWS control long conversation: the new page that reads only the first page draws 428 rows where the old page draws 11362; the comparison fails
ROWS exit 1
ROWS long conversation requests old {"/api/v2/me/inbox":1,"/api/v1/credential-requests":2,"/api/v1/me/agents/state":1,"/api/v1/issues":1,"/api/v1/projects":1,"/api/v2/priorities":1,"/api/v1/issues/{key}":1,"/api/v1/me/state":1,"/api/v1/projects/LARGE/architecture-sources":1,"/api/v2/issues/{key}":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/issues/{key}/asks":2,"/api/v1/issues/{key}/comments":57,"/api/v1/issues/{key}/handoffs":1,"/api/v1/issues/{key}/events":2,"/api/v2/agents/states":2,"/api/v1/reference-reads":2,"read=/api/v1/asks/{id}":85,"/api/v1/asks/{id}":22,"/api/v1/me/replies":2,"/api/v1/comments/{id}":40,"read=/api/v1/comments/{id}":130,"/api/v1/me/threads/{id}/read":1}
ROWS long conversation requests new {"/api/v2/me/inbox":1,"/api/v1/credential-requests":2,"/api/v1/me/agents/state":1,"/api/v1/issues":1,"/api/v1/projects":1,"/api/v2/priorities":1,"/api/v1/issues/{key}":1,"/api/v1/me/state":1,"/api/v1/projects/LARGE/architecture-sources":1,"/api/v2/issues/{key}":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/issues/{key}/asks":2,"/api/v2/issues/{key}/comment-threads":57,"/api/v1/issues/{key}/handoffs":1,"/api/v1/issues/{key}/events":2,"/api/v2/agents/states":2,"/api/v2/reference-reads":2,"read=/api/v1/asks/{id}":85,"/api/v1/asks/{id}":23,"/api/v1/me/replies":2,"/api/v2/comments/{id}":40,"read=/api/v2/comments/{id}":130,"/api/v1/me/threads/{id}/read":1}
ROWS long conversation, 50 ms requests old {"/api/v2/me/inbox":1,"/api/v1/credential-requests":2,"/api/v1/me/agents/state":1,"/api/v1/issues":1,"/api/v1/projects":1,"/api/v2/priorities":1,"/api/v1/issues/{key}":1,"/api/v1/me/state":1,"/api/v1/issues/{key}/comments":57,"/api/v1/issues/{key}/asks":2,"/api/v1/projects/LARGE/architecture-sources":1,"/api/v2/issues/{key}":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/issues/{key}/handoffs":1,"/api/v1/issues/{key}/events":2,"/api/v2/agents/states":2,"/api/v1/reference-reads":2,"read=/api/v1/asks/{id}":85,"/api/v1/asks/{id}":22,"/api/v1/me/replies":2,"/api/v1/comments/{id}":40,"read=/api/v1/comments/{id}":130,"/api/v1/me/threads/{id}/read":1}
ROWS long conversation, 50 ms requests new {"/api/v2/me/inbox":1,"/api/v1/credential-requests":2,"/api/v1/me/agents/state":1,"/api/v1/issues":1,"/api/v1/projects":1,"/api/v2/priorities":1,"/api/v1/issues/{key}":1,"/api/v1/me/state":1,"/api/v2/issues/{key}/comment-threads":57,"/api/v1/issues/{key}/asks":2,"/api/v1/projects/LARGE/architecture-sources":1,"/api/v2/issues/{key}":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/issues/{key}/handoffs":1,"/api/v1/issues/{key}/events":2,"/api/v2/agents/states":2,"/api/v2/reference-reads":2,"read=/api/v1/asks/{id}":85,"/api/v1/asks/{id}":20,"/api/v1/me/replies":2,"/api/v2/comments/{id}":40,"read=/api/v2/comments/{id}":130,"/api/v1/me/threads/{id}/read":1}
ROWS small conversation requests old {"/api/v2/me/inbox":1,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues":1,"/api/v1/projects":1,"/api/v2/priorities":1,"/api/v1/issues/{key}":1,"/api/v1/me/state":1,"/api/v1/projects/P845F0D7B/architecture-sources":1,"/api/v2/issues/{key}":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/issues/{key}/asks":2,"/api/v1/issues/{key}/comments":2,"/api/v1/issues/{key}/handoffs":1,"/api/v1/issues/{key}/events":2,"/api/v2/agents/states":1,"/api/v1/me/replies":1,"/api/v1/reference-reads":1,"read=/api/v1/asks/{id}":1,"/api/v1/asks/{id}":1}
ROWS small conversation requests new {"/api/v2/me/inbox":1,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues":1,"/api/v1/projects":1,"/api/v2/priorities":1,"/api/v1/issues/{key}":1,"/api/v1/me/state":1,"/api/v1/projects/P845F0D7B/architecture-sources":1,"/api/v2/issues/{key}":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/issues/{key}/asks":2,"/api/v2/issues/{key}/comment-threads":2,"/api/v1/issues/{key}/handoffs":1,"/api/v1/issues/{key}/events":2,"/api/v2/agents/states":1,"/api/v1/me/replies":1,"/api/v2/reference-reads":1,"read=/api/v1/asks/{id}":1,"/api/v1/asks/{id}":1}
ROWS small spec margin requests old {"/api/v2/me/inbox":1,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues":1,"/api/v1/projects":1,"/api/v2/priorities":1,"/api/v1/issues/{key}":1,"/api/v1/me/state":1,"/api/v1/projects/P845F0D7B/architecture-sources":1,"/api/v2/issues/{key}":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/artifacts/{id}/text":1,"/api/v2/artifacts/{id}":1,"/api/v1/issues/{key}/asks":1,"/api/v1/issues/{key}/decisions":1,"/api/v1/me/documents/{id}/read":2,"/api/v1/issues/{key}/coverage":1,"/api/v1/issues/{key}/comments":1,"/api/v1/references":1,"/api/v2/agents/states":1,"/api/v1/reference-reads":1,"read=/api/v1/asks/{id}":1,"/api/v1/me/replies":1}
ROWS small spec margin requests new {"/api/v2/me/inbox":1,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues":1,"/api/v1/projects":1,"/api/v2/priorities":1,"/api/v1/issues/{key}":1,"/api/v1/me/state":1,"/api/v1/projects/P845F0D7B/architecture-sources":1,"/api/v2/issues/{key}":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/artifacts/{id}/text":1,"/api/v2/artifacts/{id}":1,"/api/v1/issues/{key}/asks":1,"/api/v1/issues/{key}/decisions":1,"/api/v1/me/documents/{id}/read":2,"/api/v1/issues/{key}/coverage":1,"/api/v2/issues/{key}/comment-threads":1,"/api/v1/references":1,"/api/v2/agents/states":1,"/api/v2/reference-reads":1,"read=/api/v1/asks/{id}":1,"/api/v1/me/replies":1}
ROWS small threads tab FAILED Error: old small threads tab: 0 rows of 1 after 240 s, 0 requests open
ROWS small comment link requests old {"/api/v2/me/inbox":1,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues":1,"/api/v1/projects":1,"/api/v2/priorities":1,"/api/v1/issues/{key}":1,"/api/v1/me/state":1,"/api/v1/comments/{id}":1,"/api/v1/projects/P845F0D7B/architecture-sources":1,"/api/v2/issues/{key}":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/issues/{key}/asks":2,"/api/v1/issues/{key}/comments":2,"/api/v1/issues/{key}/handoffs":1,"/api/v1/issues/{key}/events":2,"/api/v2/agents/states":2,"/api/v1/me/replies":1,"/api/v1/reference-reads":1,"read=/api/v1/asks/{id}":1,"/api/v1/asks/{id}":1,"/api/v2/known-sessions":1}
ROWS small comment link requests new {"/api/v2/me/inbox":1,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues":1,"/api/v1/projects":1,"/api/v2/priorities":1,"/api/v1/issues/{key}":1,"/api/v1/me/state":1,"/api/v2/comments/{id}":1,"/api/v1/projects/P845F0D7B/architecture-sources":1,"/api/v2/issues/{key}":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/issues/{key}/asks":2,"/api/v2/issues/{key}/comment-threads":2,"/api/v1/issues/{key}/handoffs":1,"/api/v1/issues/{key}/events":2,"/api/v2/agents/states":2,"/api/v1/me/replies":1,"/api/v2/reference-reads":1,"read=/api/v1/asks/{id}":1,"/api/v1/asks/{id}":1,"/api/v2/known-sessions":1}
ROWS long threads tab FAILED Error: old long threads tab: 0 rows of 10 after 240 s, 0 requests open
ROWS inbox FAILED Error: old inbox: 0 rows of 1 after 240 s, 0 requests open
ROWS small outline spec requests old {"/api/v2/me/inbox":1,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues/{key}":1,"/api/v1/issues/{key}/asks":2,"/api/v1/issues/{key}/decisions":1,"/api/v1/issues/{key}/coverage":1,"/api/v1/me/replies":1,"/api/v1/me/state":1,"/api/v1/issues/{key}/results":1,"/api/v1/issues/{key}/comments":1,"/api/v2/artifacts/{id}":1,"/api/v1/projects":1,"/api/v1/projects/P845F0D7B/architecture-sources":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/reference-targets":1}
ROWS small outline spec requests new {"/api/v2/me/inbox":1,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues/{key}":1,"/api/v1/issues/{key}/asks":2,"/api/v1/issues/{key}/decisions":1,"/api/v1/issues/{key}/coverage":1,"/api/v1/me/replies":1,"/api/v1/me/state":1,"/api/v1/issues/{key}/results":1,"/api/v1/issues/{key}/comments":1,"/api/v2/artifacts/{id}":1,"/api/v1/projects":1,"/api/v1/projects/P845F0D7B/architecture-sources":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/reference-targets":1}
ROWS small outline threads requests old {"/api/v2/me/inbox":1,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues/{key}":1,"/api/v1/issues/{key}/asks":3,"/api/v1/issues/{key}/decisions":1,"/api/v1/issues/{key}/coverage":1,"/api/v1/me/replies":1,"/api/v1/me/state":1,"/api/v1/issues/{key}/results":1,"/api/v1/issues/{key}/comments":2,"/api/v2/artifacts/{id}":1,"/api/v2/issues/{key}":1,"/api/v1/issues/{key}/events":1,"/api/v1/projects":1,"/api/v1/projects/P845F0D7B/architecture-sources":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/reference-targets":1,"/api/v2/agents/states":1}
ROWS small outline threads requests new {"/api/v2/me/inbox":1,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues/{key}":1,"/api/v1/issues/{key}/asks":3,"/api/v1/issues/{key}/decisions":1,"/api/v1/issues/{key}/coverage":1,"/api/v1/me/replies":1,"/api/v1/me/state":1,"/api/v1/issues/{key}/results":1,"/api/v1/issues/{key}/comments":1,"/api/v2/artifacts/{id}":1,"/api/v2/issues/{key}":1,"/api/v1/issues/{key}/events":1,"/api/v2/issues/{key}/comment-threads":1,"/api/v1/projects":1,"/api/v1/projects/P845F0D7B/architecture-sources":1,"/api/v2/issues/{key}/subscribers":1,"/api/v1/reference-targets":1,"/api/v2/agents/states":1}
ROWS small outline comment link requests old {"/api/v2/me/inbox":1,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues/{key}":1,"/api/v1/issues/{key}/asks":2,"/api/v1/issues/{key}/decisions":1,"/api/v1/issues/{key}/coverage":1,"/api/v1/me/replies":2,"/api/v1/me/state":1,"/api/v1/issues/{key}/results":1,"/api/v1/issues/{key}/comments":1,"/api/v2/artifacts/{id}":1,"/api/v1/issues/{key}/events":1,"/api/v1/projects":1,"/api/v1/projects/P845F0D7B/architecture-sources":1,"/api/v2/issues/{key}/subscribers":1,"/api/v2/agents/states":2,"/api/v1/reference-targets":1,"/api/v1/comments/{id}":1}
ROWS small outline comment link requests new {"/api/v2/me/inbox":1,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues/{key}":1,"/api/v1/issues/{key}/asks":2,"/api/v1/issues/{key}/decisions":1,"/api/v1/issues/{key}/coverage":1,"/api/v1/me/replies":2,"/api/v1/me/state":1,"/api/v1/issues/{key}/results":1,"/api/v1/issues/{key}/comments":1,"/api/v2/artifacts/{id}":1,"/api/v1/issues/{key}/events":1,"/api/v1/projects":1,"/api/v1/projects/P845F0D7B/architecture-sources":1,"/api/v2/issues/{key}/subscribers":1,"/api/v2/agents/states":2,"/api/v1/reference-targets":1,"/api/v2/comments/{id}":1}
ROWS long outline threads requests old {"/api/v2/me/inbox":1,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues/{key}":1,"/api/v1/issues/{key}/asks":3,"/api/v1/issues/{key}/decisions":1,"/api/v1/issues/{key}/coverage":1,"/api/v1/me/replies":1,"/api/v1/me/state":1,"/api/v1/issues/{key}/results":1,"/api/v1/issues/{key}/comments":2,"/api/v2/artifacts/{id}":1,"/api/v2/issues/{key}":1,"/api/v1/issues/{key}/events":1,"/api/v1/projects":1,"/api/v1/projects/LARGE/architecture-sources":1,"/api/v2/issues/{key}/subscribers":1,"/api/v2/agents/states":1,"/api/v1/reference-targets":93}
ROWS long outline threads requests new {"/api/v2/me/inbox":1,"/api/v1/credential-requests":1,"/api/v1/me/agents/state":1,"/api/v1/issues/{key}":1,"/api/v1/issues/{key}/asks":3,"/api/v1/issues/{key}/decisions":1,"/api/v1/issues/{key}/coverage":1,"/api/v1/me/replies":1,"/api/v1/me/state":1,"/api/v1/issues/{key}/results":1,"/api/v1/issues/{key}/comments":1,"/api/v2/artifacts/{id}":1,"/api/v2/issues/{key}":1,"/api/v1/issues/{key}/events":1,"/api/v2/issues/{key}/comment-threads":1,"/api/v1/projects":1,"/api/v1/projects/LARGE/architecture-sources":1,"/api/v2/issues/{key}/subscribers":1,"/api/v2/agents/states":1,"/api/v1/reference-targets":93}

## head-real
run 20270102T063415Z-63eda89c1a90-034f
  ✘    5 [chromium] › e2e/ask-body-today.e2e.ts:717:1 › the first line stands above the question on every surface @phone (1.0m)
  ✘   14 [chromium] › e2e/ask-body-today.e2e.ts:717:1 › the first line stands above the question on every surface @phone (retry #1) (1.0m)
  1 failed
  7 skipped
  822 passed (36.2m)
REAL exit 1
  23 passed (6.6m)
ALONE exit 0

## control-old2
run 20270102T063439Z-63eda89c1a90-8158
  ✘   15 [chromium] › e2e/ask-body-today.e2e.ts:1279:1 › surfaces batch statement reads and defer Change reads until sending (22.0s)
  ✘   45 [chromium] › e2e/ask-card-rewrite-place.e2e.ts:2291:3 › Close gives a running decision Rewrite back to the editor in a fitting reading pane (24.7s)
  ✘   50 [chromium] › e2e/block-references.e2e.ts:72:1 › the Spec names a block without fetching the block's backlinks (9.5s)
  ✘   58 [chromium] › e2e/conversation-refresh-retention.e2e.ts:26:1 › older ask and handoff controls keep their original elements and local state while a refreshed comments page is incomplete (25.9s)
  ✘   59 [chromium] › e2e/conversation-refresh-retention.e2e.ts:123:1 › a thread omitted by a complete non-atomic refetch keeps its original Reply through the owed refetch (21.8s)
  ✘   87 [chromium] › e2e/conversation-tree-item-query.e2e.ts:113:1 › a gone comment's line under Spec, drawn after the reader opened Details and a live change took the focused parent link away, keeps the focus on 
  ✘   91 [chromium] › e2e/conversation.e2e.ts:310:1 › a decided suggestion whose thread could not be read again says so once, and its keyboard Retry keeps the focus in the Conversation (31.9s)
  ✘   92 [chromium] › e2e/conversation.e2e.ts:395:1 › a refresh of the comments that failed says so beside the old rows, and its keyboard Retry brings the new one (31.7s)
  ✘   55 [chromium] › e2e/conversation-page-boundary.e2e.ts:9:1 › a root created during the first comments read remains reachable after automatic paging (2.0m)
  ✘   57 [chromium] › e2e/conversation-page-boundary.e2e.ts:70:1 › an open thread keeps its reply's field and focus while a new root pushes it onto the next page of comments (2.0m)
  ✘  216 [chromium] › e2e/inbox-ask-card.e2e.ts:2455:5 › at 1440 px the subject of a comment with two replies stands at one place from its first drawing, while its thread's read is held, to the drawn conversation (
  ✘  217 [chromium] › e2e/inbox-ask-card.e2e.ts:2455:5 › at 1024 px the subject of a comment with two replies stands at one place from its first drawing, while its thread's read is held, to the drawn conversation (
  ✘  210 [chromium] › e2e/inbox-ask-card.e2e.ts:2394:5 › at 1440 px the thread of a comment that cannot be read shows its subject over the error, and Retry brings the conversation (38.1s)
  ✘  219 [chromium] › e2e/inbox-ask-card.e2e.ts:2455:5 › at 1440 px the subject of a comment with one reply stands at one place from its first drawing, while its thread's read is held, to the drawn conversation (19
  ✘  211 [chromium] › e2e/inbox-ask-card.e2e.ts:2394:5 › at 390 px the thread of a comment that cannot be read shows its subject over the error, and Retry brings the conversation @phone (37.8s)
  ✘  220 [chromium] › e2e/inbox-ask-card.e2e.ts:2455:5 › at 1024 px the subject of a comment with one reply stands at one place from its first drawing, while its thread's read is held, to the drawn conversation (18
  ✘  254 [chromium] › e2e/inbox-compose.e2e.ts:812:1 › the compose dialog shows where a message to each agent went (21.7s)
  ✘  256 [chromium] › e2e/inbox-compose.e2e.ts:1185:1 › a message to one agent with an issue picked is the comment that mentions it (48.6s)
  ✘  296 [chromium] › e2e/inbox-thread-pane.e2e.ts:496:1 › a drag over the words above an anchored thread, held while the thread's read lands, selects the words it passes (16.4s)
  ✘  298 [chromium] › e2e/inbox-thread-pane.e2e.ts:538:1 › the column of an anchored thread is as high while the thread is read as over its reply box (19.9s)
  ✘  284 [chromium] › e2e/inbox-layout-widths.e2e.ts:665:1 › a swipe that lands on a thread's loading rows opens the item beside it, though the thread's read ends under the finger (52.1s)
  ✘  322 [chromium] › e2e/issue-dashboard-today.e2e.ts:676:1 › Dashboard sends only the reads R8 names (17.3s)
  ✘  375 [chromium] › e2e/issue-page-threads.e2e.ts:609:1 › Mine, Waiting on me and Agents each list their own threads from their own reads (10.0s)
  ✘  357 [chromium] › e2e/issue-page-i.e2e.ts:4174:1 › a comment's address under another issue's key lands on the comment's row in the issue that owns it (1.0m)
  ✘  387 [chromium] › e2e/issue-page-threads.e2e.ts:1711:1 › addresses of a comment on Outline text open its thread and focus the named post (35.6s)
  ✘  358 [chromium] › e2e/issue-page-i.e2e.ts:4214:1 › a line drawn in the outline's place after a live update took away the row the reader was on leaves the focus on the body (2.0m)
  ✘  409 [chromium] › e2e/issue-page-threads.e2e.ts:2673:1 › a late Outline position read restores a refused reply without taking focus from the footer (41.4s)
  ✘  414 [chromium] › e2e/issue-page-threads.e2e.ts:2928:1 › a late text comment position answer keeps the reader's zoom (54.1s)
  ✘  419 [chromium] › e2e/issue-page-threads.e2e.ts:3348:1 › Threads reads the issue's check-in once and sends no read per row (38.0s)
  ✘  416 [chromium] › e2e/issue-page-threads.e2e.ts:2971:1 › a late text comment position answer keeps the Focus branch choice from Contents (54.5s)
  ✘  421 [chromium] › e2e/issue-page-threads.e2e.ts:3548:1 › a cold load of /threads/<id> stays within 40 requests, for a record past All's first pages and for an id that names no record (32.8s)
  ✘  429 [chromium] › e2e/issue-page-threads.e2e.ts:3995:1 › an opened record drawn again after the shell's fallback keeps the focus on the reader's entry (1.0m)
  ✘  442 [chromium] › e2e/issue-threads-letters.e2e.ts:226:3 › main case: on the Inbox, r and then letters typed 60 ms apart while the thread's read is delayed all stand in its reply box, in order, nothing is sent,
  ✘  443 [chromium] › e2e/issue-threads-letters.e2e.ts:273:3 › on the Inbox, letters typed after r stay in the thread's box when the reader clicks into the search box while the read is held, and the landing read ta
  ✘  444 [chromium] › e2e/issue-threads-letters.e2e.ts:226:3 › main case: on the Threads tab, r and then letters typed 60 ms apart while the thread's read is delayed all stand in its reply box, in order, nothing is
  ✘  445 [chromium] › e2e/issue-threads-letters.e2e.ts:255:3 › on the Threads tab, the letters typed with no pause after r on a thread whose read is held go into its reply box, and no key of the page takes one (1.0
  ✘  446 [chromium] › e2e/issue-threads-letters.e2e.ts:255:3 › on the Inbox, the letters typed with no pause after r on a thread whose read is held go into its reply box, and no key of the page takes one (1.0m)
  ✘  447 [chromium] › e2e/issue-threads-letters.e2e.ts:273:3 › on the Threads tab, letters typed after r stay in the thread's box when the reader clicks into the search box while the read is held, and the landing r
  ✘  457 [chromium] › e2e/issue-threads-letters.e2e.ts:774:5 › on the Inbox, r on a comment thread whose read is held draws its reply box at once; neither a click on Send nor Control+Enter sends then, the box says 
  ✘  459 [chromium] › e2e/issue-threads-letters.e2e.ts:822:7 › on the Inbox, a comment thread whose held read is refused with 403 takes its reply box away and keeps the letters as a draft (1.0m)
  ✘  460 [chromium] › e2e/issue-threads-letters.e2e.ts:822:7 › on the Inbox, a comment thread whose held read is refused with 404 takes its reply box away and keeps the letters as a draft (1.0m)
  ✘  461 [chromium] › e2e/issue-threads-letters.e2e.ts:822:7 › on the Inbox, a comment thread whose held read is refused with 500 keeps its reply box with the letters and the caret, holds Send, and Retry brings the
  ✘  462 [chromium] › e2e/issue-threads-letters.e2e.ts:774:5 › on the Inbox, r on a message thread whose read is held draws its reply box at once; neither a click on Send nor Control+Enter sends then, the box says 
  ✘  463 [chromium] › e2e/issue-threads-letters.e2e.ts:822:7 › on the Inbox, a message thread whose held read is refused with 403 takes its reply box away and keeps the letters as a draft (1.0m)
  ✘  464 [chromium] › e2e/issue-threads-letters.e2e.ts:822:7 › on the Inbox, a message thread whose held read is refused with 500 keeps its reply box with the letters and the caret, holds Send, and Retry brings the
  ✘  468 [chromium] › e2e/issue-threads-letters.e2e.ts:774:5 › on the Threads tab, r on a comment thread whose read is held draws its reply box at once; neither a click on Send nor Control+Enter sends then, the box
  ✘  469 [chromium] › e2e/issue-threads-letters.e2e.ts:822:7 › on the Threads tab, a comment thread whose held read is refused with 404 takes its reply box away and keeps the letters as a draft (1.0m)
  ✘  470 [chromium] › e2e/issue-threads-letters.e2e.ts:822:7 › on the Threads tab, a comment thread whose held read is refused with 500 keeps its reply box with the letters and the caret, holds Send, and Retry brin
  ✘  494 [chromium] › e2e/issue-threads-tab.e2e.ts:1260:1 › on a phone Back returns to the list's place and to the row that was opened, or to the list when that row is not drawn, and a failed Show more says so besi
  ✘  495 [chromium] › e2e/issue-threads-tab.e2e.ts:1351:1 › on a phone Back shows the opened row where it stood, though a thread arrived at the top of the list while it was open (18.5s)
  ✘  455 [chromium] › e2e/issue-threads-letters.e2e.ts:661:5 › on the Inbox, beside the list, each key after r does with the thread's read held what it does after the read: Escape in the empty box, Escape and Arrow
  ✘  456 [chromium] › e2e/issue-threads-letters.e2e.ts:661:5 › on the Inbox, in the single layout, each key after r does with the thread's read held what it does after the read: Escape in the empty box, Escape and 
  ✘  521 [chromium] › e2e/issue-threads-tab.e2e.ts:3175:1 › a reply that a thread's failed read leaves out is not marked read, and when a later reply reads the thread again the focus on the Retry goes to the first 
  ✘  519 [chromium] › e2e/issue-threads-tab.e2e.ts:3161:1 › Agents lists the agents' comments, those to another agent and those to nobody, 20 at a time with the unread mark and a Retry for a failed read, and All ho
  ✘  520 [chromium] › e2e/issue-threads-tab.e2e.ts:3168:1 › Agents lists the agents' comments, those to another agent and those to nobody, 20 at a time with the unread mark and a Retry for a failed read, and All ho
  ✘  522 [chromium] › e2e/issue-threads-tab.e2e.ts:3226:1 › a failed read of one kind of thread leaves the other threads in the list, with one line and one Retry, at each width (16.8s)
  ✘  546 [chromium] › e2e/live-socket.e2e.ts:292:1 › a rotation loses no event and makes no extra read of the issue @phone @firefox (18.1s)
  ✘  540 [chromium] › e2e/issue-threads-tab.e2e.ts:4457:1 › a thread opened in the Threads tab draws its first line while its read is held, over the error and Retry when it is refused, and in the drawn conversation
  ✘  556 [chromium] › e2e/margin.e2e.ts:59:1 › the Spec margin reads its thread and replies without downloading unanchored comments (47.7s)
  ✘  588 [chromium] › e2e/nav-column.e2e.ts:334:3 › navigation at 1440 › the Inbox with the column makes the committed reads and no other (49.7s)
  ✘  598 [chromium] › e2e/nav-column.e2e.ts:334:3 › navigation at 1024 › the Inbox with the column makes the committed reads and no other (49.3s)
  ✘  639 [chromium] › e2e/phone-landing.e2e.ts:154:1 › on a phone, the Conversation opens with its newest message in view whichever read answers last @phone (47.9s)
  ✘  672 [chromium] › e2e/subject-extent.e2e.ts:46:1 › subject extent: Inbox titles and reading-pane subjects read only the whole subject's leading key (3.9s)
  ✘  674 [chromium] › e2e/subject-extent.e2e.ts:173:1 › literal fallback extent: an unavailable engine links a whole subject's leading key and only a piece's later key (4.6s)
  ✘  675 [chromium] › e2e/tester-held-compose-reveal-probe.e2e.ts:22:1 › tester probe revealing a held margin compose after an unrelated live focus loss leaves focus on the body and scrolls nothing (18.4s)
  ✘  676 [chromium] › e2e/tester-late-cross-issue-probe.e2e.ts:12:1 › tester probe a wrong-issue comment lookup that redirects after the reader's Tab preserves the reader's focus (16.7s)
  ✘  667 [chromium] › e2e/spec-suggestion-decoration.e2e.ts:197:3 › suggestion decision stays with its actor after reject then reopen then resolve (52.5s)
  ✘  669 [chromium] › e2e/spec-suggestion-margin.e2e.ts:40:3 › the Spec margin can resolve a reopened rejected suggestion (50.3s)
  ✘  668 [chromium] › e2e/spec-suggestion-decoration.e2e.ts:197:3 › suggestion decision stays with its actor after accept then reopen then resolve (51.9s)
  ✘  670 [chromium] › e2e/spec-suggestion-margin.e2e.ts:40:3 › the Spec margin can resolve a reopened accepted suggestion (49.7s)
  ✘  694 [iphone] › e2e/inbox-ask-card.e2e.ts:2394:5 › at 390 px the thread of a comment that cannot be read shows its subject over the error, and Retry brings the conversation @phone (33.3s)
  ✘  737 [iphone] › e2e/live-socket.e2e.ts:292:1 › a rotation loses no event and makes no extra read of the issue @phone @firefox (18.6s)
  ✘  748 [iphone] › e2e/nav-column.e2e.ts:334:3 › navigation at 390 @phone @phone-only › the Inbox with the column makes the committed reads and no other (49.1s)
  ✘  775 [iphone] › e2e/phone-landing.e2e.ts:154:1 › on a phone, the Conversation opens with its newest message in view whichever read answers last @phone (47.4s)
  74 failed
  7 skipped
  696 passed (35.5m)
REAL-OLD exit 1

## shell-row
run 20270102T071817Z-a293dad50f81-ded2
  55 passed (1.4m)
SHELL file exit 0
  5 passed (9.6s)
SHELL late-read exit 0
  ✘  2 [stub] › e2e/shell.stub.e2e.ts:158:1 › a page whose entry chunk is missing once reloads and renders the app (5.9s)
  ✘  4 [stub] › e2e/shell.stub.e2e.ts:158:1 › a page whose entry chunk is missing once reloads and renders the app (6.1s)
  ✘  1 [stub] › e2e/shell.stub.e2e.ts:158:1 › a page whose entry chunk is missing once reloads and renders the app (6.3s)
  ✘  3 [stub] › e2e/shell.stub.e2e.ts:158:1 › a page whose entry chunk is missing once reloads and renders the app (6.4s)
  ✘  5 [stub] › e2e/shell.stub.e2e.ts:158:1 › a page whose entry chunk is missing once reloads and renders the app (6.4s)
  5 failed
SHELL control exit 1

## head-suite
run 20270102T063415Z-63eda89c1a90-2b10
TYPECHECK exit 0
BIOME exit 0
 5007 pass
 0 fail
CONTRACTS exit 0
  ✘  128 [stub] › e2e/shell.stub.e2e.ts:158:1 › a page whose entry chunk is missing once reloads and renders the app (2.3s)
  1 failed
  175 passed (2.0m)
STUB exit 1
 743 pass
 0 fail
E2EUNIT exit 0
 25228 pass
 0 fail
WEB exit 0

## whole-list, first comparison (not at the pull request's head)
- 98b053e83fb4 (main 96c9a9aeadf3 + whole-list 4eacf19b3787 + list-page 6432d1debbcb) against 83341398e354 (main + reads + list-page), long outline, 6 loads each: 2,980 rows, the same; old median 3,452 ms, 15 of 20 by 3,532 ms, new 3,370 ms; first rows 411 and 410 ms; 4 page requests in place of 1. Control (first page only): 1,942 rows. Artifacts 20270102T094819Z-98b053e83fb4-24d2.
- iPhone row ask-card-quote:2189 on ed7d8265753a: 600 of 600 pass, 7 first reads answered 404. Forced order: 20 of 20 with the repair, 6 of 20 without its last part (e2496c1e5aa2).
- f918b91513b0: replay 176 pass, fake server and scripts 745 pass, lint clean, types 1 error in comment-fixture.ts, repaired in 546f3c28db28.
