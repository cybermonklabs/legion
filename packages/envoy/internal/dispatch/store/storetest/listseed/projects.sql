
	insert into projects (key, name, default_assignee, next_number)
	values ('LS', 'Lists', 'lists-author', 4),
	       ('LT', 'Lists two', 'lists-author', $1::int + 3)