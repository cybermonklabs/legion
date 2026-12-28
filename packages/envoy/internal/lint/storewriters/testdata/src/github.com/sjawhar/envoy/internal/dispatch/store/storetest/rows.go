package storetest

const otherNode = "insert into public.graph_nodes (kind, id) values ('issue', 'CAT-2')" // want `^storewriters: store/storetest/rows\.go#package-level declaration writes the store with a statement of its own \(insert into public\.graph_nodes at internal/dispatch/store/storetest/rows\.go:3\): `
