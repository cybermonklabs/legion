CREATE FUNCTION fixture() RETURNS void LANGUAGE plpgsql AS $$ BEGIN PERFORM nested(); END $$;
