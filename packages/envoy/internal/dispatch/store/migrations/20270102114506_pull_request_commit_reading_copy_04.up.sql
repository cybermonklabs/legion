-- 20270102114506_pull_request_commit_reading_copy_04.up.sql: part 4 of 20 of the copy of the stored readings. It locks no table and waits for no other write.
select public.copy_pull_request_commit_readings(3);
