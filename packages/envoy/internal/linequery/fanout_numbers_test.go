package linequery_test

import "testing"

func TestTheFanOutNumbers(t *testing.T) {
	t.Run("histogram and notices", fanOutRecipients)
	t.Run("absent population", fanOutAbsentPopulation)
	t.Run("native day", fanOutNativeDay)
}
