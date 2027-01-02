package advisorystore

func LockSpecTerms(root string) Take { return take(&SpecTerms, Exclusive, Transaction, root, root) }
