-- Validates the two checks of a person's passkey sign-in that 20261229190000_passkeys adds to people
-- as not valid. people holds a row for each person who signed in, a few hundred, so each read of the
-- rows is short, and it takes SHARE UPDATE EXCLUSIVE, which lets reads and writes of people go on.
alter table people validate constraint people_passkey_handle_check;
alter table people validate constraint people_passkey_signin_check;
