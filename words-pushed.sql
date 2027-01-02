-- The step of the first pull request as it will be pushed: one transaction, in this order, under the lock of the document
-- (pg_try_advisory_xact_lock(1464816196, hashtext(artifact id))). $1 = artifact id, $2 = number of its newest version,
-- $3 = the number that the first statement answers. No row from the first or the last statement: stop, roll back.
--
-- Changed since the first writing of this file:
-- 1. each word list is read through artifact_version_search(...), the one place that says how a version's words are read.
--    Today it answers the stored list as it is, so this changes no row;
-- 2. the first statement keeps the number only where the version of the rows still exists and has its words. Otherwise it
--    takes a new number, and every row is written.

-- numberDocumentWordsQuery
	select coalesce((select d.words_no from artifact_versions made
	                  where made.artifact_id = d.artifact_id and made.number = d.words_version
	                    and artifact_version_search(made.search) is not null), nextval('document_words_no'))::integer
	  from document_search d
	  join artifact_versions v on v.artifact_id = d.artifact_id and v.number = d.number
	 where d.artifact_id = $1::uuid and d.number = $2 and d.words_version is distinct from d.number and artifact_version_search(v.search) is not null;

-- deleteDocumentWordsQuery
	delete from document_words w
	 using (
	           select u.lexeme, u.positions, u.weights
	             from document_search d
	             join artifact_versions v on v.artifact_id = d.artifact_id and v.number = d.words_version
	            cross join lateral unnest(artifact_version_search(v.search)) u
	            where d.artifact_id = $1::uuid
	           except
	           select u.lexeme, u.positions, u.weights
	             from artifact_versions v
	            cross join lateral unnest(artifact_version_search(v.search)) u
	            where v.artifact_id = $1::uuid and v.number = $2) changed
	 where w.word = changed.lexeme collate "C" and w.no = $3;

-- insertDocumentWordsQuery
	insert into document_words (word, no, places)
	select u.lexeme, $3, case
	         when u.positions is null then ''
	         when 'D' = all (u.weights) then array_to_string(u.positions[place:place + 63], ',')
	         else (select string_agg(p.at::text || case p.weight when 'D' then '' else p.weight end, ',' order by p.n)
	                 from unnest(u.positions[place:place + 63], u.weights[place:place + 63]) with ordinality p (at, weight, n))
	       end
	  from (
	           select u.lexeme, u.positions, u.weights
	             from artifact_versions v
	            cross join lateral unnest(artifact_version_search(v.search)) u
	            where v.artifact_id = $1::uuid and v.number = $2
	           except
	           select u.lexeme, u.positions, u.weights
	             from document_search d
	             join artifact_versions v on v.artifact_id = d.artifact_id and v.number = d.words_version
	            cross join lateral unnest(artifact_version_search(v.search)) u
	            where d.artifact_id = $1::uuid) u
	  cross join lateral generate_series(1, coalesce(array_length(u.positions, 1), 1), 64) place;

-- switchDocumentWordsQuery
	update document_search set words_no = $3, words_version = $2 where artifact_id = $1::uuid and number = $2;
