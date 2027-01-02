package searchkit

import (
	"net/http"
	"strconv"
)

// MeaningExactRowsHeader asks a search to compare only so many pieces of documents, and as many of
// comments, with every number of its vector: the nearest by the score of their signs. Without it the
// search compares every piece that its walks keep.
const MeaningExactRowsHeader = "Dispatch-Meaning-Exact-Rows"

// MeaningExactRowsAsked reads MeaningExactRowsHeader: a value that is no number above 0 asks for nothing.
func MeaningExactRowsAsked(header http.Header) int {
	rows, err := strconv.Atoi(header.Get(MeaningExactRowsHeader))
	if err != nil {
		return 0
	}
	return max(rows, 0)
}

const meaningSignBytes = 1024 / 8

// meaningSignScore holds for each byte of a row's signs what its eight signs add to the row's score:
// the sum of the search's numbers, each with the sign of the row's number at its place.
type meaningSignScore [meaningSignBytes][256]float32

func newMeaningSignScore(vector []float32) *meaningSignScore {
	score := new(meaningSignScore)
	for index, value := range vector[:min(len(vector), 8*meaningSignBytes)] {
		positive := 0x80 >> (index % 8)
		for signs := range score[index/8] {
			if signs&positive != 0 {
				score[index/8][signs] += value
			} else {
				score[index/8][signs] -= value
			}
		}
	}
	return score
}

func (s *meaningSignScore) distance(signs []byte) float64 {
	sum := float32(0)
	for index, eight := range signs {
		sum += s[index][eight]
	}
	return -float64(sum)
}

func (q *meaningQueue) scoresSigns(arm *meaningVectorArmKind) bool {
	return q.parameters.ExactRows > 0 && meaningGraphBits(arm.graph) && q.cutsFirst(arm)
}

func (q *meaningQueue) scoreWalk(walked []meaningRow) {
	if q.signScore == nil {
		q.signScore = newMeaningSignScore(q.vector)
	}
	for index, row := range walked {
		walked[index].Distance, walked[index].Signs = q.signScore.distance(row.Signs), nil
	}
}
