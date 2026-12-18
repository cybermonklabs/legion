CREATE FUNCTION fixture() RETURNS void LANGUAGE plpgsql AS $$ BEGIN PERFORM id FROM things; END $$;
