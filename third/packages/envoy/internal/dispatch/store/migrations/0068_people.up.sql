-- replaces: 0068_people.up.sql sha256:368294fc5b2ece5e231cc30cd63ed58620ea855e3c4341fd2e86f156f8775234
-- replaces: 0068_people.up.sql sha256:ed7daa5c57457951af0e34b4e3c34a779a387000b132b340df8597b62b16aa2d
-- replaces: 0068_people.up.sql sha256:788de8cfae7fe6eba5e48177019e45bd96830a3927e18e68a792e95d0155fcf0
-- replaces: 0068_people.up.sql sha256:cee3a48b0898e454821cb9e59134656b121c770ed338c6c329e48ff79f93e244
create table people (
  email text primary key check (email <> '' and email = lower(email)),
  signed_in_at timestamptz not null default now(),
  refresh_token text,
  confirmed_at timestamptz,
  check ((refresh_token is null) = (confirmed_at is null))
);

drop table users;
