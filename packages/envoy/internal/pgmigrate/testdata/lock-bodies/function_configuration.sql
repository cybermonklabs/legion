CREATE FUNCTION fixture() RETURNS void LANGUAGE plpgsql SET lock_timeout = '0' AS $$ BEGIN PERFORM id FROM things; END $$;
