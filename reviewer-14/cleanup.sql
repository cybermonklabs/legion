update public.github_repository_generations set generation = generation + 1;
select pg_notify('dispatch_github_authority', '');
delete from public.github_snippet_files;
delete from public.github_snippet_refs;
