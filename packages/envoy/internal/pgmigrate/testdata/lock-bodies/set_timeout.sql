CREATE FUNCTION fixture() RETURNS void LANGUAGE plpgsql AS $$ BEGIN SET LOCAL lock_timeout = '500ms'; UPDATE things SET id = 1; END $$;
