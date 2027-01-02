-- the last form of W without an index on the number of the documents' words (form b)
drop index if exists z_places.documents_words_no;
drop index if exists z_places.documents_behind;
vacuum (analyze) z_places.documents;
