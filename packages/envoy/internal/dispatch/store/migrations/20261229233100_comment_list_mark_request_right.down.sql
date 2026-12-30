-- Run it only where PUBLIC may call the function, or once no process of a release that writes as dispatch_app
-- serves: without the right, an edit of a comment or an ask is refused there.
revoke execute on function public.comment_list_mark(text, uuid, uuid) from dispatch_app;
