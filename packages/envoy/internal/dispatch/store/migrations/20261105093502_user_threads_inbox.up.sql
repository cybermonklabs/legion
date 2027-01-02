-- replaces: 20261105093502_user_threads_inbox.up.sql sha256:5a04baca82a3a370f91bcece3b0394c6426606ff7a020250bdeab7d5c7163530
-- replaces: 20261105093502_user_threads_inbox.up.sql sha256:7862d994cf8b64f070e542811f7480495cc462d5cc5145beb3e13193016ad1af
-- replaces: 20261105093502_user_threads_inbox.up.sql sha256:96950ae478e7f95aa63932d56deedfe69bb64e551829324218ba7e8081e2922c
create index user_threads_inbox on user_threads (login, replied_at desc, thread_id desc)
  where replied_at is not null and dismissed_at is null;
