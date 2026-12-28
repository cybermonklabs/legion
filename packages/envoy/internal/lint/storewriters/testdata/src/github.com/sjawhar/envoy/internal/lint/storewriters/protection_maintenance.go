// Package storewriters is a code rule.
package storewriters

const maintenance = "update public.graph_tuples set project_key = project_key where seq = any($1::bigint[])" // allowed: a code rule compares it and sends nothing
