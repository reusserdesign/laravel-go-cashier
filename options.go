package cashier

import (
	"context"

	"github.com/stripe/stripe-go/v87"

	"go.laravel.com/urls"
)

// Payment behaviors: what Stripe does when a change to a subscription needs a
// payment that fails.
const (
	// PaymentBehaviorDefaultIncomplete leaves the subscription incomplete or
	// past due until the payment is confirmed. It's the default.
	PaymentBehaviorDefaultIncomplete = "default_incomplete"
	// PaymentBehaviorAllowIncomplete makes the change and leaves the payment
	// for later.
	PaymentBehaviorAllowIncomplete = "allow_incomplete"
	// PaymentBehaviorPendingIfIncomplete keeps the change pending until the
	// payment succeeds.
	PaymentBehaviorPendingIfIncomplete = "pending_if_incomplete"
	// PaymentBehaviorErrorIfIncomplete refuses the change.
	PaymentBehaviorErrorIfIncomplete = "error_if_incomplete"
)

// Proration behaviors: how Stripe charges for a change part way through a
// billing period.
const (
	// ProrationCreate adds prorations to the next invoice. It's the default.
	ProrationCreate = "create_prorations"
	// ProrationNone doesn't prorate.
	ProrationNone = "none"
	// ProrationAlwaysInvoice invoices the prorations straight away.
	ProrationAlwaysInvoice = "always_invoice"
)

// changeOptions are how a change to a subscription is paid for: Laravel
// Cashier's InteractsWithPaymentBehavior, Prorates and HandlesPaymentFailures
// concerns. The zero value is Cashier's defaults.
type changeOptions struct {
	paymentBehavior   string
	prorationBehavior string
	// ignoreIncomplete skips confirming a payment the change left incomplete.
	ignoreIncomplete    bool
	confirmationOptions *stripe.PaymentIntentConfirmParams
}

func (o *changeOptions) payment() string {
	if o.paymentBehavior == "" {
		return PaymentBehaviorDefaultIncomplete
	}

	return o.paymentBehavior
}

func (o *changeOptions) proration() string {
	if o.prorationBehavior == "" {
		return ProrationCreate
	}

	return o.prorationBehavior
}

// resetPaymentHandling forgets IgnoreIncompletePayments and the confirmation
// options once a change has used them, as Laravel Cashier does.
func (o *changeOptions) resetPaymentHandling() {
	o.ignoreIncomplete = false
	o.confirmationOptions = nil
}

// couponOptions are the discounts for a new subscription or checkout: Laravel
// Cashier's AllowsCoupons concern.
type couponOptions struct {
	coupon              string
	promotionCode       string
	allowPromotionCodes bool
}

func (o *couponOptions) subscriptionDiscounts() []*stripe.SubscriptionCreateDiscountParams {
	var discounts []*stripe.SubscriptionCreateDiscountParams
	if o.coupon != "" {
		discounts = append(discounts, &stripe.SubscriptionCreateDiscountParams{Coupon: stripe.String(o.coupon)})
	}
	if o.promotionCode != "" {
		discounts = append(discounts, &stripe.SubscriptionCreateDiscountParams{PromotionCode: stripe.String(o.promotionCode)})
	}

	return discounts
}

func (o *couponOptions) checkoutDiscounts() []*stripe.CheckoutSessionCreateDiscountParams {
	var discounts []*stripe.CheckoutSessionCreateDiscountParams
	if o.coupon != "" {
		discounts = append(discounts, &stripe.CheckoutSessionCreateDiscountParams{Coupon: stripe.String(o.coupon)})
	}
	if o.promotionCode != "" {
		discounts = append(discounts, &stripe.CheckoutSessionCreateDiscountParams{PromotionCode: stripe.String(o.promotionCode)})
	}

	return discounts
}

// taxOptions are what Stripe Tax needs to work out tax before a customer has
// an address: Laravel Cashier's HandlesTaxes concern.
type taxOptions struct {
	ipAddress     string
	country       string
	postalCode    string
	state         string
	collectTaxIDs bool
}

func (o *taxOptions) setAddress(country, postalCode, state string) {
	o.country, o.postalCode, o.state = country, postalCode, state
}

// automaticTaxEnabled reports whether Stripe Tax is on.
func automaticTaxEnabled(ctx context.Context) bool {
	return From(ctx).config.CalculateTaxes
}

func (o *taxOptions) subscriptionAutomaticTax(ctx context.Context) *stripe.SubscriptionCreateAutomaticTaxParams {
	if !automaticTaxEnabled(ctx) {
		return nil
	}

	return &stripe.SubscriptionCreateAutomaticTaxParams{Enabled: stripe.Bool(true)}
}

func (o *taxOptions) checkoutAutomaticTax(ctx context.Context) *stripe.CheckoutSessionCreateAutomaticTaxParams {
	if !automaticTaxEnabled(ctx) {
		return nil
	}

	return &stripe.CheckoutSessionCreateAutomaticTaxParams{Enabled: stripe.Bool(true)}
}

func (o *taxOptions) invoiceAutomaticTax(ctx context.Context) *stripe.InvoiceCreateAutomaticTaxParams {
	if !automaticTaxEnabled(ctx) {
		return nil
	}

	return &stripe.InvoiceCreateAutomaticTaxParams{Enabled: stripe.Bool(true)}
}

// previewAutomaticTax also gives Stripe the customer's IP address and
// estimated address, which a preview may use before the customer has one.
func (o *taxOptions) previewAutomaticTax(ctx context.Context) (*stripe.InvoiceCreatePreviewAutomaticTaxParams, *stripe.InvoiceCreatePreviewCustomerDetailsParams) {
	if !automaticTaxEnabled(ctx) {
		return nil, nil
	}
	tax := &stripe.InvoiceCreatePreviewAutomaticTaxParams{Enabled: stripe.Bool(true)}
	if o.ipAddress == "" && o.country == "" {
		return tax, nil
	}
	details := &stripe.InvoiceCreatePreviewCustomerDetailsParams{}
	if o.ipAddress != "" {
		details.Tax = &stripe.InvoiceCreatePreviewCustomerDetailsTaxParams{IPAddress: stripe.String(o.ipAddress)}
	}
	if o.country != "" {
		details.Address = &stripe.AddressParams{Country: stripe.String(o.country)}
		if o.postalCode != "" {
			details.Address.PostalCode = stripe.String(o.postalCode)
		}
		if o.state != "" {
			details.Address.State = stripe.String(o.state)
		}
	}

	return tax, details
}

// homeURL is the home route's URL, which Checkout and the billing portal come
// back to unless told otherwise, or the application's root when there's no
// route named home.
func homeURL(ctx context.Context) (string, error) {
	if urls.Has(ctx, "home") {
		return urls.Route(ctx, "home")
	}

	return urls.To(ctx, "/"), nil
}
