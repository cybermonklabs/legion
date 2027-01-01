do $do$ begin set local check_function_bodies = off; execute $create$create function plant_unlisted() returns int language sql as $f$select 1$f$$create$; end $do$;
