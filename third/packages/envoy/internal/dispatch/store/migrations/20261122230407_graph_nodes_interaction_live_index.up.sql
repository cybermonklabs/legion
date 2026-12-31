-- pgmigrate:non-transactional
-- replaces: 20261122230407_graph_nodes_interaction_live_index.up.sql sha256:a4a23f4f8d1603bcd2554d2ef371bf865cc87f668f225fa90c9cfb4e1a422dff
-- replaces: 20261122230407_graph_nodes_interaction_live_index.up.sql sha256:e5e8ff513a2a4104ba2d3d26bb527d615be73d2c96cc98f768e0d15d619dc83d
-- replaces: 20261122230407_graph_nodes_interaction_live_index.up.sql sha256:ba5e4d1e4b83470f2969aae4db8eb337913ea87de87f0ba5da314fb93574b6d1
-- 20261122230407_graph_nodes_interaction_live_index.up.sql — the index the sweep's read of the
-- runs whose row is gone takes.
-- The by-hand rollback script is
-- 20261122230407_graph_nodes_interaction_live_index.down.sql; after it the read scans graph_nodes.
create index concurrently if not exists graph_nodes_interaction_live
    on graph_nodes (made_at) where kind = 'interaction' and state <> 'gone' and attributes->>'source' = 'going_requests';
