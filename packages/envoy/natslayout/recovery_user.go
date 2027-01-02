package natslayout

import "slices"

const recoveryUser = "administrator"

// RecoveryUser is the administrator of account on servers that run a hub's recovery file. Each account that holds a
// store has one, and no other login is admitted there.
func RecoveryUser(account string) string {
	if account == SourceGlobal {
		return recoveryUser
	}
	return recoveryUser + "-" + account
}

// RecoveryUsers are the administrators of every account that holds a store, in any layout and in none.
func RecoveryUsers() ([]string, error) {
	in, err := TopologyInputs(nil)
	if err != nil {
		return nil, err
	}
	users := []string{recoveryUser}
	for _, step := range Steps() {
		layout, err := Declared(step, in)
		if err != nil {
			return nil, err
		}
		for _, account := range layout.Accounts {
			if account.JetStream != nil {
				users = append(users, RecoveryUser(account.Name))
			}
		}
	}
	slices.Sort(users)
	return slices.Compact(users), nil
}
