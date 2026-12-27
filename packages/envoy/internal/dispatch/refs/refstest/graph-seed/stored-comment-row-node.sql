update comments set node_kind = 'comment', node_address = id::text where id = $1::uuid
