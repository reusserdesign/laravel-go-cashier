package cashier

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/stripe/stripe-go/v87"
)

// Payment wraps a Stripe payment intent: Laravel Cashier's Payment.
type Payment struct {
	intent *stripe.PaymentIntent
}

// NewPayment wraps intent.
func NewPayment(intent *stripe.PaymentIntent) *Payment {
	return &Payment{intent: intent}
}

// ID is the payment intent's ID.
func (p *Payment) ID() string {
	return p.intent.ID
}

// Status is the payment intent's status.
func (p *Payment) Status() stripe.PaymentIntentStatus {
	return p.intent.Status
}

// Amount is the payment's amount, formatted.
func (p *Payment) Amount(ctx context.Context) string {
	return From(ctx).FormatAmount(p.intent.Amount, string(p.intent.Currency))
}

// RawAmount is the payment's amount in the currency's smallest unit.
func (p *Payment) RawAmount() int64 {
	return p.intent.Amount
}

// ClientSecret is the secret Stripe.js confirms the payment with.
func (p *Payment) ClientSecret() string {
	return p.intent.ClientSecret
}

// RequiresPaymentMethod reports whether the customer must give a payment
// method, such as after a card was declined.
func (p *Payment) RequiresPaymentMethod() bool {
	return p.intent.Status == stripe.PaymentIntentStatusRequiresPaymentMethod
}

// RequiresAction reports whether the customer must take a step, such as 3D
// Secure.
func (p *Payment) RequiresAction() bool {
	return p.intent.Status == stripe.PaymentIntentStatusRequiresAction
}

// RequiresConfirmation reports whether the payment must be confirmed.
func (p *Payment) RequiresConfirmation() bool {
	return p.intent.Status == stripe.PaymentIntentStatusRequiresConfirmation
}

// RequiresCapture reports whether an authorized payment waits to be
// captured.
func (p *Payment) RequiresCapture() bool {
	return p.intent.Status == stripe.PaymentIntentStatusRequiresCapture
}

// IsCanceled reports whether the payment was canceled.
func (p *Payment) IsCanceled() bool {
	return p.intent.Status == stripe.PaymentIntentStatusCanceled
}

// IsSucceeded reports whether the payment succeeded.
func (p *Payment) IsSucceeded() bool {
	return p.intent.Status == stripe.PaymentIntentStatusSucceeded
}

// IsProcessing reports whether the payment is still processing.
func (p *Payment) IsProcessing() bool {
	return p.intent.Status == stripe.PaymentIntentStatusProcessing
}

// Validate returns an [IncompletePaymentError] when the payment needs a
// payment method, an action, or confirmation.
func (p *Payment) Validate() error {
	switch {
	case p.RequiresPaymentMethod():
		return &IncompletePaymentError{Payment: p, msg: "The payment attempt failed because of an invalid payment method."}
	case p.RequiresAction():
		return &IncompletePaymentError{Payment: p, msg: "The payment attempt failed because additional action is required before it can be completed."}
	case p.RequiresConfirmation():
		return &IncompletePaymentError{Payment: p, msg: "The payment attempt failed because it needs to be confirmed before it can be completed."}
	}

	return nil
}

// Capture captures an authorized payment.
func (p *Payment) Capture(ctx context.Context, params *stripe.PaymentIntentCaptureParams) error {
	intent, err := Stripe(ctx).V1PaymentIntents.Capture(ctx, p.intent.ID, params)
	if err == nil {
		p.intent = intent
	}

	return err
}

// Cancel cancels the payment.
func (p *Payment) Cancel(ctx context.Context, params *stripe.PaymentIntentCancelParams) error {
	intent, err := Stripe(ctx).V1PaymentIntents.Cancel(ctx, p.intent.ID, params)
	if err == nil {
		p.intent = intent
	}

	return err
}

// Confirm confirms the payment.
func (p *Payment) Confirm(ctx context.Context, params *stripe.PaymentIntentConfirmParams) error {
	intent, err := Stripe(ctx).V1PaymentIntents.Confirm(ctx, p.intent.ID, params)
	if err == nil {
		p.intent = intent
	}

	return err
}

// Customer returns the user the payment belongs to, a *U for the user type
// Cashier was installed for, or nil.
func (p *Payment) Customer(ctx context.Context) (any, error) {
	if p.intent.Customer == nil {
		return nil, nil
	}

	return From(ctx).FindBillable(ctx, p.intent.Customer.ID)
}

// Refresh retrieves the payment intent again, expanding the given fields.
func (p *Payment) Refresh(ctx context.Context, expand ...string) error {
	params := &stripe.PaymentIntentRetrieveParams{}
	for _, field := range expand {
		params.AddExpand(field)
	}
	intent, err := Stripe(ctx).V1PaymentIntents.Retrieve(ctx, p.intent.ID, params)
	if err == nil {
		p.intent = intent
	}

	return err
}

// AsStripePaymentIntent returns the payment intent.
func (p *Payment) AsStripePaymentIntent() *stripe.PaymentIntent {
	return p.intent
}

// MarshalJSON writes the payment intent.
func (p *Payment) MarshalJSON() ([]byte, error) {
	return json.Marshal(p.intent)
}

// IncompletePaymentError is a payment that needs the customer before it can
// complete: Laravel Cashier's IncompletePayment exception. Send the customer
// to the payment page to finish it:
//
//	var incomplete *cashier.IncompletePaymentError
//	if errors.As(err, &incomplete) {
//		return web.RedirectRoute("cashier.payment", incomplete.Payment.ID())
//	}
type IncompletePaymentError struct {
	Payment *Payment
	msg     string
}

func (e *IncompletePaymentError) Error() string { return e.msg }

// StatusCode is 402 Payment Required.
func (e *IncompletePaymentError) StatusCode() int { return http.StatusPaymentRequired }

// handlePaymentFailure confirms the payment a change to subscription left
// incomplete, with paymentMethod when it isn't "", and returns an
// IncompletePaymentError when it still needs the customer: Laravel Cashier's
// HandlesPaymentFailures concern.
func (s *Subscription) handlePaymentFailure(ctx context.Context, options *changeOptions, paymentMethod string) error {
	defer options.resetPaymentHandling()
	if options.ignoreIncomplete || !s.HasIncompletePayment() {
		return nil
	}
	payment, err := s.LatestPayment(ctx)
	if err != nil || payment == nil {
		return err
	}
	validation := payment.Validate()
	var incomplete *IncompletePaymentError
	if !errors.As(validation, &incomplete) {
		return validation
	}
	if !payment.RequiresConfirmation() {
		return validation
	}

	params := &stripe.PaymentIntentConfirmParams{}
	if options.confirmationOptions != nil {
		copied := *options.confirmationOptions
		params = &copied
	}
	if paymentMethod != "" {
		params.PaymentMethod = stripe.String(paymentMethod)
	}
	if err := payment.Confirm(ctx, params); err != nil && !isCardError(err) {
		return err
	}
	subscription, err := s.AsStripeSubscription(ctx)
	if err != nil {
		return err
	}
	if err := s.save(ctx, map[string]any{"stripe_status": string(subscription.Status)}); err != nil {
		return err
	}
	if s.HasIncompletePayment() {
		return payment.Validate()
	}

	return nil
}
