-- the same with its two indexes (form a)
create unique index if not exists documents_words_no on z_places.documents (words_no);
create index if not exists documents_behind on z_places.documents (artifact_id) where words_version is distinct from number;
vacuum (analyze) z_places.documents;
