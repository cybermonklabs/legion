fix(dispatch): a list reads the read service's record once, and a live session needs none (INFRA-9354)

At DISPATCH_NATIVE_FOLLOWERS=on a missing or old presence says that a session stopped only while the
read service's record of itself shows that the service ran.

Dispatch read that record before each presence. Now it reads the presence first, and the record only
where the session is not live. It reads the presence again after the record, since a newer record must
not judge an older presence.

The listener read the same record for each session on the native path that Dispatch asked it about,
and then did not use it. Now it reads the record only to judge the recipient of a message.

Omp-Session: 01a2b84c-1ea4-740f-bb09-a750c10b2f4c
Legion-Role: implementer
