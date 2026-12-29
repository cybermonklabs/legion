package natsgrant

import "time"

// MailLoginLife is the longest that the auth service lets a login of a service that hands out mail
// last, from the start of its decision. When a project turns private, everybody waits this time plus
// 480 and 20 seconds, until the last connection that such a service opened before has ended. The wait
// holds only while no auth service gives such a kind a longer login, so a kind gets this cap in the
// release that first admits it.
const MailLoginLife = 600 * time.Second
