package listed

//itemwriters:exempt ["writes.go", "listed", "The writer takes its item's owner lock."]
//itemwriters:exempt ["writes.go", "listed", "A different reason does not make a different writer."]
//itemwriters:exempt ["writes.go", "stale", "This function no longer writes an item row."]
//itemwriters:exempt ["writes.go", "deleted", "The function no longer exists."]
//itemwriters:exempt ["before_move.go", "moved", "The writer is in a renamed file."]
//itemwriters:exempt ["writes.go", "same", "Two methods have this name in writes.go."]
//itemwriters:exempt ["../missing/writes.go", "unlisted", "The file is in a sibling package."]
//itemwriters:exempt ["writes_test.go", "ignored", "Test files are outside the rule."]
//itemwriters:exempt ["writes.go", "first.same", "The key is a simple name, not a selector."]
