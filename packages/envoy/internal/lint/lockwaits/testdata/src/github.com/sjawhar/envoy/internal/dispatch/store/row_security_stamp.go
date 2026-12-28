package store

const stampSQL = `create function stamp() returns trigger language plpgsql as $$
begin
    perform 1 from messages where id = new.message_id for key share;
    return new;
end $$` // allowed: a migration installs it, and the server never sends it
