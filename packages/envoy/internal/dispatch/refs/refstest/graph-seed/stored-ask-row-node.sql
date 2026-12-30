update asks set node_kind = 'ask', node_address = id::text where id = $1::uuid
