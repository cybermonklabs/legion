-- 20261228190000_direct_post_form_settings.up.sql — the form in which Dispatch sends a session a post
-- that has neither issue nor document, as a stored deployment setting that
-- PUT /api/v1/settings/direct-post-form and its /api/v2 twin write.
--
-- One row at most (singleton), and the migration writes it: a message, which every plugin reads. No
-- row means the comment that the post is stored as, so a process of this build that runs beside a
-- release without the setting sends what that release sends.
-- updated_at is when the form last changed, null until it has. An attempt keeps the form of its first
-- send (delivery_intents.direct_post_form). This adds one table and touches no other: an older binary
-- neither reads nor writes it.
create table direct_post_form_settings (
  singleton boolean primary key default true check (singleton),
  form text not null check (form in ('message', 'comment')),
  updated_by jsonb,
  updated_at timestamptz,
  check ((updated_by is null) = (updated_at is null))
);

insert into direct_post_form_settings (form) values ('message');
