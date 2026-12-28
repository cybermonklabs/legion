// Package storetest holds the rows that a call of an owner function reads.
package storetest

const ownerFunctionNode = "insert into public.graph_nodes (kind, id) values ('issue', 'CAT-1')" // allowed: the rows of the owner functions' calls
