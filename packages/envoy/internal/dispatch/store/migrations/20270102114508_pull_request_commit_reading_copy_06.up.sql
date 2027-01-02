-- 20270102114508_pull_request_commit_reading_copy_06.up.sql: part 6 of 20 of the copy of the stored readings. It locks no table and waits for no other write.
select public.copy_pull_request_commit_readings(5);
