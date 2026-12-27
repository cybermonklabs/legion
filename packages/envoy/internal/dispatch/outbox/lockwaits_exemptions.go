package outbox

//lockwaits:exempt ["publisher.go", "recordBatch", "order by e.id for no key update of e", "a lock inside a larger statement, ahead of the write or the read it guards"]
//lockwaits:exempt ["role_expiry.go", "lockPublisherHold", "from duty_holds where name = $1 for share", "a row lock whose answer its caller reads"]
