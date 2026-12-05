package cashier

import (
	"context"
	"strconv"

	"github.com/shopspring/decimal"
	"github.com/stripe/stripe-go/v87"
)

// Charge charges amount, in the currency's smallest unit, to paymentMethod
// straight away. A payment that needs the customer is returned with an
// [IncompletePaymentError].
func (b *Billable[U]) Charge(ctx context.Context, amount int64, paymentMethod string, params *stripe.PaymentIntentCreateParams) (*Payment, error) {
	if params == nil {
		params = &stripe.PaymentIntentCreateParams{}
	}
	if params.ConfirmationMethod == nil {
		params.ConfirmationMethod = stripe.String("automatic")
	}
	if params.Confirm == nil {
		params.Confirm = stripe.Bool(true)
	}
	params.PaymentMethod = stripe.String(paymentMethod)
	payment, err := b.CreatePayment(ctx, amount, params)
	if err != nil {
		return nil, err
	}

	return payment, payment.Validate()
}

// Pay creates a payment for amount that the customer completes with any of
// the payment methods turned on in Stripe's dashboard, using the payment's
// client secret.
func (b *Billable[U]) Pay(ctx context.Context, amount int64, params *stripe.PaymentIntentCreateParams) (*Payment, error) {
	if params == nil {
		params = &stripe.PaymentIntentCreateParams{}
	}
	params.AutomaticPaymentMethods = &stripe.PaymentIntentCreateAutomaticPaymentMethodsParams{Enabled: stripe.Bool(true)}

	return b.CreatePayment(ctx, amount, params)
}

// PayWith creates a payment for amount that the customer completes with one
// of paymentMethods, such as card.
func (b *Billable[U]) PayWith(ctx context.Context, amount int64, paymentMethods []string, params *stripe.PaymentIntentCreateParams) (*Payment, error) {
	if params == nil {
		params = &stripe.PaymentIntentCreateParams{}
	}
	// Stripe's API version no longer lists payment_method_types among the
	// typed parameters, but still takes it.
	for i, method := range paymentMethods {
		params.AddExtra("payment_method_types["+strconv.Itoa(i)+"]", method)
	}
	params.AutomaticPaymentMethods = nil

	return b.CreatePayment(ctx, amount, params)
}

// CreatePayment creates a payment intent for amount, for the customer once
// they are one, in their currency unless params name another.
func (b *Billable[U]) CreatePayment(ctx context.Context, amount int64, params *stripe.PaymentIntentCreateParams) (*Payment, error) {
	if params == nil {
		params = &stripe.PaymentIntentCreateParams{}
	}
	if params.Currency == nil {
		params.Currency = stripe.String(b.PreferredCurrency(ctx))
	}
	params.Amount = stripe.Int64(amount)
	if b.HasStripeID() {
		params.Customer = stripe.String(b.StripeID())
	}
	intent, err := Stripe(ctx).V1PaymentIntents.Create(ctx, params)
	if err != nil {
		return nil, err
	}

	return NewPayment(intent), nil
}

// FindPayment retrieves a payment, or returns nil when Stripe doesn't know
// it.
func (b *Billable[U]) FindPayment(ctx context.Context, id string) (*Payment, error) {
	intent, err := Stripe(ctx).V1PaymentIntents.Retrieve(ctx, id, &stripe.PaymentIntentRetrieveParams{})
	if isInvalidRequest(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	return NewPayment(intent), nil
}

// Refund refunds a payment intent, in full unless params set an amount.
func (b *Billable[U]) Refund(ctx context.Context, paymentIntent string, params *stripe.RefundCreateParams) (*stripe.Refund, error) {
	if params == nil {
		params = &stripe.RefundCreateParams{}
	}
	params.PaymentIntent = stripe.String(paymentIntent)

	return Stripe(ctx).V1Refunds.Create(ctx, params)
}

// Checkout starts a Stripe Checkout session for items, for the customer.
// session and customer may be nil.
func (b *Billable[U]) Checkout(ctx context.Context, items []CheckoutItem, session *stripe.CheckoutSessionCreateParams, customer *stripe.CustomerCreateParams) (*Checkout, error) {
	builder := &CheckoutBuilder{owner: b, coupons: b.coupons, tax: b.tax}

	return builder.Create(ctx, items, session, customer)
}

// CheckoutCharge starts a Stripe Checkout session for a one-off product
// named name, of quantity at amount each.
func (b *Billable[U]) CheckoutCharge(ctx context.Context, amount int64, name string, quantity int64, session *stripe.CheckoutSessionCreateParams, customer *stripe.CustomerCreateParams) (*Checkout, error) {
	item := &stripe.CheckoutSessionCreateLineItemParams{
		PriceData: &stripe.CheckoutSessionCreateLineItemPriceDataParams{
			Currency:          stripe.String(b.PreferredCurrency(ctx)),
			ProductData:       &stripe.CheckoutSessionCreateLineItemPriceDataProductDataParams{Name: stripe.String(name)},
			UnitAmountDecimal: decimalOf(amount),
		},
		Quantity: stripe.Int64(max(quantity, 1)),
	}

	return b.Checkout(ctx, []CheckoutItem{{Item: item}}, session, customer)
}

// WithCoupon applies a coupon to the user's next checkout or subscription.
func (b *Billable[U]) WithCoupon(coupon string) *Billable[U] {
	b.coupons.coupon = coupon

	return b
}

// WithPromotionCode applies a promotion code, by its ID, to the user's next
// checkout or subscription.
func (b *Billable[U]) WithPromotionCode(promotionCode string) *Billable[U] {
	b.coupons.promotionCode = promotionCode

	return b
}

// AllowPromotionCodes lets the user type a promotion code at Checkout.
func (b *Billable[U]) AllowPromotionCodes() *Billable[U] {
	b.coupons.allowPromotionCodes = true

	return b
}

// WithTaxIPAddress gives Stripe Tax the user's IP address.
func (b *Billable[U]) WithTaxIPAddress(ip string) *Billable[U] {
	b.tax.ipAddress = ip

	return b
}

// WithTaxAddress gives Stripe Tax the user's estimated address.
func (b *Billable[U]) WithTaxAddress(country, postalCode, state string) *Billable[U] {
	b.tax.setAddress(country, postalCode, state)

	return b
}

// CollectTaxIDs asks for the user's tax ID at Checkout.
func (b *Billable[U]) CollectTaxIDs() *Billable[U] {
	b.tax.collectTaxIDs = true

	return b
}

func decimalOf(amount int64) *decimal.Decimal {
	value := decimal.NewFromInt(amount)

	return &value
}
