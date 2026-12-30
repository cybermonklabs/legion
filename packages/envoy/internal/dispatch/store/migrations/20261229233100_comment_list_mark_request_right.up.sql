-- An edit of a comment or an ask marks the replies that quote its blocks (replyListsRaiseStatement of refs), and a
-- request writes the edit as dispatch_app. The right stands on its own, for a database where PUBLIC has none.
grant execute on function public.comment_list_mark(text, uuid, uuid) to dispatch_app;
