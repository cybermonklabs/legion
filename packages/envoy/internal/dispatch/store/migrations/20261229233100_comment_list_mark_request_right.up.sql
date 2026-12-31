-- An edit of a comment or an ask marks the replies that quote its blocks (replyListsRaiseStatement of refs), and a
-- request writes the edit as dispatch_app. This gives dispatch_app the right to call that one function by name, so the
-- call works also where PUBLIC has lost the right to it. It gives no right to another function of the comment lists.
grant execute on function public.comment_list_mark(text, uuid, uuid) to dispatch_app;
