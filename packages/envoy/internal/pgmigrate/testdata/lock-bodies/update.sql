CREATE FUNCTION fixture() RETURNS void LANGUAGE plpgsql AS $$ BEGIN UPDATE things SET id = 1; END $$;
