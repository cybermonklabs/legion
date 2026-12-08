package pmdoc

import "github.com/sjawhar/envoy/internal/contracts"

// validTaskSize accepts the authored spelling without conversion or allocation. Each decimal
// accumulation is bounded before multiplication, including arbitrarily long leading zeroes.
// Its twin is validSize in packages/contracts/src/dispatch-task-size.ts.
func validTaskSize(value string) bool {
	index, total := 0, 0
	hours := false
	for index < len(value) {
		start, component := index, 0
		for index < len(value) && value[index] >= '0' && value[index] <= '9' {
			digit := int(value[index] - '0')
			if component > (contracts.PlanTaskSizeMaxMinutes-digit)/10 {
				return false
			}
			component = component*10 + digit
			index++
		}
		if index == start || index == len(value) {
			return false
		}
		unit := value[index]
		index++
		if unit == 'h' && !hours {
			if component > contracts.PlanTaskSizeMaxMinutes/60 {
				return false
			}
			total = component * 60
			hours = true
			if index < len(value) {
				continue
			}
		} else if unit == 'm' {
			if component > contracts.PlanTaskSizeMaxMinutes-total || index != len(value) {
				return false
			}
			total += component
		} else {
			return false
		}
		return total > 0
	}
	return false
}
