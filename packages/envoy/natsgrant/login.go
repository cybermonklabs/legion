package natsgrant

import "time"

// MailLoginLife is the longest that a login of a service lasts that hands out stored mail.
const MailLoginLife = 10 * time.Minute

// LoginSubject answers what a connection may do and when it ends, from the server that it is on.
const LoginSubject = "$SYS.REQ.USER.INFO"
