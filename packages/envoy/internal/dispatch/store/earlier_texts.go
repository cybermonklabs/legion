package store

import "github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"

var earlierTexts = pgmigrate.EarlierTexts{
	FirstText: true,
	Versions: map[int]string{
		20261201141645: "e89b84736ecab408e345955ecfea4a81eae6649357cabeda5c2833daadfef5f0",
		20261202072449: "a3b710217794bd1d0965a50e53c98b9bcf4267e2def490f4de87224aa951ac48",
		20261203165018: "9cd32f9ab126753aadae7ab10dc3938d17d174a1ed950ec4823321b1abd0b783",
		20261204090404: "d953bdba66854191a8ee8de55cbe92d81f61df8bf65303568bb70df6d895e28f",
		20261205112557: "441328fb192353d64044d18eaf2f44de7d5dd05be22b290448e4a59c846667c3",
	},
}
