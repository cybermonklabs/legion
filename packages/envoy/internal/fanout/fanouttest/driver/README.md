# Load driver

The driver holds thousands of agents' sessions at once and writes down which message each of them got, and when.
It holds them through `nativeclient`, the library that agents use, so they behave as agents' sessions do.
It starts no server and no service, and it judges nothing.

Some words that this page uses:

- **The log** is the stream `ENVOY_NOTIFICATIONS`, where every message is stored first. A message's number is its place there.
- **Fan-out** is the service that copies each message into the mailbox of every session that it is for.
- **A topic** is a name under which messages go out, such as that of one issue. A session gets the messages of the topics that it follows, and those addressed to it.
- **The read service** is the one that sessions talk to. It tells them their mail and keeps what they follow. Its program is `envoy-catchup`.
- **A list** is what a session tells the read service at its start: which topics it follows.
- **A receipt** is a session's word to the read service that it has handled its mail up to a message. Mail without a receipt comes again.
- **The staged day** is a file with the mail of a real day, which [the pace harness](../README.md) plays.

## Play everything on one machine

The driver's own test starts three NATS servers, fan-out and the read service, holds the sessions, sends them mail, and compares the record with what was sent.
This plays it with 21,700 sessions, from `packages/envoy`, and leaves the record in `/data/run1/record-0`:

```bash
DRIVER_TEST_SESSIONS=21700 DRIVER_TEST_DRIVERS=1 DRIVER_TEST_READ_SERVICES=3 \
DRIVER_TEST_START_SECONDS=440 DRIVER_TEST_RETURN_SECONDS=200 DRIVER_TEST_LOOK_SECONDS=300 \
DRIVER_TEST_OUT=/data/run1 \
  go test -tags natslive -count=1 -v -timeout 100m -run TestTheRecordHoldsWhatWasSent ./internal/fanout/fanouttest/cmd/driver
```

It does this in order:

1. The sessions sign in for the first time, and get mail. Meanwhile the test plays a made day of one second, in which ten sessions named `ends-…` end and ten named `comes-…` come. So 21,690 are here from then on.
2. They leave, get mail, and come back over a while. Each must then have all its mail, with a receipt.
3. They leave and get mail. Once all of it waits in their mailboxes, the read service is stopped, and they come back. The record must then lack exactly that mail.
4. They leave, get mail, and come back all at once. The record must name exactly those that still lack mail at the end.

| Setting | Default | What it sets |
| --- | --- | --- |
| `DRIVER_TEST_SESSIONS` | 48 | How many sessions there are |
| `DRIVER_TEST_DRIVERS` | 2 | How many drivers share them |
| `DRIVER_TEST_READ_SERVICES` | 1 | How many replicas of the read service run |
| `DRIVER_TEST_START_SECONDS` | 0 | Over how long the sessions come the first time. 0 is all at once |
| `DRIVER_TEST_RETURN_SECONDS` | 1 | Over how long they come back in step 2 |
| `DRIVER_TEST_LOOK_SECONDS` | 0 | After how long step 4 ends where sessions still lack mail. It ends sooner once every session has its mail. 0 waits for that as long as the test may run |
| `DRIVER_TEST_SERVERS_AWAY_SECONDS` | 1 | In the tests of [`two_sets_live_test.go`](../cmd/driver/two_sets_live_test.go), for how long all servers of the log, and then all those of the mailboxes, are away |
| `DRIVER_TEST_OUT` | None | The full path of a directory that keeps each driver's [record](#read-its-record), as `record-0`, `record-1` and so on, and beside them the whole log of fan-out, `fanout.jsonl`, and of each read service, `read-service-0.jsonl` and so on. The logs are written while the services run, so a run that is cut off leaves them too. Name a new directory for each run. Without it all of this is gone when the test ends |

The test brings its own NATS servers. With 21,700 sessions, give it 30 processors and 100 GiB of memory, and allow two open files for each session (`ulimit -n`).
The test's servers keep their streams in `/dev/shm`, or on the disk where that has less than 16 MiB. Mail for thousands of sessions needs the disk, so start such a run with a small `/dev/shm`, such as `docker run --shm-size=8m`. The disk that it then takes is that of `TMPDIR`.

## Hold sessions on servers of your own

The driver can use any servers on which fan-out and the read service run already:

- Use servers that no real agent uses. While many sessions sign in at once, the sign-in of everybody else there can take minutes too.
- Begin each run on empty stores. The sessions have the same names in each run, and would get the mail of the one before.
- [Fan-out](../../../../cmd/fanout/README.md) and [the read service](../../../../cmd/catchup/README.md) name the stores and settings that they need, and what makes each store.
- `ENVOY_MAILBOXES` must have the `RePublish` of `topology.Declared`, by which the server sends each new copy on to its session at once. Without it a session hears of new mail only once every 90 seconds.
- Where no Dispatch writes `envoy_private_projects`, write its key `synced` yourself before the first session comes: a time such as `2027-01-01T00:00:00Z`. Without it the read service puts off each topic that names a project. Its session gets no mail of that topic and asks again every 5 to 30 seconds.
- The sessions sign in to NATS without a login, while the two services have theirs. So the servers need a user for such clients, `no_auth_user`, that may publish and subscribe to everything. With `-auth` each session has [a login of its own](#sign-in-at-the-auth-service) instead, and the servers need no such user.

[`rig_live_test.go`](../cmd/driver/rig_live_test.go) of the driver's test sets up all of this, and [`login_live_test.go`](../cmd/driver/login_live_test.go) the auth service.

Nobody releases the driver, so build it yourself: in a clean checkout, from `packages/envoy`. It then carries its commit, which stands in each connection's name too, by which an operator finds the driver.

```bash
CGO_ENABLED=0 go build -trimpath -o driver ./internal/fanout/fanouttest/cmd/driver
```

Start one driver, or one on each of several machines:

```bash
export PACE_WORD=<a secret that you choose>
./driver run -listen=0.0.0.0:7000 -out=<new directory> \
  -servers=nats://n1:4222,nats://n2:4222,nats://n3:4222 -sessions=21700 -share=0/3
```

- Its first line says which commit it carries, or that it carries none, as after a build from changed files. `build.txt` in its record says the same.
- It is ready once it has printed `commands at <address>`.
- `-share=0/3` holds every third session. Two more drivers hold `1/3` and `2/3`. Without it one driver holds all.
- The sessions are called `driver-0`, `driver-1` and so on, and follow no topic. They get the mail that is addressed to them.
- With `-replay=<staged day> -arrangement=busiest-15m` the day's sessions come first, under the names and topics that `pace run` gives them, and the made ones fill up to `-sessions`.
- `-clocks=n1:7777,n2:7777` names each `pace server` whose clock the driver shall compare with its own. They must have the same `PACE_WORD`. Without it nothing in the record tells how far the machines' clocks stand apart.
- `-log-servers` names the log's servers where these are [a set of their own](../README.md#two-sets-of-servers).
- `-log-token=<file>` is the login of `send` at the log's servers: the token of a service that may write the topics `notifications.agent.*` there and hear the answers under `_INBOX`. An entry `listener/<machine>/*` of `BROKER_NATS_SERVICES` gives that. `send` reads the file anew each time, so the token may be renewed there. Without it `send` shows no login, so the driver refuses `send` with `-auth`, unless `-log-servers` names other servers.

One driver with 21,700 sessions has one connection for each, so allow it 1,000 open files more than that. It took up to two thirds of a processor and 5.4 GiB of memory.

### Sign in at the auth service

With these flags each session gets a token from the auth service, `cipherd`, and signs in to NATS with it, as an agent's session does:

```bash
./driver run … -auth=https://auth.example -auth-proxy-header=X-Forwarded-For -pod-token=<file> -registrar-token=<file>
```

- `-pod-token` is a file with the token of one Kubernetes pod. Every session shows this one token. It must name two audiences: that of `BROKER_EXCHANGE_K8S_AUDIENCE`, and that of `BROKER_K8S_OIDC_AUDIENCE` or of `BROKER_POD_REGISTRATION_AUDIENCE`.
- `-registrar-token` is a file with the token of another account, the registrar. It needs the audience of `BROKER_K8S_OIDC_AUDIENCE`, also where `BROKER_POD_REGISTRATION_AUDIENCE` is set. It must belong to another pod than `-pod-token`, since the auth service lets no pod register itself.
- With `-registrar-token` the driver registers each of its sessions before it prints `commands at`, and ends at the first one that fails. So start the clock of your run after that line. A registration lasts 24 hours.
- Without `-registrar-token`, register the sessions yourself before the clock starts, with `POST /v1/oauth/exchange/pod-sessions`.
- `-auth-proxy-header` names the header in which the auth service reads the address of a caller behind a proxy. The driver puts an address of its own there for each session, as if each had its own machine. Each replica of the auth service gives one address 60 tokens at once and then 2 a second, and 200 registrations at once and then 50 a second. So without the header, 21,700 sessions of one driver would need hours to sign in, and their registration would be refused.
- The driver sends both tokens to the address of `-auth` as it stands, also over plain `http`. So name no `http` address beyond a network of your own.
- The driver reads each file again whenever it needs the token, so a token may be renewed there. It asks Kubernetes for nothing: any issuer that the auth service trusts may sign both.
- Each start of a session makes a new key and gets a new token, as the start of an agent's program does.

Three words in `words.tsv` tell about a sign-in, each with its reason:

| Word | What it means |
| --- | --- |
| `no login yet` | The session has waited five seconds for its token, and goes on asking |
| `no login` | The auth service has refused the session for good, and `come` answers with an error |
| `no rights` | The token gives the session no right to its mail yet. It asks again by itself |

The auth service needs these settings:

| Setting | Value |
| --- | --- |
| `BROKER_K8S_OIDC_ISSUER` | The issuer of both tokens |
| `BROKER_EXCHANGE_ACCOUNTS` | An entry for the pod's account |
| `BROKER_TRUSTED_PROXY_HEADER` | The header of `-auth-proxy-header`, such as `X-Forwarded-For`. No proxy may stand between the driver and the auth service then, since a proxy writes its own entry |
| `BROKER_SERVICE_LOGINS` | An entry for the registrar's account |
| `BROKER_NATS_URLS` | The servers of `-servers`. Where these have `accountLayout: native`, they stand in `BROKER_NATIVE_NATS_URLS` instead, which the auth service takes only beside `BROKER_NATS_URLS` |
| `BROKER_POD_REGISTRARS` | `<registrar's account>=<pod's account>` |
| `BROKER_NATS_SESSION_PROFILES` | `legacy,native` |
| `BROKER_NATS_NEW_SESSION_PATH` | `native` |
| `BROKER_NATS_NATIVE_INSTALL` | One line of any text, such as `example-host 1.2.3` |
| `BROKER_NATS_SERVICES` | The entries of [fan-out](../../../../cmd/fanout/README.md) and [the read service](../../../../cmd/catchup/README.md) |

### Tell it what to do

```bash
./driver tell -at=d1:7000,d2:7000,d3:7000 -over=440s come
```

This gives each named driver one command at the same moment, and prints how each then stands. `PACE_WORD` must be the drivers'. Flags go before the command.

| Command | What the driver does |
| --- | --- |
| `come` | Its sessions sign in, all at once or, with `-over=<time>`, evenly over that time. That time is for all drivers together: each spreads its own share over the whole of it. It answers when the last session has started, and with `-auth` each has its token by then. After a `leave` they come back. |
| `send` | It writes one message to each of its sessions, or as many as `-each=<n>` says, also to those that are gone. It answers once the log has them all, and with an error where the log does not answer for a minute. |
| `leave` | Its sessions stop as an agent's do whose program ends. They keep their topics and what they had saved. It answers when the last one has left. It cuts short a `come` that is still under way, which then answers with an error. |
| `forget` | Its sessions lose their record of what they follow, as on a machine whose disk is gone. It works only after a `leave`. At the next `come` the read service gives each its topics again. Where that has no list of the session either, the session follows nothing until the day has its next list for it, and `words.tsv` has `topics gone` for it. |
| `play` | Its sessions change their topics, end and first come when they did on the staged day. `-began=<time>` is the moment at which the day's mail began to play, such as `2027-01-01T12:00:00Z`. |
| `state` | Nothing but the answer. |
| `end` | Its sessions leave, and it closes its record. It answers when the record is whole, and then the program ends. |

The answer has these numbers:

| Number | What it counts |
| --- | --- |
| `sessions` | The driver's sessions |
| `here` | Those that are signed in or trying to be |
| `signed_in` | How often the read service has stored the first list of a session. One that ends on the day and comes again counts once more. It falls only with `forget`, so it tells you about the first `come` only |
| `returning` | Those that began to come back and do not have all their waiting mail with its receipt yet. It goes by what the read service says is waiting, and leaves out mail that fan-out has not copied yet |
| `got` | How often a session got a message |
| `reached` | Each session that is here got a message that has this number in the log or a later one. It is 0 while one of them has got none |

Where the answer also has `failed`, the driver could not write its record or read a clock, or the auth service refused a session that `play` let come. Its value says why. Do not trust the record then.

### The order of a run

1. `-over=440s come`. From a second shell, look at `state` meanwhile. All are in when that command has answered and `signed_in` equals `here`.
2. `send`, and wait until `got` has grown by `here`. With `-auth` it needs [`-log-token`](#hold-sessions-on-servers-of-your-own).
3. `leave`, then `send`: this mail waits.
4. `-over=200s come`. All have their mail when that command has answered, `returning` is 0, and `got` has grown by `here` once more.
5. `end`, and read the record of each driver.

Let no more than 256 messages wait for one session, and no more than 100,000 in all. For more, the read service needs its [setting for old mail](../../../../cmd/catchup/README.md#old-mail).

`play` needs a program that writes the day's mail to these servers meanwhile.
[`pace play`](../README.md#beside-services-that-run-already) is one. `pace judge` then judges fan-out's copies by its record and the drivers'.
`pace run` is no such program, since it starts servers and a replica of fan-out of its own, and stops them at its end. The test shows `play` with a day of one second.

A session that ends on the day has ended only once the read service has said that its list is gone.
The session can ask for that only once it has signed in. So one that the day ends while it is gone ends after the next `come`, and one that is still signing in ends when it is through.
Where a session leaves before that, or the service does not answer, `words.tsv` has `not ended` for it. It keeps its topics until the next `come`, and then tries again. A session that the day ends while it is gone, and for which no `come` follows, has no such word. Its list stays at the read service too.
For an end that the read service did confirm, `words.tsv` has `ended` with the time of the answer.
Its last column holds `asked_ns`, the time at which the session first asked for it.

### How fast sessions may come

They may come all at once.
Three servers, fan-out, three replicas of the read service and one driver gave these results with 21,690 sessions, on one machine of 30 processors and without `-auth`:

| Sessions | Come | Result |
| --- | --- | --- |
| New | at once | all signed in after 2 minutes 10 seconds |
| New | 200 a second | all signed in 22 seconds after the last had started |
| New | 98 a second | all signed in 9 seconds after the last had started |
| Back | at once | `returning` was 0 after 1 minute 30 seconds |

Servers on machines of their own can need longer.

A rush starts slowly. When all new sessions came at once, none was signed in after 10 seconds, and 2,007 after 30.
The read service refuses a sign-in that finds no place within seven seconds, and the session asks again.

If `signed_in` stands still for longer while `here` is higher, or `returning` does not fall, look into `words.tsv` and `library.jsonl` of the record. The reason stands there, such as a refused login or a missing store.

## Read its record

The record is the directory of `-out`. It is whole once `end` has answered. After a `state` you can read it too, but then it lacks each message whose receipt is not answered yet.
Each table begins with a line of column names.
Each time in it is nanoseconds since 1970 by the driver's own clock, and an empty one never came.
A length of time is in nanoseconds too.

| File | A line for | Columns |
| --- | --- | --- |
| `messages.tsv` | each time that a session got a message | the session, the message's number, when the session got it, when the receipt for it was answered, the message's id, and its number in the mailbox |
| `sent.tsv` | each message of `send` | the session, the message's number, when the log had answered, and the message's id |
| `returns.tsv` | each return of a session | the session, when it started to come back, which is before its sign-in, when it had all the mail that waited by the word of the read service, and when its last receipt was answered, which is empty where no mail waited |
| `sign-ins.tsv` | each connection of a session | the session, when it was made, and the name of the session's rights, which its mailbox's subject holds too |
| `words.tsv` | each event of a session beside its mail, such as a lost connection, a refused topic, [a sign-in that fails](#sign-in-at-the-auth-service) or `not ended` | the session, when, what, and about what |
| `late.tsv` | each second | the end of the second, and the longest time by which the driver woke up too late in it |
| `clocks.jsonl` | each comparison of clocks, every ten seconds | for each address of `-clocks`, in `ahead` the seconds by which its clock was ahead of the driver's (negative where it was behind), and in `unknown` how wrong that can be |
| `machine.json` | the whole run | how busy the driver's container and its machine were. It is written last, and only where every other table was closed without an error |
| `library.jsonl` | each warning of the library | |
| `build.txt` | the whole run | which commit the driver carries, or that it carries none |

**Who lacks a message?**
Each line of `sent.tsv` whose session and number are in no line of `messages.tsv` is a message that the session never got.
A session that ended on the staged day, or that never came, lacks its mail rightly, and `send` writes to it too. In the test these are the ten named `ends-…`.
For other mail, such as that of a topic, the record cannot say who should have got it. Ask the program that sent it.

`returns.tsv` is a quicker look at the last return: where the third column of a session's last line is empty, the session did not have all its waiting mail when it left again or when the driver ended.
It goes by what the read service said was waiting. So it does not show mail that fan-out lost, nor mail that came later.
`words.tsv` can hold the cause: a topic that the read service refused brings no mail.
A topic that `topics_wait` names there and no later `topics_answered` does still waits, and brings no mail either.

**How long did a return take?**
Three files tell it for each session:

1. The second column of its line in `returns.tsv` is when it started to come back.
2. Its lines in `sent.tsv` with an earlier time are the messages sent to it before.
3. `messages.tsv` has when it got the last of these. Where mail waited, the return took from the first time until then.

The third and fourth column of `returns.tsv` can be too early for this. While fan-out is behind, the read service does not know of all the mail yet. In one run with 21,700 sessions they were too early by up to 1 minute 46 seconds.

**Is a message that stands twice a fault?**
After a recovery of the log a message can have another number there. So compare the ids, which stay the same.
It is right only where the session left and came back between the two, and the receipt of the earlier line never came.
A session that leaves before its receipt is answered gets the message again after its return, unless the receipt had reached the read service and only its answer was lost.
Where a mailbox is made anew, a message that the session got from the old one, and whose receipt was not answered yet, stays without a receipt in the record.

After the loss of a mailbox's last messages, new mail can get numbers there that earlier mail had, while the numbers in the log go on. `mailbox_seq` shows it.

**What does a gap say?**
A gap in `words.tsv` is mail that the read service says the session does not get. Its last column holds the gap's id, its `kind`, and two more values:
- `since` is the time from which on mail can be lost, in milliseconds since 1970.
- `last_lost` is the mailbox's number of the last lost message. It is 0 where the service does not know it, and where a gap of the kind `went_back` or `went_to` lost nothing.

The word says how the gap came: `gap in the mail` in its place among the messages, and `gap with the list` with the answer to the session's list. One gap can come both ways, and then the id is the same.

**How exact is a time?**
It can be too late by what `late.tsv` says in its first line at or after that time.
Mail of `send` needs no other clock: take the time in `sent.tsv` off the one in `messages.tsv`. A session can get a message a moment before the log's answer is there.

The record holds no time of a server.
The time at which a stream stored a message is by the clock of the server that leads that stream.
To compare it, take that server's `ahead` in the nearest line of `clocks.jsonl` off it, and count `unknown` as the error.
