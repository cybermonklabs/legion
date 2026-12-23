//go:build unix

package testnats

const seedVariable = "NATS_NKEY_SEED"

func SeedOnly(seed string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		if name == seedVariable && seed != "" {
			return seed, true
		}
		return "", false
	}
}
