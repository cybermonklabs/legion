-- pgmigrate:non-transactional
-- Removing this float graph saves its maintenance on every embedding write. It must not deploy
-- while a search at a past time still walks it: that search's arms order by `embedding <=> $9`,
-- and without this graph each sorts every vector of its kind. Search at a past time must first
-- move to the binary graphs (20261208053139 to 20261208053143) with bounded reads, and every
-- Dispatch pod must run the release that carries that move; until it lands
-- TestNoSearchAtACutPlanNamesAFloatIndex fails. No table or column changes shape.
-- Concurrent DROP waits for older users without blocking ordinary reads or writes.
-- It changes no row; the marked runner bounds waits and retries interrupted drops.
drop index concurrently if exists embeddings_cosine_message_block;
