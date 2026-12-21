package storetest // want `^threadwrites: store/storetest/send_request_key_column\.go#\(package level\) insert messages is an entry of threadwrites\.Sites and makes that write no more`

// previousSend reads a message.
const previousSend = "select id from messages where id = $1" // allowed: a read
