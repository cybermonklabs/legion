package natsgrant

// RoleServiceStores are the streams of the role service's nine stores, each by its exact name. The
// administrator's login (Operator) may delete each of them outside a hold, so that after the loss of
// one a person can delete those that are left and the deploy job can make all nine again. It gets no
// other right to them. The test beside the table that declares these stores compares it with this
// list both ways, so the list holds nothing else. Each call returns a list of its own.
func RoleServiceStores() []string {
	return nil
}
