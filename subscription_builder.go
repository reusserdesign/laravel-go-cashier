package cashier

import (
	"context"
	"errors"
	"time"

	"github.com/stripe/stripe-go/v87"

	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/model"
)

// ErrNoPrices is returned when starting a subscription without a price.
var ErrNoPrices = errors.New("cashier: at least one price is required when starting subscriptions")

// SubscriptionBuilder starts a subscription: Laravel Cashier's
// SubscriptionBuilder. Get one with [Billable.NewSubscription].
type SubscriptionBuilder[U any] struct {
	owner *Billable[U]
	kind  string
	// items holds each price's item, in the order they were added; a price
	// added again replaces its item.
	items              []*stripe.SubscriptionCreateItemParams
	trialExpires       *time.Time
	skipTrial          bool
	billingCycleAnchor *int64
	billingThresholds  *stripe.SubscriptionCreateBillingThresholdsParams
	metadata           map[string]string

	change  changeOptions
	coupons couponOptions
	tax     taxOptions
}

// NewSubscription starts building a subscription of type kind, such as
// default, to prices.
func (b *Billable[U]) NewSubscription(kind string, prices ...string) *SubscriptionBuilder[U] {
	builder := &SubscriptionBuilder[U]{owner: b, kind: kind, coupons: b.coupons, tax: b.tax}
	for _, price := range prices {
		builder.Price(price, 1)
	}

	return builder
}

// Price adds price with quantity.
func (s *SubscriptionBuilder[U]) Price(price string, quantity int64) *SubscriptionBuilder[U] {
	return s.Item(&stripe.SubscriptionCreateItemParams{Price: stripe.String(price), Quantity: stripe.Int64(quantity)})
}

// MeteredPrice adds a metered price, which has no quantity.
func (s *SubscriptionBuilder[U]) MeteredPrice(price string) *SubscriptionBuilder[U] {
	return s.Item(&stripe.SubscriptionCreateItemParams{Price: stripe.String(price)})
}

// Item adds an item with any of Stripe's options, such as PriceData. The
// owner's tax rates for its price are added unless it has some.
func (s *SubscriptionBuilder[U]) Item(item *stripe.SubscriptionCreateItemParams) *SubscriptionBuilder[U] {
	price := stripe.StringValue(item.Price)
	if price != "" && item.TaxRates == nil {
		if rates := s.owner.PriceTaxRates()[price]; len(rates) > 0 {
			item.TaxRates = stripe.StringSlice(rates)
		}
	}
	for i, existing := range s.items {
		if price != "" && stripe.StringValue(existing.Price) == price {
			s.items[i] = item

			return s
		}
	}
	s.items = append(s.items, item)

	return s
}

// Quantity sets the quantity of price, or of the only price when price is "".
func (s *SubscriptionBuilder[U]) Quantity(quantity int64, price string) (*SubscriptionBuilder[U], error) {
	if price == "" {
		switch len(s.items) {
		case 0:
			return s, errors.New("cashier: no price specified for quantity update")
		case 1:
			price = stripe.StringValue(s.items[0].Price)
		default:
			return s, errors.New("cashier: price is required when creating subscriptions with multiple prices")
		}
	}

	return s.Price(price, quantity), nil
}

// TrialDays gives the subscription a trial of days from now.
func (s *SubscriptionBuilder[U]) TrialDays(ctx context.Context, days int) *SubscriptionBuilder[U] {
	until := date.Now(ctx).AddDate(0, 0, days).Truncate(time.Second)
	s.trialExpires = &until

	return s
}

// TrialUntil gives the subscription a trial until t.
func (s *SubscriptionBuilder[U]) TrialUntil(t time.Time) *SubscriptionBuilder[U] {
	t = t.Truncate(time.Second)
	s.trialExpires = &t

	return s
}

// SkipTrial starts the subscription without the price's trial.
func (s *SubscriptionBuilder[U]) SkipTrial() *SubscriptionBuilder[U] {
	s.skipTrial = true

	return s
}

// AnchorBillingCycleOn starts the billing cycle at t.
func (s *SubscriptionBuilder[U]) AnchorBillingCycleOn(t time.Time) *SubscriptionBuilder[U] {
	s.billingCycleAnchor = stripe.Int64(t.Unix())

	return s
}

// WithBillingThresholds sets the subscription's billing thresholds.
func (s *SubscriptionBuilder[U]) WithBillingThresholds(thresholds *stripe.SubscriptionCreateBillingThresholdsParams) *SubscriptionBuilder[U] {
	s.billingThresholds = thresholds

	return s
}

// WithMetadata sets the subscription's metadata.
func (s *SubscriptionBuilder[U]) WithMetadata(metadata map[string]string) *SubscriptionBuilder[U] {
	s.metadata = metadata

	return s
}

// WithCoupon applies a coupon.
func (s *SubscriptionBuilder[U]) WithCoupon(coupon string) *SubscriptionBuilder[U] {
	s.coupons.coupon = coupon

	return s
}

// WithPromotionCode applies a promotion code, by its ID.
func (s *SubscriptionBuilder[U]) WithPromotionCode(promotionCode string) *SubscriptionBuilder[U] {
	s.coupons.promotionCode = promotionCode

	return s
}

// AllowPromotionCodes lets the customer type a promotion code at Checkout.
func (s *SubscriptionBuilder[U]) AllowPromotionCodes() *SubscriptionBuilder[U] {
	s.coupons.allowPromotionCodes = true

	return s
}

// WithTaxIPAddress gives Stripe Tax the customer's IP address.
func (s *SubscriptionBuilder[U]) WithTaxIPAddress(ip string) *SubscriptionBuilder[U] {
	s.tax.ipAddress = ip

	return s
}

// WithTaxAddress gives Stripe Tax the customer's estimated address.
func (s *SubscriptionBuilder[U]) WithTaxAddress(country, postalCode, state string) *SubscriptionBuilder[U] {
	s.tax.setAddress(country, postalCode, state)

	return s
}

// CollectTaxIDs asks for the customer's tax ID at Checkout.
func (s *SubscriptionBuilder[U]) CollectTaxIDs() *SubscriptionBuilder[U] {
	s.tax.collectTaxIDs = true

	return s
}

// DefaultIncomplete leaves the subscription incomplete when its first
// payment fails, until it's confirmed. It's the default.
func (s *SubscriptionBuilder[U]) DefaultIncomplete() *SubscriptionBuilder[U] {
	s.change.paymentBehavior = PaymentBehaviorDefaultIncomplete

	return s
}

// AllowPaymentFailures starts the subscription even if its payment fails.
func (s *SubscriptionBuilder[U]) AllowPaymentFailures() *SubscriptionBuilder[U] {
	s.change.paymentBehavior = PaymentBehaviorAllowIncomplete

	return s
}

// ErrorIfPaymentFails refuses to start the subscription if its payment fails.
func (s *SubscriptionBuilder[U]) ErrorIfPaymentFails() *SubscriptionBuilder[U] {
	s.change.paymentBehavior = PaymentBehaviorErrorIfIncomplete

	return s
}

// NoProrate starts the subscription without prorating to the anchor.
func (s *SubscriptionBuilder[U]) NoProrate() *SubscriptionBuilder[U] {
	s.change.prorationBehavior = ProrationNone

	return s
}

// IgnoreIncompletePayments returns the subscription without confirming an
// incomplete first payment, or returning an [IncompletePaymentError].
func (s *SubscriptionBuilder[U]) IgnoreIncompletePayments() *SubscriptionBuilder[U] {
	s.change.ignoreIncomplete = true

	return s
}

// WithPaymentConfirmationOptions are passed to Stripe when the first
// payment needs confirming.
func (s *SubscriptionBuilder[U]) WithPaymentConfirmationOptions(params *stripe.PaymentIntentConfirmParams) *SubscriptionBuilder[U] {
	s.change.confirmationOptions = params

	return s
}

// Items returns the items the subscription will start with.
func (s *SubscriptionBuilder[U]) Items() []*stripe.SubscriptionCreateItemParams {
	return s.items
}

// Add starts the subscription without a new payment method, charging the
// customer's default one.
func (s *SubscriptionBuilder[U]) Add(ctx context.Context, customer *stripe.CustomerCreateParams, params *stripe.SubscriptionCreateParams) (*Subscription, error) {
	return s.CreateWith(ctx, "", customer, params)
}

// Create starts the subscription, making paymentMethod the customer's
// default first when it isn't "".
func (s *SubscriptionBuilder[U]) Create(ctx context.Context, paymentMethod string) (*Subscription, error) {
	return s.CreateWith(ctx, paymentMethod, nil, nil)
}

// CreateWith starts the subscription with options for a new customer and for
// the subscription; either may be nil.
func (s *SubscriptionBuilder[U]) CreateWith(ctx context.Context, paymentMethod string, customer *stripe.CustomerCreateParams, params *stripe.SubscriptionCreateParams) (*Subscription, error) {
	if len(s.items) == 0 {
		return nil, ErrNoPrices
	}
	stripeCustomer, err := s.owner.CreateOrGetStripeCustomer(ctx, customer)
	if err != nil {
		return nil, err
	}
	if paymentMethod != "" {
		if _, err := s.owner.UpdateDefaultPaymentMethod(ctx, paymentMethod); err != nil {
			return nil, err
		}
	}
	stripeSubscription, err := Stripe(ctx).V1Subscriptions.Create(ctx, s.payload(ctx, stripeCustomer.ID, params))
	if err != nil {
		return nil, err
	}
	subscription, err := s.createSubscription(ctx, stripeSubscription)
	if err != nil {
		return nil, err
	}

	return subscription, subscription.handlePaymentFailure(ctx, &s.change, paymentMethod)
}

// CreateAndSendInvoice starts the subscription, sending the customer an
// invoice to pay, due in 30 days unless params say otherwise.
func (s *SubscriptionBuilder[U]) CreateAndSendInvoice(ctx context.Context, customer *stripe.CustomerCreateParams, params *stripe.SubscriptionCreateParams) (*Subscription, error) {
	if params == nil {
		params = &stripe.SubscriptionCreateParams{}
	}
	if params.DaysUntilDue == nil {
		params.DaysUntilDue = stripe.Int64(30)
	}
	params.CollectionMethod = stripe.String("send_invoice")

	return s.CreateWith(ctx, "", customer, params)
}

func (s *SubscriptionBuilder[U]) payload(ctx context.Context, customer string, params *stripe.SubscriptionCreateParams) *stripe.SubscriptionCreateParams {
	if params == nil {
		params = &stripe.SubscriptionCreateParams{}
	}
	params.Customer = stripe.String(customer)
	if params.AutomaticTax == nil {
		params.AutomaticTax = s.tax.subscriptionAutomaticTax(ctx)
	}
	if params.BillingCycleAnchor == nil {
		params.BillingCycleAnchor = s.billingCycleAnchor
	}
	if params.BillingMode == nil {
		params.BillingMode = &stripe.SubscriptionCreateBillingModeParams{Type: stripe.String("classic")}
	}
	if params.BillingThresholds == nil {
		params.BillingThresholds = s.billingThresholds
	}
	params.AddExpand("latest_invoice.confirmation_secret")
	if params.Metadata == nil && len(s.metadata) > 0 {
		params.Metadata = s.metadata
	}
	if params.Items == nil {
		params.Items = s.items
	}
	if params.PaymentBehavior == nil {
		params.PaymentBehavior = stripe.String(s.change.payment())
	}
	if params.ProrationBehavior == nil {
		params.ProrationBehavior = stripe.String(s.change.proration())
	}
	if params.TrialEnd == nil && params.TrialEndNow == nil {
		switch {
		case s.skipTrial:
			params.TrialEndNow = stripe.Bool(true)
		case s.trialExpires != nil:
			params.TrialEnd = stripe.Int64(s.trialExpires.Unix())
		}
	}
	if params.OffSession == nil {
		params.OffSession = stripe.Bool(true)
	}
	if params.Discounts == nil {
		params.Discounts = s.coupons.subscriptionDiscounts()
	}
	if rates := s.owner.TaxRates(); params.DefaultTaxRates == nil && len(rates) > 0 {
		params.DefaultTaxRates = stripe.StringSlice(rates)
	}

	return params
}

// createSubscription records a subscription Stripe started, unless it's
// recorded already, as the webhook may have done.
func (s *SubscriptionBuilder[U]) createSubscription(ctx context.Context, stripeSubscription *stripe.Subscription) (*Subscription, error) {
	existing, err := model.Query[Subscription]().WhereEq("stripe_id", stripeSubscription.ID).First(ctx)
	if err == nil {
		return &existing, nil
	}
	if !db.IsNotFound(err) {
		return nil, err
	}
	userID, err := s.owner.key()
	if err != nil {
		return nil, err
	}
	subscription := Subscription{
		UserID:       userID,
		Type:         s.kind,
		StripeID:     stripeSubscription.ID,
		StripeStatus: string(stripeSubscription.Status),
	}
	if stripeSubscription.Items != nil && len(stripeSubscription.Items.Data) == 1 {
		first := stripeSubscription.Items.Data[0]
		subscription.StripePrice = stripe.String(first.Price.ID)
		subscription.Quantity = quantityPointer(first)
	}
	if !s.skipTrial {
		subscription.TrialEndsAt = s.trialExpires
	}
	if err := model.Create(ctx, &subscription); err != nil {
		return nil, err
	}
	subscription.change, subscription.coupons = s.change, s.coupons
	if err := subscription.syncItems(ctx, stripeSubscription, true); err != nil {
		return nil, err
	}

	return &subscription, nil
}

// Checkout starts the subscription through a Stripe Checkout session.
// session and customer may be nil. A trial lasts at least 48 hours, since a
// session stays open for 24.
func (s *SubscriptionBuilder[U]) Checkout(ctx context.Context, session *stripe.CheckoutSessionCreateParams, customer *stripe.CustomerCreateParams) (*Checkout, error) {
	if len(s.items) == 0 {
		return nil, ErrNoPrices
	}
	var trialEnd *int64
	if !s.skipTrial && s.trialExpires != nil {
		minimum := date.Now(ctx).Add(48*time.Hour + 10*time.Second)
		end := *s.trialExpires
		if end.Before(minimum) {
			end = minimum
		}
		trialEnd = stripe.Int64(end.Unix())
	}
	var anchor *int64
	if trialEnd == nil {
		anchor = s.billingCycleAnchor
	}

	if session == nil {
		session = &stripe.CheckoutSessionCreateParams{}
	}
	for _, item := range s.items {
		session.LineItems = append(session.LineItems, &stripe.CheckoutSessionCreateLineItemParams{
			Price: item.Price, Quantity: item.Quantity, TaxRates: item.TaxRates,
		})
	}
	session.Mode = stripe.String(string(stripe.CheckoutSessionModeSubscription))
	if session.SubscriptionData == nil {
		session.SubscriptionData = &stripe.CheckoutSessionCreateSubscriptionDataParams{}
	}
	data := session.SubscriptionData
	if rates := s.owner.TaxRates(); data.DefaultTaxRates == nil && len(rates) > 0 {
		data.DefaultTaxRates = stripe.StringSlice(rates)
	}
	if data.TrialEnd == nil {
		data.TrialEnd = trialEnd
	}
	if data.BillingCycleAnchor == nil && anchor != nil {
		data.BillingCycleAnchor = anchor
		data.ProrationBehavior = stripe.String(s.change.proration())
	}
	if data.Metadata == nil {
		data.Metadata = map[string]string{}
	}
	for key, value := range s.metadata {
		data.Metadata[key] = value
	}
	data.Metadata["name"], data.Metadata["type"] = s.kind, s.kind

	builder := &CheckoutBuilder{owner: s.owner, coupons: s.coupons, tax: s.tax}

	return builder.Create(ctx, nil, session, customer)
}
