-- 20261230170018_comments_search_fastupdate.down.sql
set local lock_timeout = '500ms';

alter index comments_search reset (fastupdate);
