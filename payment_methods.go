package cashier

import (
	"context"
	"fmt"

	"github.com/stripe/stripe-go/v87"

	"go.laravel.com/db"
)

// InvalidPaymentMethodError is a payment method that belongs to another
// customer.
type InvalidPaymentMethodError struct {
	PaymentMethod string
	Owner         string
}

func (e *InvalidPaymentMethodError) Error() string {
	return fmt.Sprintf("The payment method %q's customer does not belong to this customer %q.", e.PaymentMethod, e.Owner)
}

// CreateSetupIntent creates a setup intent, which Stripe.js uses to collect
// a payment method for later, for the customer once they are one.
func (b *Billable[U]) CreateSetupIntent(ctx context.Context, params *stripe.SetupIntentCreateParams) (*stripe.SetupIntent, error) {
	if params == nil {
		params = &stripe.SetupIntentCreateParams{}
	}
	if b.HasStripeID() {
		params.Customer = stripe.String(b.StripeID())
	}

	return Stripe(ctx).V1SetupIntents.Create(ctx, params)
}

// FindSetupIntent retrieves a setup intent.
func (b *Billable[U]) FindSetupIntent(ctx context.Context, id string, params *stripe.SetupIntentRetrieveParams) (*stripe.SetupIntent, error) {
	if params == nil {
		params = &stripe.SetupIntentRetrieveParams{}
	}

	return Stripe(ctx).V1SetupIntents.Retrieve(ctx, id, params)
}

// HasDefaultPaymentMethod reports whether the user has a default payment
// method on record.
func (b *Billable[U]) HasDefaultPaymentMethod() bool {
	return b.customer.PMType != nil && *b.customer.PMType != ""
}

// HasPaymentMethod reports whether the customer has a payment method, of
// kind when it isn't "", such as card.
func (b *Billable[U]) HasPaymentMethod(ctx context.Context, kind string) (bool, error) {
	methods, err := b.PaymentMethods(ctx, kind, nil)

	return len(methods) > 0, err
}

// PaymentMethods lists the customer's payment methods, of kind when it isn't
// "", up to 24 unless params say otherwise.
func (b *Billable[U]) PaymentMethods(ctx context.Context, kind string, params *stripe.PaymentMethodListParams) ([]*stripe.PaymentMethod, error) {
	if !b.HasStripeID() {
		return nil, nil
	}
	if params == nil {
		params = &stripe.PaymentMethodListParams{}
	}
	params.Customer = stripe.String(b.StripeID())
	if kind != "" {
		params.Type = stripe.String(kind)
	}
	if params.Limit == nil {
		params.Limit = stripe.Int64(24)
	}
	params.Single = true
	list := Stripe(ctx).V1PaymentMethods.List(ctx, params)

	return list.Data(), list.Err()
}

// AddPaymentMethod attaches a payment method to the customer.
func (b *Billable[U]) AddPaymentMethod(ctx context.Context, paymentMethod string) (*stripe.PaymentMethod, error) {
	if err := b.assertCustomerExists(); err != nil {
		return nil, err
	}
	method, err := Stripe(ctx).V1PaymentMethods.Retrieve(ctx, paymentMethod, &stripe.PaymentMethodRetrieveParams{})
	if err != nil {
		return nil, err
	}

	return b.attach(ctx, method)
}

func (b *Billable[U]) attach(ctx context.Context, method *stripe.PaymentMethod) (*stripe.PaymentMethod, error) {
	if method.Customer != nil && method.Customer.ID == b.StripeID() {
		return method, nil
	}

	return Stripe(ctx).V1PaymentMethods.Attach(ctx, method.ID, &stripe.PaymentMethodAttachParams{Customer: stripe.String(b.StripeID())})
}

// DeletePaymentMethod detaches one of the customer's payment methods,
// forgetting it on the user when it was their default. A payment method of
// another customer is left alone.
func (b *Billable[U]) DeletePaymentMethod(ctx context.Context, paymentMethod string) error {
	if err := b.assertCustomerExists(); err != nil {
		return err
	}
	method, err := Stripe(ctx).V1PaymentMethods.Retrieve(ctx, paymentMethod, &stripe.PaymentMethodRetrieveParams{})
	if err != nil {
		return err
	}
	if method.Customer == nil || method.Customer.ID != b.StripeID() {
		return nil
	}
	customer, err := b.AsStripeCustomer(ctx)
	if err != nil {
		return err
	}
	if _, err := Stripe(ctx).V1PaymentMethods.Detach(ctx, method.ID, &stripe.PaymentMethodDetachParams{}); err != nil {
		return err
	}
	if defaultPaymentMethodID(customer) == method.ID {
		return b.save(ctx, db.Values{"pm_type": nil, "pm_last_four": nil})
	}

	return nil
}

func defaultPaymentMethodID(customer *stripe.Customer) string {
	if customer.InvoiceSettings == nil || customer.InvoiceSettings.DefaultPaymentMethod == nil {
		return ""
	}

	return customer.InvoiceSettings.DefaultPaymentMethod.ID
}

// DefaultPaymentMethod returns the customer's default payment method, or
// nil. A customer without one may still have a legacy default source, which
// DefaultSource returns.
func (b *Billable[U]) DefaultPaymentMethod(ctx context.Context) (*stripe.PaymentMethod, error) {
	method, _, err := b.defaultPaymentMethodOrSource(ctx)

	return method, err
}

func (b *Billable[U]) defaultPaymentMethodOrSource(ctx context.Context) (*stripe.PaymentMethod, *stripe.PaymentSource, error) {
	if !b.HasStripeID() {
		return nil, nil, nil
	}
	customer, err := b.AsStripeCustomer(ctx, "default_source", "invoice_settings.default_payment_method")
	if err != nil {
		return nil, nil, err
	}
	if customer.InvoiceSettings != nil && customer.InvoiceSettings.DefaultPaymentMethod != nil {
		return customer.InvoiceSettings.DefaultPaymentMethod, nil, nil
	}

	return nil, customer.DefaultSource, nil
}

// DefaultSource returns the customer's legacy default source, from before
// payment methods, or nil.
func (b *Billable[U]) DefaultSource(ctx context.Context) (*stripe.PaymentSource, error) {
	_, source, err := b.defaultPaymentMethodOrSource(ctx)

	return source, err
}

// UpdateDefaultPaymentMethod attaches a payment method to the customer, makes
// it their default, and records its brand and last four digits on the user.
func (b *Billable[U]) UpdateDefaultPaymentMethod(ctx context.Context, paymentMethod string) (*stripe.PaymentMethod, error) {
	if err := b.assertCustomerExists(); err != nil {
		return nil, err
	}
	customer, err := b.AsStripeCustomer(ctx)
	if err != nil {
		return nil, err
	}
	method, err := Stripe(ctx).V1PaymentMethods.Retrieve(ctx, paymentMethod, &stripe.PaymentMethodRetrieveParams{})
	if err != nil {
		return nil, err
	}
	if method.ID == defaultPaymentMethodID(customer) {
		return method, nil
	}
	if method, err = b.attach(ctx, method); err != nil {
		return nil, err
	}
	_, err = b.UpdateStripeCustomer(ctx, &stripe.CustomerUpdateParams{
		InvoiceSettings: &stripe.CustomerUpdateInvoiceSettingsParams{DefaultPaymentMethod: stripe.String(method.ID)},
	})
	if err != nil {
		return nil, err
	}

	return method, b.save(ctx, paymentMethodDetails(method))
}

// UpdateDefaultPaymentMethodFromStripe copies the brand and last four digits
// of the customer's default payment method, or legacy source, from Stripe.
func (b *Billable[U]) UpdateDefaultPaymentMethodFromStripe(ctx context.Context) error {
	method, source, err := b.defaultPaymentMethodOrSource(ctx)
	if err != nil {
		return err
	}
	switch {
	case method != nil:
		return b.save(ctx, paymentMethodDetails(method))
	case source != nil:
		return b.save(ctx, sourceDetails(source))
	}

	return b.save(ctx, db.Values{"pm_type": nil, "pm_last_four": nil})
}

// paymentMethodDetails are the pm_type and pm_last_four of method.
func paymentMethodDetails(method *stripe.PaymentMethod) db.Values {
	values := db.Values{"pm_type": string(method.Type), "pm_last_four": nil}
	switch {
	case method.Type == stripe.PaymentMethodTypeCard && method.Card != nil:
		values["pm_type"], values["pm_last_four"] = string(method.Card.Brand), method.Card.Last4
	case method.SEPADebit != nil:
		values["pm_last_four"] = method.SEPADebit.Last4
	case method.USBankAccount != nil:
		values["pm_last_four"] = method.USBankAccount.Last4
	case method.AUBECSDebit != nil:
		values["pm_last_four"] = method.AUBECSDebit.Last4
	case method.BACSDebit != nil:
		values["pm_last_four"] = method.BACSDebit.Last4
	case method.ACSSDebit != nil:
		values["pm_last_four"] = method.ACSSDebit.Last4
	}

	return values
}

// sourceDetails are the pm_type and pm_last_four of a legacy source.
func sourceDetails(source *stripe.PaymentSource) db.Values {
	switch {
	case source.Card != nil:
		return db.Values{"pm_type": string(source.Card.Brand), "pm_last_four": source.Card.Last4}
	case source.BankAccount != nil:
		return db.Values{"pm_type": "Bank Account", "pm_last_four": source.BankAccount.Last4}
	}

	return db.Values{"pm_type": nil, "pm_last_four": nil}
}

// DeletePaymentMethods detaches every one of the customer's payment
// methods, of kind when it isn't "", then syncs the default from Stripe.
func (b *Billable[U]) DeletePaymentMethods(ctx context.Context, kind string) error {
	methods, err := b.PaymentMethods(ctx, kind, nil)
	if err != nil {
		return err
	}
	for _, method := range methods {
		if _, err := Stripe(ctx).V1PaymentMethods.Detach(ctx, method.ID, &stripe.PaymentMethodDetachParams{}); err != nil {
			return err
		}
	}

	return b.UpdateDefaultPaymentMethodFromStripe(ctx)
}

// FindPaymentMethod retrieves a payment method of the customer's, or returns
// nil when Stripe doesn't know it. One of another customer's is an
// [InvalidPaymentMethodError].
func (b *Billable[U]) FindPaymentMethod(ctx context.Context, paymentMethod string) (*stripe.PaymentMethod, error) {
	method, err := Stripe(ctx).V1PaymentMethods.Retrieve(ctx, paymentMethod, &stripe.PaymentMethodRetrieveParams{})
	if isInvalidRequest(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if method.Customer == nil || method.Customer.ID != b.StripeID() {
		return nil, &InvalidPaymentMethodError{PaymentMethod: method.ID, Owner: b.StripeID()}
	}

	return method, nil
}
