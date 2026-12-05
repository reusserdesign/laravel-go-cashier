package cashier

import (
	"fmt"
	"net/http"
)

// InvalidCustomerError is a call that needs the user to be a Stripe customer
// before they are one.
type InvalidCustomerError struct {
	// Owner names the user type.
	Owner string
}

func (e *InvalidCustomerError) Error() string {
	return fmt.Sprintf("%s is not a Stripe customer yet. See the CreateAsStripeCustomer method.", e.Owner)
}

// CustomerAlreadyCreatedError is creating a Stripe customer for a user who
// is one.
type CustomerAlreadyCreatedError struct {
	Owner    string
	StripeID string
}

func (e *CustomerAlreadyCreatedError) Error() string {
	return fmt.Sprintf("%s is already a Stripe customer with ID %s.", e.Owner, e.StripeID)
}

// StatusCode is 409 Conflict.
func (e *CustomerAlreadyCreatedError) StatusCode() int { return http.StatusConflict }
