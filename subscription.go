package cashier

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/stripe/stripe-go/v87"

	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/model"
)

// DefaultType is the type of a subscription that isn't given one.
const DefaultType = "default"

// Subscription statuses, as Stripe reports them in stripe_status.
const (
	StatusActive            = "active"
	StatusCanceled          = "canceled"
	StatusIncomplete        = "incomplete"
	StatusIncompleteExpired = "incomplete_expired"
	StatusPastDue           = "past_due"
	StatusPaused            = "paused"
	StatusTrialing          = "trialing"
	StatusUnpaid            = "unpaid"
)

// Subscription is a row of the subscriptions table: one of a user's Stripe
// subscriptions, by type, such as default or a second product's. Its
// methods that change the subscription change it in Stripe, then save what
// Stripe answered.
type Subscription struct {
	model.Model

	ID     int64 `json:"id"`
	UserID int64 `json:"user_id"`
	// Type tells a user's subscriptions apart, such as default.
	Type         string `json:"type"`
	StripeID     string `json:"stripe_id" db:"stripe_id"`
	StripeStatus string `json:"stripe_status" db:"stripe_status"`
	// StripePrice is the price of a subscription with one, or nil when it has
	// several.
	StripePrice *string `json:"stripe_price" db:"stripe_price"`
	// Quantity is the quantity of a subscription with one price.
	Quantity    *int64     `json:"quantity"`
	TrialEndsAt *time.Time `json:"trial_ends_at" db:"trial_ends_at"`
	// EndsAt is when a canceled subscription ends, or ended.
	EndsAt    *time.Time `json:"ends_at" db:"ends_at"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`

	// Items are the subscription's prices.
	Items []SubscriptionItem `json:"items,omitzero" model:"has_many"`

	change             changeOptions
	coupons            couponOptions
	billingCycleAnchor *int64
	billingThresholds  *stripe.SubscriptionUpdateBillingThresholdsParams
}

// TableName is subscriptions.
func (Subscription) TableName() string { return "subscriptions" }

// SubscriptionUpdateError is a change Cashier refuses to make to a
// subscription, such as to one whose payment is incomplete: Laravel Cashier's
// SubscriptionUpdateFailure.
type SubscriptionUpdateError struct {
	msg string
}

func (e *SubscriptionUpdateError) Error() string { return e.msg }

func incompleteSubscription(s *Subscription) error {
	return &SubscriptionUpdateError{fmt.Sprintf("The subscription %q cannot be updated because its payment is incomplete.", s.StripeID)}
}

// ErrMultiplePrices is returned by the methods that need a price to act on,
// when the subscription has several and none was given.
var ErrMultiplePrices = errors.New("cashier: this method requires a price argument since the subscription has multiple prices")

// ErrNotOnGracePeriod is returned when resuming a subscription that isn't
// canceled and still running.
var ErrNotOnGracePeriod = errors.New("cashier: unable to resume subscription that is not within grace period")

// items returns the subscription's items, loading them on first use. A
// subscription whose items were loaded but matched none keeps them empty.
func (s *Subscription) items(ctx context.Context) ([]SubscriptionItem, error) {
	if !s.RelationLoaded("items") {
		if err := model.Load(ctx, s, "items"); err != nil {
			return nil, err
		}
	}

	return s.Items, nil
}

// reloadItems queries the items again, after a change to them.
func (s *Subscription) reloadItems(ctx context.Context) error {
	return model.Load(ctx, s, "items")
}

// HasMultiplePrices reports whether the subscription has more than one price.
func (s *Subscription) HasMultiplePrices() bool {
	return s.StripePrice == nil
}

// HasSinglePrice reports whether the subscription has one price.
func (s *Subscription) HasSinglePrice() bool {
	return !s.HasMultiplePrices()
}

// HasProduct reports whether one of the subscription's prices is for product.
// The items must be loaded, as [Billable.Subscriptions] loads them.
func (s *Subscription) HasProduct(product string) bool {
	for _, item := range s.Items {
		if item.StripeProduct == product {
			return true
		}
	}

	return false
}

// HasPrice reports whether price is one of the subscription's prices.
func (s *Subscription) HasPrice(price string) bool {
	if s.HasSinglePrice() {
		return *s.StripePrice == price
	}
	for _, item := range s.Items {
		if item.StripePrice == price {
			return true
		}
	}

	return false
}

// FindItemOrFail returns the subscription's item for price, or a
// *db.NotFoundError.
func (s *Subscription) FindItemOrFail(ctx context.Context, price string) (*SubscriptionItem, error) {
	item, err := model.Query[SubscriptionItem]().WhereEq("subscription_id", s.ID).WhereEq("stripe_price", price).First(ctx)
	if err != nil {
		return nil, err
	}
	item.subscription = s

	return &item, nil
}

// Valid reports whether the subscription is active, on trial, or canceled
// but still running.
func (s *Subscription) Valid(ctx context.Context) bool {
	return s.Active(ctx) || s.OnTrial(ctx) || s.OnGracePeriod(ctx)
}

// Incomplete reports whether the first payment hasn't been made.
func (s *Subscription) Incomplete() bool {
	return s.StripeStatus == StatusIncomplete
}

// PastDue reports whether a renewal payment failed.
func (s *Subscription) PastDue() bool {
	return s.StripeStatus == StatusPastDue
}

// Active reports whether the subscription is active: not ended, and not
// incomplete, past due or unpaid, unless the application keeps those active.
func (s *Subscription) Active(ctx context.Context) bool {
	cfg := From(ctx).config

	return !s.Ended(ctx) &&
		(!cfg.DeactivateIncomplete || s.StripeStatus != StatusIncomplete) &&
		s.StripeStatus != StatusIncompleteExpired &&
		(!cfg.DeactivatePastDue || s.StripeStatus != StatusPastDue) &&
		s.StripeStatus != StatusUnpaid
}

// Recurring reports whether the subscription is neither on trial nor
// canceled.
func (s *Subscription) Recurring(ctx context.Context) bool {
	return !s.OnTrial(ctx) && !s.Canceled()
}

// Canceled reports whether the subscription was canceled, even if it's still
// running.
func (s *Subscription) Canceled() bool {
	return s.EndsAt != nil
}

// Ended reports whether the subscription was canceled and has stopped.
func (s *Subscription) Ended(ctx context.Context) bool {
	return s.Canceled() && !s.OnGracePeriod(ctx)
}

// OnTrial reports whether the subscription's trial is running.
func (s *Subscription) OnTrial(ctx context.Context) bool {
	return s.TrialEndsAt != nil && s.TrialEndsAt.After(date.Now(ctx))
}

// HasExpiredTrial reports whether the subscription's trial has ended.
func (s *Subscription) HasExpiredTrial(ctx context.Context) bool {
	return s.TrialEndsAt != nil && s.TrialEndsAt.Before(date.Now(ctx))
}

// OnGracePeriod reports whether the subscription was canceled but runs until
// the end of the period that was paid for.
func (s *Subscription) OnGracePeriod(ctx context.Context) bool {
	return s.EndsAt != nil && s.EndsAt.After(date.Now(ctx))
}

// HasIncompletePayment reports whether a payment for the subscription needs
// the customer: it's past due or incomplete.
func (s *Subscription) HasIncompletePayment() bool {
	return s.PastDue() || s.Incomplete()
}

func (s *Subscription) guardAgainstIncomplete() error {
	if s.Incomplete() {
		return incompleteSubscription(s)
	}

	return nil
}

func (s *Subscription) guardAgainstMultiplePrices() error {
	if s.HasMultiplePrices() {
		return ErrMultiplePrices
	}

	return nil
}

// save writes values to the subscription's row and to s.
func (s *Subscription) save(ctx context.Context, values db.Values) error {
	return model.Update(ctx, s, values)
}

// DefaultIncomplete leaves the subscription incomplete or past due when the
// next change's payment fails, until it's confirmed. It's the default.
func (s *Subscription) DefaultIncomplete() *Subscription {
	s.change.paymentBehavior = PaymentBehaviorDefaultIncomplete

	return s
}

// AllowPaymentFailures makes the next change even if its payment fails.
func (s *Subscription) AllowPaymentFailures() *Subscription {
	s.change.paymentBehavior = PaymentBehaviorAllowIncomplete

	return s
}

// PendingIfPaymentFails keeps the next change pending until its payment
// succeeds.
func (s *Subscription) PendingIfPaymentFails() *Subscription {
	s.change.paymentBehavior = PaymentBehaviorPendingIfIncomplete

	return s
}

// ErrorIfPaymentFails refuses the next change if its payment fails.
func (s *Subscription) ErrorIfPaymentFails() *Subscription {
	s.change.paymentBehavior = PaymentBehaviorErrorIfIncomplete

	return s
}

// SetPaymentBehavior sets the payment behavior of the next change.
func (s *Subscription) SetPaymentBehavior(behavior string) *Subscription {
	s.change.paymentBehavior = behavior

	return s
}

// PaymentBehavior is the payment behavior of the next change.
func (s *Subscription) PaymentBehavior() string {
	return s.change.payment()
}

// NoProrate makes changes without prorating.
func (s *Subscription) NoProrate() *Subscription {
	s.change.prorationBehavior = ProrationNone

	return s
}

// Prorate prorates changes on the next invoice. It's the default.
func (s *Subscription) Prorate() *Subscription {
	s.change.prorationBehavior = ProrationCreate

	return s
}

// AlwaysInvoice invoices the prorations of changes straight away.
func (s *Subscription) AlwaysInvoice() *Subscription {
	s.change.prorationBehavior = ProrationAlwaysInvoice

	return s
}

// SetProrationBehavior sets how changes are prorated.
func (s *Subscription) SetProrationBehavior(behavior string) *Subscription {
	s.change.prorationBehavior = behavior

	return s
}

// ProrateBehavior is how changes are prorated.
func (s *Subscription) ProrateBehavior() string {
	return s.change.proration()
}

// IgnoreIncompletePayments returns from the next change without confirming a
// payment it left incomplete, or returning an [IncompletePaymentError].
func (s *Subscription) IgnoreIncompletePayments() *Subscription {
	s.change.ignoreIncomplete = true

	return s
}

// WithPaymentConfirmationOptions are passed to Stripe when the next change's
// payment needs confirming.
func (s *Subscription) WithPaymentConfirmationOptions(params *stripe.PaymentIntentConfirmParams) *Subscription {
	s.change.confirmationOptions = params

	return s
}

// WithCoupon applies a coupon with the next swap.
func (s *Subscription) WithCoupon(coupon string) *Subscription {
	s.coupons.coupon = coupon

	return s
}

// WithPromotionCode applies a promotion code, by its ID, with the next swap.
func (s *Subscription) WithPromotionCode(promotionCode string) *Subscription {
	s.coupons.promotionCode = promotionCode

	return s
}

// AnchorBillingCycleOn moves the billing cycle to start at t with the next
// swap.
func (s *Subscription) AnchorBillingCycleOn(t time.Time) *Subscription {
	s.billingCycleAnchor = stripe.Int64(t.Unix())

	return s
}

// WithBillingThresholds sets the billing thresholds with the next swap.
func (s *Subscription) WithBillingThresholds(thresholds *stripe.SubscriptionUpdateBillingThresholdsParams) *Subscription {
	s.billingThresholds = thresholds

	return s
}

// SyncStripeStatus copies the subscription's status from Stripe.
func (s *Subscription) SyncStripeStatus(ctx context.Context) error {
	subscription, err := s.AsStripeSubscription(ctx)
	if err != nil {
		return err
	}

	return s.save(ctx, db.Values{"stripe_status": string(subscription.Status)})
}

// IncrementQuantity adds count to the quantity of the subscription, or of its
// item for price when price isn't "".
func (s *Subscription) IncrementQuantity(ctx context.Context, count int64, price string) error {
	if err := s.guardAgainstIncomplete(); err != nil {
		return err
	}
	if price != "" {
		return s.changeItemQuantity(ctx, price, func(item *SubscriptionItem) error { return item.IncrementQuantity(ctx, count) })
	}
	if err := s.guardAgainstMultiplePrices(); err != nil {
		return err
	}

	return s.UpdateQuantity(ctx, quantityOf(s.Quantity)+count, "")
}

// IncrementAndInvoice increments the quantity and invoices the prorations
// straight away.
func (s *Subscription) IncrementAndInvoice(ctx context.Context, count int64, price string) error {
	if err := s.guardAgainstIncomplete(); err != nil {
		return err
	}
	s.AlwaysInvoice()

	return s.IncrementQuantity(ctx, count, price)
}

// DecrementQuantity takes count off the quantity, which stays at least 1.
func (s *Subscription) DecrementQuantity(ctx context.Context, count int64, price string) error {
	if err := s.guardAgainstIncomplete(); err != nil {
		return err
	}
	if price != "" {
		return s.changeItemQuantity(ctx, price, func(item *SubscriptionItem) error { return item.DecrementQuantity(ctx, count) })
	}
	if err := s.guardAgainstMultiplePrices(); err != nil {
		return err
	}

	return s.UpdateQuantity(ctx, max(1, quantityOf(s.Quantity)-count), "")
}

// UpdateQuantity sets the quantity of the subscription, or of its item for
// price when price isn't "".
func (s *Subscription) UpdateQuantity(ctx context.Context, quantity int64, price string) error {
	if err := s.guardAgainstIncomplete(); err != nil {
		return err
	}
	if price != "" {
		return s.changeItemQuantity(ctx, price, func(item *SubscriptionItem) error { return item.UpdateQuantity(ctx, quantity) })
	}
	if err := s.guardAgainstMultiplePrices(); err != nil {
		return err
	}

	items, err := s.items(ctx)
	if err != nil {
		return err
	}
	if len(items) == 0 {
		return &db.NotFoundError{}
	}
	params := &stripe.SubscriptionUpdateParams{
		PaymentBehavior:   stripe.String(s.change.payment()),
		ProrationBehavior: stripe.String(s.change.proration()),
		Items:             []*stripe.SubscriptionUpdateItemParams{{ID: stripe.String(items[0].StripeID), Quantity: stripe.Int64(quantity)}},
	}
	params.AddExpand("latest_invoice.confirmation_secret")
	subscription, err := s.UpdateStripeSubscription(ctx, params)
	if err != nil {
		return err
	}
	newQuantity := firstQuantity(subscription)
	if err := s.save(ctx, db.Values{"stripe_status": string(subscription.Status), "quantity": newQuantity}); err != nil {
		return err
	}
	if err := model.Update(ctx, &s.Items[0], db.Values{"quantity": newQuantity}); err != nil {
		return err
	}

	return s.handlePaymentFailure(ctx, &s.change, "")
}

// changeItemQuantity changes the quantity of the item for price, with this
// subscription's payment and proration behaviors, then reloads s.
func (s *Subscription) changeItemQuantity(ctx context.Context, price string, change func(item *SubscriptionItem) error) error {
	item, err := s.FindItemOrFail(ctx, price)
	if err != nil {
		return err
	}
	item.change = s.change
	if err := change(item); err != nil {
		return err
	}
	s.change.resetPaymentHandling()

	return s.refresh(ctx)
}

// refresh reloads the subscription and its items from the database.
// model.Refresh queries loaded items again, so only unloaded ones need a
// query of their own.
func (s *Subscription) refresh(ctx context.Context) error {
	if err := model.Refresh(ctx, s); err != nil {
		return err
	}
	_, err := s.items(ctx)

	return err
}

func quantityOf(quantity *int64) int64 {
	if quantity == nil {
		return 0
	}

	return *quantity
}

// firstQuantity is the quantity of a subscription with one item, or nil.
func firstQuantity(subscription *stripe.Subscription) *int64 {
	if subscription.Items == nil || len(subscription.Items.Data) != 1 {
		return nil
	}
	quantity := subscription.Items.Data[0].Quantity

	return &quantity
}

// SkipTrial ends the trial with the next swap. It doesn't save.
func (s *Subscription) SkipTrial() *Subscription {
	s.TrialEndsAt = nil

	return s
}

// EndTrial ends the subscription's trial now.
func (s *Subscription) EndTrial(ctx context.Context) error {
	if s.TrialEndsAt == nil {
		return nil
	}
	_, err := s.UpdateStripeSubscription(ctx, &stripe.SubscriptionUpdateParams{
		TrialEndNow:       stripe.Bool(true),
		ProrationBehavior: stripe.String(s.change.proration()),
	})
	if err != nil {
		return err
	}

	return s.save(ctx, db.Values{"trial_ends_at": nil})
}

// ExtendTrial moves the end of the subscription's trial to until, which must
// be in the future.
func (s *Subscription) ExtendTrial(ctx context.Context, until time.Time) error {
	if !until.After(date.Now(ctx)) {
		return errors.New("cashier: extending a subscription's trial requires a date in the future")
	}
	// Stripe keeps whole seconds, and so do some databases.
	until = until.Truncate(time.Second)
	_, err := s.UpdateStripeSubscription(ctx, &stripe.SubscriptionUpdateParams{
		TrialEnd:          stripe.Int64(until.Unix()),
		ProrationBehavior: stripe.String(s.change.proration()),
	})
	if err != nil {
		return err
	}

	return s.save(ctx, db.Values{"trial_ends_at": until})
}

// Swap replaces the subscription's prices with prices. A single-price
// subscription keeps its quantity.
func (s *Subscription) Swap(ctx context.Context, prices ...string) error {
	items := make([]*stripe.SubscriptionUpdateItemParams, 0, len(prices))
	for _, price := range prices {
		items = append(items, &stripe.SubscriptionUpdateItemParams{Price: stripe.String(price)})
	}

	return s.SwapItems(ctx, items, nil)
}

// SwapAndInvoice swaps the prices and invoices the prorations straight away.
func (s *Subscription) SwapAndInvoice(ctx context.Context, prices ...string) error {
	s.AlwaysInvoice()

	return s.Swap(ctx, prices...)
}

// SwapItems replaces the subscription's prices with items, each naming a
// Price (or PriceData) and its options, such as a quantity. params may be
// nil, or set more of the update.
func (s *Subscription) SwapItems(ctx context.Context, items []*stripe.SubscriptionUpdateItemParams, params *stripe.SubscriptionUpdateParams) error {
	if len(items) == 0 {
		return errors.New("cashier: please provide at least one price when swapping")
	}
	if err := s.guardAgainstIncomplete(); err != nil {
		return err
	}
	merged, err := s.mergeItemsThatShouldBeDeletedDuringSwap(ctx, s.parseSwapItems(ctx, items))
	if err != nil {
		return err
	}
	subscription, err := Stripe(ctx).V1Subscriptions.Update(ctx, s.StripeID, s.swapOptions(ctx, merged, params))
	if err != nil {
		return err
	}

	values := db.Values{"stripe_status": string(subscription.Status), "stripe_price": nil, "quantity": nil, "ends_at": nil}
	if subscription.Items != nil && len(subscription.Items.Data) == 1 {
		values["stripe_price"] = subscription.Items.Data[0].Price.ID
		values["quantity"] = subscription.Items.Data[0].Quantity
	}
	if err := s.save(ctx, values); err != nil {
		return err
	}
	if err := s.syncItems(ctx, subscription, true); err != nil {
		return err
	}

	return s.handlePaymentFailure(ctx, &s.change, "")
}

// syncItems writes Stripe's items to subscription_items, looking up the
// meter of metered prices when withMeters, and deletes the rest.
func (s *Subscription) syncItems(ctx context.Context, subscription *stripe.Subscription, withMeters bool) error {
	var ids []any
	if subscription.Items != nil {
		for _, item := range subscription.Items.Data {
			ids = append(ids, item.ID)
			values := db.Values{
				"subscription_id": s.ID,
				"stripe_product":  productOf(item.Price),
				"stripe_price":    item.Price.ID,
				"quantity":        quantityPointer(item),
			}
			if withMeters {
				meterID, eventName, err := meterOf(ctx, item.Price)
				if err != nil {
					return err
				}
				values["meter_id"], values["meter_event_name"] = meterID, eventName
			}
			if _, _, err := model.UpdateOrCreate[SubscriptionItem](ctx, db.Values{"stripe_id": item.ID}, values); err != nil {
				return err
			}
		}
	}
	stale := model.Query[SubscriptionItem]().WhereEq("subscription_id", s.ID)
	if len(ids) > 0 {
		stale = stale.WhereNotIn("stripe_id", ids)
	}
	if _, err := stale.Delete(ctx); err != nil {
		return err
	}

	return s.reloadItems(ctx)
}

// quantityPointer is item's quantity, or nil for a metered price, which has
// none.
func quantityPointer(item *stripe.SubscriptionItem) *int64 {
	if item.Price != nil && item.Price.Recurring != nil && item.Price.Recurring.UsageType == stripe.PriceRecurringUsageTypeMetered {
		return nil
	}
	quantity := item.Quantity

	return &quantity
}

func productOf(price *stripe.Price) string {
	if price == nil || price.Product == nil {
		return ""
	}

	return price.Product.ID
}

// meterOf returns the meter a metered price reports to, and its event name,
// or "" for both when the price isn't metered.
func meterOf(ctx context.Context, price *stripe.Price) (*string, *string, error) {
	if price == nil || price.Recurring == nil || price.Recurring.Meter == "" {
		return nil, nil, nil
	}
	meter, err := Stripe(ctx).V1BillingMeters.Retrieve(ctx, price.Recurring.Meter, &stripe.BillingMeterRetrieveParams{})
	if err != nil {
		return nil, nil, err
	}

	return &price.Recurring.Meter, &meter.EventName, nil
}

// parseSwapItems adds each price's tax rates, and a single-price
// subscription's quantity, unless the item sets them.
func (s *Subscription) parseSwapItems(ctx context.Context, items []*stripe.SubscriptionUpdateItemParams) []*stripe.SubscriptionUpdateItemParams {
	singlePriceSwap := s.HasSinglePrice() && len(items) == 1
	for _, item := range items {
		price := stripe.StringValue(item.Price)
		if item.TaxRates == nil {
			item.TaxRates = stripe.StringSlice(s.priceTaxRates(ctx, price))
		}
		if singlePriceSwap && s.Quantity != nil && item.Quantity == nil {
			item.Quantity = stripe.Int64(*s.Quantity)
		}
	}

	return items
}

// mergeItemsThatShouldBeDeletedDuringSwap deletes the subscription's items
// whose prices aren't among items, and points the items that keep a price at
// its existing item.
func (s *Subscription) mergeItemsThatShouldBeDeletedDuringSwap(ctx context.Context, items []*stripe.SubscriptionUpdateItemParams) ([]*stripe.SubscriptionUpdateItemParams, error) {
	subscription, err := s.AsStripeSubscription(ctx)
	if err != nil {
		return nil, err
	}
	flexible := subscription.BillingMode != nil && subscription.BillingMode.Type == stripe.SubscriptionBillingModeTypeFlexible
	for _, existing := range subscription.Items.Data {
		var kept *stripe.SubscriptionUpdateItemParams
		for _, item := range items {
			if stripe.StringValue(item.Price) == existing.Price.ID {
				kept = item
			}
		}
		if kept != nil {
			kept.ID = stripe.String(existing.ID)

			continue
		}
		deleted := &stripe.SubscriptionUpdateItemParams{ID: stripe.String(existing.ID), Deleted: stripe.Bool(true)}
		if existing.Price.Recurring != nil && existing.Price.Recurring.UsageType == stripe.PriceRecurringUsageTypeMetered && !flexible {
			deleted.ClearUsage = stripe.Bool(true)
		}
		items = append(items, deleted)
	}

	return items, nil
}

func (s *Subscription) swapOptions(ctx context.Context, items []*stripe.SubscriptionUpdateItemParams, params *stripe.SubscriptionUpdateParams) *stripe.SubscriptionUpdateParams {
	if params == nil {
		params = &stripe.SubscriptionUpdateParams{}
	}
	params.Items = items
	if params.PaymentBehavior == nil {
		params.PaymentBehavior = stripe.String(s.change.payment())
	}
	if params.ProrationBehavior == nil {
		params.ProrationBehavior = stripe.String(s.change.proration())
	}
	params.AddExpand("latest_invoice.confirmation_secret")
	if s.coupons.promotionCode != "" && params.Discounts == nil {
		params.Discounts = []*stripe.SubscriptionUpdateDiscountParams{{PromotionCode: stripe.String(s.coupons.promotionCode)}}
	}
	if s.coupons.coupon != "" && params.Discounts == nil {
		params.Discounts = []*stripe.SubscriptionUpdateDiscountParams{{Coupon: stripe.String(s.coupons.coupon)}}
	}
	if *params.PaymentBehavior != PaymentBehaviorPendingIfIncomplete && params.CancelAtPeriodEnd == nil {
		params.CancelAtPeriodEnd = stripe.Bool(false)
	}
	if s.billingCycleAnchor != nil {
		params.BillingCycleAnchor = s.billingCycleAnchor
	}
	if s.billingThresholds != nil {
		params.BillingThresholds = s.billingThresholds
	}
	if s.OnTrial(ctx) {
		params.TrialEnd = stripe.Int64(s.TrialEndsAt.Unix())
	} else {
		params.TrialEndNow = stripe.Bool(true)
	}

	return params
}

// AddPrice adds price to the subscription with quantity, which is nil for a
// metered price. params may be nil.
func (s *Subscription) AddPrice(ctx context.Context, price string, quantity *int64, params *stripe.SubscriptionItemCreateParams) error {
	if err := s.guardAgainstIncomplete(); err != nil {
		return err
	}
	items, err := s.items(ctx)
	if err != nil {
		return err
	}
	for _, item := range items {
		if item.StripePrice == price {
			return &SubscriptionUpdateError{fmt.Sprintf("The price %q is already attached to subscription %q.", price, s.StripeID)}
		}
	}
	stripePrice, err := Stripe(ctx).V1Prices.Retrieve(ctx, price, &stripe.PriceRetrieveParams{})
	if err != nil {
		return err
	}
	meterID, eventName, err := meterOf(ctx, stripePrice)
	if err != nil {
		return err
	}

	if params == nil {
		params = &stripe.SubscriptionItemCreateParams{}
	}
	params.Subscription = stripe.String(s.StripeID)
	params.Price = stripe.String(price)
	if params.Quantity == nil && quantity != nil {
		params.Quantity = quantity
	}
	if params.TaxRates == nil {
		params.TaxRates = stripe.StringSlice(s.priceTaxRates(ctx, price))
	}
	if params.PaymentBehavior == nil {
		params.PaymentBehavior = stripe.String(s.change.payment())
	}
	if params.ProrationBehavior == nil {
		params.ProrationBehavior = stripe.String(s.change.proration())
	}
	stripeItem, err := Stripe(ctx).V1SubscriptionItems.Create(ctx, params)
	if err != nil {
		return err
	}
	item := SubscriptionItem{
		SubscriptionID: s.ID,
		StripeID:       stripeItem.ID,
		StripeProduct:  productOf(stripeItem.Price),
		StripePrice:    stripeItem.Price.ID,
		MeterID:        meterID,
		Quantity:       quantityPointer(stripeItem),
		MeterEventName: eventName,
	}
	if err := model.Create(ctx, &item); err != nil {
		return err
	}
	if err := s.reloadItems(ctx); err != nil {
		return err
	}

	subscription, err := s.AsStripeSubscription(ctx)
	if err != nil {
		return err
	}
	values := db.Values{"stripe_status": string(subscription.Status)}
	if s.HasSinglePrice() {
		values["stripe_price"], values["quantity"] = nil, nil
	}
	if err := s.save(ctx, values); err != nil {
		return err
	}

	return s.handlePaymentFailure(ctx, &s.change, "")
}

// AddPriceAndInvoice adds a price and invoices the prorations straight away.
func (s *Subscription) AddPriceAndInvoice(ctx context.Context, price string, quantity *int64, params *stripe.SubscriptionItemCreateParams) error {
	s.AlwaysInvoice()

	return s.AddPrice(ctx, price, quantity, params)
}

// AddMeteredPrice adds a metered price, which has no quantity.
func (s *Subscription) AddMeteredPrice(ctx context.Context, price string, params *stripe.SubscriptionItemCreateParams) error {
	return s.AddPrice(ctx, price, nil, params)
}

// AddMeteredPriceAndInvoice adds a metered price and invoices the prorations
// straight away.
func (s *Subscription) AddMeteredPriceAndInvoice(ctx context.Context, price string, params *stripe.SubscriptionItemCreateParams) error {
	return s.AddPriceAndInvoice(ctx, price, nil, params)
}

// RemovePrice removes price from a subscription with several.
func (s *Subscription) RemovePrice(ctx context.Context, price string) error {
	if s.HasSinglePrice() {
		return &SubscriptionUpdateError{fmt.Sprintf("The price on subscription %q cannot be removed because it is the last one.", s.StripeID)}
	}
	item, err := s.FindItemOrFail(ctx, price)
	if err != nil {
		return err
	}
	stripeItem, err := item.AsStripeSubscriptionItem(ctx)
	if err != nil {
		return err
	}
	params := &stripe.SubscriptionItemDeleteParams{ProrationBehavior: stripe.String(s.change.proration())}
	if stripeItem.Price.Recurring != nil && stripeItem.Price.Recurring.UsageType == stripe.PriceRecurringUsageTypeMetered {
		flexible, err := s.UsesFlexibleBilling(ctx)
		if err != nil {
			return err
		}
		if !flexible {
			params.ClearUsage = stripe.Bool(true)
		}
	}
	if _, err := Stripe(ctx).V1SubscriptionItems.Delete(ctx, stripeItem.ID, params); err != nil {
		return err
	}
	if _, err := model.Query[SubscriptionItem]().WhereEq("subscription_id", s.ID).WhereEq("stripe_price", price).Delete(ctx); err != nil {
		return err
	}
	if err := s.reloadItems(ctx); err != nil {
		return err
	}
	if len(s.Items) < 2 && len(s.Items) > 0 {
		return s.save(ctx, db.Values{"stripe_price": s.Items[0].StripePrice, "quantity": s.Items[0].Quantity})
	}

	return nil
}

// Cancel cancels the subscription at the end of its period, or of its trial.
// It keeps running until then, on a grace period.
func (s *Subscription) Cancel(ctx context.Context) error {
	subscription, err := s.UpdateStripeSubscription(ctx, &stripe.SubscriptionUpdateParams{CancelAtPeriodEnd: stripe.Bool(true)})
	if err != nil {
		return err
	}
	values := db.Values{"stripe_status": string(subscription.Status)}
	if s.OnTrial(ctx) {
		values["ends_at"] = *s.TrialEndsAt
	} else {
		end, err := s.CurrentPeriodEnd(ctx)
		if err != nil {
			return err
		}
		values["ends_at"] = end
	}

	return s.save(ctx, values)
}

// CancelAt cancels the subscription at endsAt.
func (s *Subscription) CancelAt(ctx context.Context, endsAt time.Time) error {
	subscription, err := s.UpdateStripeSubscription(ctx, &stripe.SubscriptionUpdateParams{
		CancelAt:          stripe.Int64(endsAt.Unix()),
		ProrationBehavior: stripe.String(s.change.proration()),
	})
	if err != nil {
		return err
	}

	return s.save(ctx, db.Values{"stripe_status": string(subscription.Status), "ends_at": time.Unix(subscription.CancelAt, 0).UTC()})
}

// CancelNow cancels the subscription straight away.
func (s *Subscription) CancelNow(ctx context.Context) error {
	return s.cancelNow(ctx, false)
}

// CancelNowAndInvoice cancels the subscription straight away and invoices
// what's owed.
func (s *Subscription) CancelNowAndInvoice(ctx context.Context) error {
	return s.cancelNow(ctx, true)
}

func (s *Subscription) cancelNow(ctx context.Context, invoice bool) error {
	params := &stripe.SubscriptionCancelParams{Prorate: stripe.Bool(s.change.proration() == ProrationCreate)}
	if invoice {
		params.InvoiceNow = stripe.Bool(true)
	}
	if _, err := Stripe(ctx).V1Subscriptions.Cancel(ctx, s.StripeID, params); err != nil {
		return err
	}

	return s.MarkAsCanceled(ctx)
}

// MarkAsCanceled records that the subscription ended now, without telling
// Stripe.
func (s *Subscription) MarkAsCanceled(ctx context.Context) error {
	return s.save(ctx, db.Values{"stripe_status": StatusCanceled, "ends_at": date.Now(ctx)})
}

// Resume undoes the cancellation of a subscription on its grace period.
func (s *Subscription) Resume(ctx context.Context) error {
	if !s.OnGracePeriod(ctx) {
		return ErrNotOnGracePeriod
	}
	params := &stripe.SubscriptionUpdateParams{CancelAtPeriodEnd: stripe.Bool(false)}
	if s.OnTrial(ctx) {
		params.TrialEnd = stripe.Int64(s.TrialEndsAt.Unix())
	} else {
		params.TrialEndNow = stripe.Bool(true)
	}
	subscription, err := s.UpdateStripeSubscription(ctx, params)
	if err != nil {
		return err
	}

	return s.save(ctx, db.Values{"stripe_status": string(subscription.Status), "ends_at": nil})
}

// Pending reports whether a change waits on a payment, as with
// PendingIfPaymentFails.
func (s *Subscription) Pending(ctx context.Context) (bool, error) {
	subscription, err := s.AsStripeSubscription(ctx)
	if err != nil {
		return false, err
	}

	return subscription.PendingUpdate != nil, nil
}

// CurrentPeriodStart is the earliest start of the current period of the
// subscription's items, or nil when it has none.
func (s *Subscription) CurrentPeriodStart(ctx context.Context) (*time.Time, error) {
	return s.period(ctx, func(item *stripe.SubscriptionItem) int64 { return item.CurrentPeriodStart }, func(a, b time.Time) bool { return a.Before(b) })
}

// CurrentPeriodEnd is the latest end of the current period of the
// subscription's items, or nil when it has none.
func (s *Subscription) CurrentPeriodEnd(ctx context.Context) (*time.Time, error) {
	return s.period(ctx, func(item *stripe.SubscriptionItem) int64 { return item.CurrentPeriodEnd }, func(a, b time.Time) bool { return a.After(b) })
}

func (s *Subscription) period(ctx context.Context, field func(*stripe.SubscriptionItem) int64, better func(a, b time.Time) bool) (*time.Time, error) {
	items, err := s.items(ctx)
	if err != nil {
		return nil, err
	}
	var found *time.Time
	for i := range items {
		items[i].subscription = s
		stripeItem, err := items[i].AsStripeSubscriptionItem(ctx)
		if err != nil {
			return nil, err
		}
		if field(stripeItem) == 0 {
			continue
		}
		t := time.Unix(field(stripeItem), 0).UTC()
		if found == nil || better(t, *found) {
			found = &t
		}
	}

	return found, nil
}

// SyncTaxRates copies the owner's tax rates to the subscription and its
// items in Stripe.
func (s *Subscription) SyncTaxRates(ctx context.Context) error {
	owner, err := s.Owner(ctx)
	if err != nil {
		return err
	}
	params := &stripe.SubscriptionUpdateParams{ProrationBehavior: stripe.String(s.change.proration())}
	if rates := owner.TaxRates(); len(rates) > 0 {
		params.DefaultTaxRates = stripe.StringSlice(rates)
	} else {
		params.AddUnsetField(stripe.SubscriptionUpdateParamsUnsetFieldDefaultTaxRates)
	}
	if _, err := s.UpdateStripeSubscription(ctx, params); err != nil {
		return err
	}
	items, err := s.items(ctx)
	if err != nil {
		return err
	}
	for i := range items {
		items[i].subscription = s
		params := &stripe.SubscriptionItemUpdateParams{ProrationBehavior: stripe.String(s.change.proration())}
		if rates := owner.PriceTaxRates()[items[i].StripePrice]; len(rates) > 0 {
			params.TaxRates = stripe.StringSlice(rates)
		} else {
			params.AddUnsetField(stripe.SubscriptionItemUpdateParamsUnsetFieldTaxRates)
		}
		if _, err := items[i].UpdateStripeSubscriptionItem(ctx, params); err != nil {
			return err
		}
	}

	return nil
}

// priceTaxRates are the owner's tax rates for price, or nil.
func (s *Subscription) priceTaxRates(ctx context.Context, price string) []string {
	owner, err := s.Owner(ctx)
	if err != nil || owner == nil {
		return nil
	}

	return owner.PriceTaxRates()[price]
}

// Owner returns the user the subscription belongs to, as an [Owner].
func (s *Subscription) Owner(ctx context.Context) (Owner, error) {
	return From(ctx).owner(ctx, s.UserID)
}

// LatestPayment returns the payment of the subscription's latest invoice, or
// nil.
func (s *Subscription) LatestPayment(ctx context.Context) (*Payment, error) {
	subscription, err := s.AsStripeSubscription(ctx, "latest_invoice.payments")
	if err != nil {
		return nil, err
	}

	return latestPaymentOf(ctx, subscription.LatestInvoice)
}

// latestPaymentOf retrieves the payment intent of invoice's last payment, or
// returns nil.
func latestPaymentOf(ctx context.Context, invoice *stripe.Invoice) (*Payment, error) {
	if invoice == nil || invoice.Payments == nil || len(invoice.Payments.Data) == 0 {
		return nil, nil
	}
	last := invoice.Payments.Data[len(invoice.Payments.Data)-1]
	if last.Payment == nil || last.Payment.PaymentIntent == nil || last.Payment.PaymentIntent.ID == "" {
		return nil, nil
	}
	intent, err := Stripe(ctx).V1PaymentIntents.Retrieve(ctx, last.Payment.PaymentIntent.ID, &stripe.PaymentIntentRetrieveParams{})
	if err != nil {
		return nil, err
	}

	return NewPayment(intent), nil
}

// Discount returns the subscription's first discount, or nil.
func (s *Subscription) Discount(ctx context.Context) (*stripe.Discount, error) {
	discounts, err := s.Discounts(ctx)
	if err != nil || len(discounts) == 0 {
		return nil, err
	}

	return discounts[0], nil
}

// Discounts returns the subscription's discounts, with their promotion codes.
func (s *Subscription) Discounts(ctx context.Context) ([]*stripe.Discount, error) {
	subscription, err := s.AsStripeSubscription(ctx, "discounts.promotion_code")
	if err != nil {
		return nil, err
	}

	return subscription.Discounts, nil
}

// ApplyCoupon applies a coupon to the subscription.
func (s *Subscription) ApplyCoupon(ctx context.Context, coupon string) error {
	_, err := s.UpdateStripeSubscription(ctx, &stripe.SubscriptionUpdateParams{
		Discounts: []*stripe.SubscriptionUpdateDiscountParams{{Coupon: stripe.String(coupon)}},
	})

	return err
}

// ApplyPromotionCode applies a promotion code, by its ID, to the
// subscription.
func (s *Subscription) ApplyPromotionCode(ctx context.Context, promotionCode string) error {
	_, err := s.UpdateStripeSubscription(ctx, &stripe.SubscriptionUpdateParams{
		Discounts: []*stripe.SubscriptionUpdateDiscountParams{{PromotionCode: stripe.String(promotionCode)}},
	})

	return err
}

// Invoice invoices what the subscription owes now.
func (s *Subscription) Invoice(ctx context.Context, params *stripe.InvoiceCreateParams, pay *stripe.InvoicePayParams) (*Invoice, error) {
	owner, err := s.Owner(ctx)
	if err != nil {
		return nil, err
	}
	if params == nil {
		params = &stripe.InvoiceCreateParams{}
	}
	params.Subscription = stripe.String(s.StripeID)
	invoice, err := owner.Invoice(ctx, params, pay)
	var incomplete *IncompletePaymentError
	if errors.As(err, &incomplete) {
		if syncErr := s.SyncStripeStatus(ctx); syncErr != nil {
			return nil, errors.Join(err, syncErr)
		}
	}

	return invoice, err
}

// LatestInvoice returns the subscription's latest invoice, or nil.
func (s *Subscription) LatestInvoice(ctx context.Context, expand ...string) (*Invoice, error) {
	subscription, err := s.AsStripeSubscription(ctx, append([]string{"latest_invoice"}, expand...)...)
	if err != nil || subscription.LatestInvoice == nil {
		return nil, err
	}

	return newInvoice(ctx, subscription.LatestInvoice), nil
}

// UpcomingInvoice previews the subscription's next invoice, or returns nil
// when it's canceled.
func (s *Subscription) UpcomingInvoice(ctx context.Context, params *stripe.InvoiceCreatePreviewParams) (*Invoice, error) {
	if s.Canceled() {
		return nil, nil
	}
	owner, err := s.Owner(ctx)
	if err != nil {
		return nil, err
	}
	if params == nil {
		params = &stripe.InvoiceCreatePreviewParams{}
	}
	if params.Subscription == nil {
		params.Subscription = stripe.String(s.StripeID)
	}

	return owner.UpcomingInvoice(ctx, params)
}

// PreviewInvoice previews the invoice that swapping to prices would bring.
func (s *Subscription) PreviewInvoice(ctx context.Context, prices ...string) (*Invoice, error) {
	if len(prices) == 0 {
		return nil, errors.New("cashier: please provide at least one price when swapping")
	}
	if err := s.guardAgainstIncomplete(); err != nil {
		return nil, err
	}
	items := make([]*stripe.SubscriptionUpdateItemParams, 0, len(prices))
	for _, price := range prices {
		items = append(items, &stripe.SubscriptionUpdateItemParams{Price: stripe.String(price)})
	}
	merged, err := s.mergeItemsThatShouldBeDeletedDuringSwap(ctx, s.parseSwapItems(ctx, items))
	if err != nil {
		return nil, err
	}
	swap := s.swapOptions(ctx, merged, nil)
	details := &stripe.InvoiceCreatePreviewSubscriptionDetailsParams{
		CancelAtPeriodEnd: swap.CancelAtPeriodEnd,
		ProrationBehavior: swap.ProrationBehavior,
		TrialEnd:          swap.TrialEnd,
		TrialEndNow:       swap.TrialEndNow,
	}
	if swap.BillingCycleAnchor != nil {
		details.BillingCycleAnchor = &stripe.InvoiceCreatePreviewSubscriptionDetailsBillingCycleAnchorParams{
			Type: stripe.String("timestamp"), Timestamp: swap.BillingCycleAnchor,
		}
	}
	for _, item := range merged {
		details.Items = append(details.Items, &stripe.InvoiceCreatePreviewSubscriptionDetailsItemParams{
			ID: item.ID, Price: item.Price, Quantity: item.Quantity, TaxRates: item.TaxRates, Deleted: item.Deleted, ClearUsage: item.ClearUsage,
		})
	}

	return s.UpcomingInvoice(ctx, &stripe.InvoiceCreatePreviewParams{
		Subscription:        stripe.String(s.StripeID),
		SubscriptionDetails: details,
	})
}

// Invoices lists the subscription's paid invoices, and its open and draft
// ones when includePending.
func (s *Subscription) Invoices(ctx context.Context, includePending bool, params *stripe.InvoiceListParams) ([]*Invoice, error) {
	owner, err := s.Owner(ctx)
	if err != nil {
		return nil, err
	}
	if params == nil {
		params = &stripe.InvoiceListParams{}
	}
	params.Subscription = stripe.String(s.StripeID)

	return owner.Invoices(ctx, includePending, params)
}

// InvoicesIncludingPending lists every one of the subscription's invoices.
func (s *Subscription) InvoicesIncludingPending(ctx context.Context, params *stripe.InvoiceListParams) ([]*Invoice, error) {
	return s.Invoices(ctx, true, params)
}

// UpdateStripeSubscription updates the subscription in Stripe.
func (s *Subscription) UpdateStripeSubscription(ctx context.Context, params *stripe.SubscriptionUpdateParams) (*stripe.Subscription, error) {
	return Stripe(ctx).V1Subscriptions.Update(ctx, s.StripeID, params)
}

// AsStripeSubscription retrieves the subscription from Stripe, expanding the
// given fields.
func (s *Subscription) AsStripeSubscription(ctx context.Context, expand ...string) (*stripe.Subscription, error) {
	params := &stripe.SubscriptionRetrieveParams{}
	for _, field := range expand {
		params.AddExpand(field)
	}

	return Stripe(ctx).V1Subscriptions.Retrieve(ctx, s.StripeID, params)
}

// UsesFlexibleBilling reports whether the subscription uses Stripe's flexible
// billing mode.
func (s *Subscription) UsesFlexibleBilling(ctx context.Context) (bool, error) {
	subscription, err := s.AsStripeSubscription(ctx)
	if err != nil {
		return false, err
	}

	return subscription.BillingMode != nil && subscription.BillingMode.Type == stripe.SubscriptionBillingModeTypeFlexible, nil
}

// ReportUsage reports quantity of usage for the subscription's metered price,
// or for price when it has several, at timestamp, or now when that's zero.
func (s *Subscription) ReportUsage(ctx context.Context, quantity int64, timestamp time.Time, price string) (*stripe.V2BillingMeterEvent, error) {
	if price == "" {
		if err := s.guardAgainstMultiplePrices(); err != nil {
			return nil, err
		}
		price = *s.StripePrice
	}
	item, err := s.FindItemOrFail(ctx, price)
	if err != nil {
		return nil, err
	}

	return item.ReportUsage(ctx, quantity, timestamp)
}

// ReportUsageFor reports usage for price.
func (s *Subscription) ReportUsageFor(ctx context.Context, price string, quantity int64, timestamp time.Time) (*stripe.V2BillingMeterEvent, error) {
	return s.ReportUsage(ctx, quantity, timestamp, price)
}

// UsageRecords summarizes the usage reported for the subscription's metered
// price, or for price, in the current period unless params say otherwise.
func (s *Subscription) UsageRecords(ctx context.Context, params *stripe.BillingMeterEventSummaryListParams, price string) ([]*stripe.BillingMeterEventSummary, error) {
	if price == "" {
		if err := s.guardAgainstMultiplePrices(); err != nil {
			return nil, err
		}
		price = *s.StripePrice
	}
	item, err := s.FindItemOrFail(ctx, price)
	if err != nil {
		return nil, err
	}

	return item.UsageRecords(ctx, params)
}

// UsageRecordsFor summarizes the usage reported for price.
func (s *Subscription) UsageRecordsFor(ctx context.Context, price string, params *stripe.BillingMeterEventSummaryListParams) ([]*stripe.BillingMeterEventSummary, error) {
	return s.UsageRecords(ctx, params, price)
}
