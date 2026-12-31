-- Run it only where PUBLIC may call the function, or once no process of a release that writes as dispatch_app
-- serves. Without the right, an edit of a comment or an ask is refused there. Each write of a comment is refused too
-- where the trigger comments_watermark runs with its writer's rights.
revoke execute on function public.comment_list_mark(text, uuid, uuid) from dispatch_app;
