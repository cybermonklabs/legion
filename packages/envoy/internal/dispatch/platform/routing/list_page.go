package routing

import (
	"errors"
	"fmt"
	"net/url"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
)

// OwnPage says of a list's query, as the decoder accepted it, that it names its page in a form that
// the list reads itself: by a cursor of its own, or by a token that no place of an order stands in.
// The decoder then opens no page, and the handler refuses what does not fit.
type OwnPage func(query url.Values) bool

// CheckOrders says why the decoder can't page a list of the query in the orders that its row
// declares, or nil. A row that declares none is no list that it pages.
func (schema QuerySchema) CheckOrders(orders []keyset.Order) error {
	if len(orders) == 0 {
		return nil
	}
	for _, key := range []string{"limit", "page_token"} {
		if _, declared := schema.Field(key); !declared {
			return fmt.Errorf("its query declares no %s", key)
		}
	}
	names := make([]string, len(orders))
	for index, order := range orders {
		if err := order.Check(); err != nil {
			return err
		}
		if slices.Contains(names[:index], order.Name) {
			return fmt.Errorf("it declares the order %s twice", order.Name)
		}
		names[index] = order.Name
	}
	sort, sorts := schema.Field("sort")
	if !sorts {
		if len(orders) > 1 {
			return errors.New("it declares several orders, and its query no sort that names one")
		}
		return nil
	}
	for _, name := range sort.Enum {
		if !slices.Contains(names, name) {
			return fmt.Errorf("its sort takes %s, which it declares no order for", name)
		}
	}
	for _, name := range names {
		if !slices.Contains(sort.Enum, name) {
			return fmt.Errorf("it declares the order %s, which its sort does not take", name)
		}
	}
	return nil
}
