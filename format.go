package cashier

import (
	"strings"

	"go.laravel.com/number"
)

// formatCents writes amount, in currency's smallest unit, the English way,
// such as $10.00.
func formatCents(amount int64, currency string) string {
	return number.Cents(amount, strings.ToUpper(currency))
}
