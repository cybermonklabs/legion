package fixture

const forbidden = `update public.request_keys set lease = 1`
const allowedRead = `select 'delete from request_keys' from request_keys`
const head = `with done as (`
const otherForbidden = head + `delete from "request_key_steps" returning id) insert into jobs select id from done`
