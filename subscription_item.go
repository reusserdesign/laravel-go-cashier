package cashier

import (
	"context"
	"errors"
	"time"

	"github.com/stripe/stripe-go/v87"

	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/str"
)

// SubscriptionItem is a row of the subscription_items table: one price of a
// subscription, with its quantity.
type SubscriptionItem struct {
	ID             int64  `json:"id"`
	SubscriptionID int64  `json:"subscription_id"`
	StripeID       string `json:"stripe_id" db:"stripe_id"`
	StripeProduct  string `json:"stripe_product" db:"stripe_product"`
	StripePrice    string `json:"stripe_price" db:"stripe_price"`
	// MeterID is the billing meter a metered price reports usage to.
	MeterID *string `json:"meter_id" db:"meter_id"`
	// Quantity is nil for a metered price.
	Quantity *int64 `json:"quantity"`
	// MeterEventName is the event name the meter counts.
	MeterEventName *string   `json:"meter_event_name" db:"meter_event_name"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`

	subscription *Subscription
	change       changeOptions
}

// TableName is subscription_items.
func (SubscriptionItem) TableName() string { return "subscription_items" }

// ErrNoMeter is returned when reporting usage for a price that has no billing
// meter. Stripe's legacy usage records aren't supported.
var ErrNoMeter = errors.New("cashier: price must have a meter to report usage; legacy usage records are no longer supported")

// Subscription returns the subscription the item belongs to.
func (i *SubscriptionItem) Subscription(ctx context.Context) (*Subscription, error) {
	if i.subscription == nil {
		subscription, err := model.Find[Subscription](ctx, i.SubscriptionID)
		if err != nil {
			return nil, err
		}
		i.subscription = &subscription
	}

	return i.subscription, nil
}

// NoProrate makes the next change without prorating.
func (i *SubscriptionItem) NoProrate() *SubscriptionItem {
	i.change.prorationBehavior = ProrationNone

	return i
}

// AlwaysInvoice invoices the prorations of the next change straight away.
func (i *SubscriptionItem) AlwaysInvoice() *SubscriptionItem {
	i.change.prorationBehavior = ProrationAlwaysInvoice

	return i
}

// SetProrationBehavior sets how the next change is prorated.
func (i *SubscriptionItem) SetProrationBehavior(behavior string) *SubscriptionItem {
	i.change.prorationBehavior = behavior

	return i
}

// SetPaymentBehavior sets what Stripe does when the next change's payment
// fails, such as [PaymentBehaviorErrorIfIncomplete].
func (i *SubscriptionItem) SetPaymentBehavior(behavior string) *SubscriptionItem {
	i.change.paymentBehavior = behavior

	return i
}

// IgnoreIncompletePayments returns from the next change without confirming a
// payment it left incomplete.
func (i *SubscriptionItem) IgnoreIncompletePayments() *SubscriptionItem {
	i.change.ignoreIncomplete = true

	return i
}

// IncrementQuantity adds count to the item's quantity.
func (i *SubscriptionItem) IncrementQuantity(ctx context.Context, count int64) error {
	return i.UpdateQuantity(ctx, quantityOf(i.Quantity)+count)
}

// IncrementAndInvoice adds count to the quantity and invoices the prorations
// straight away.
func (i *SubscriptionItem) IncrementAndInvoice(ctx context.Context, count int64) error {
	i.AlwaysInvoice()

	return i.IncrementQuantity(ctx, count)
}

// DecrementQuantity takes count off the quantity, which stays at least 1.
func (i *SubscriptionItem) DecrementQuantity(ctx context.Context, count int64) error {
	return i.UpdateQuantity(ctx, max(1, quantityOf(i.Quantity)-count))
}

// UpdateQuantity sets the item's quantity.
func (i *SubscriptionItem) UpdateQuantity(ctx context.Context, quantity int64) error {
	subscription, err := i.Subscription(ctx)
	if err != nil {
		return err
	}
	if err := subscription.guardAgainstIncomplete(); err != nil {
		return err
	}
	stripeItem, err := i.UpdateStripeSubscriptionItem(ctx, &stripe.SubscriptionItemUpdateParams{
		PaymentBehavior:   stripe.String(i.change.payment()),
		ProrationBehavior: stripe.String(i.change.proration()),
		Quantity:          stripe.Int64(quantity),
	})
	if err != nil {
		return err
	}
	if err := model.Update(ctx, i, db.Values{"quantity": stripeItem.Quantity}); err != nil {
		return err
	}

	return i.syncSubscription(ctx, subscription, db.Values{"quantity": stripeItem.Quantity})
}

// syncSubscription copies the subscription's status from Stripe, with
// singleValues when it has one price, then confirms an incomplete payment.
func (i *SubscriptionItem) syncSubscription(ctx context.Context, subscription *Subscription, singleValues db.Values) error {
	stripeSubscription, err := subscription.AsStripeSubscription(ctx)
	if err != nil {
		return err
	}
	values := db.Values{"stripe_status": string(stripeSubscription.Status)}
	if subscription.HasSinglePrice() {
		for column, value := range singleValues {
			values[column] = value
		}
	}
	if err := subscription.save(ctx, values); err != nil {
		return err
	}

	return subscription.handlePaymentFailure(ctx, &i.change, "")
}

// Swap replaces the item's price with price, keeping its quantity.
func (i *SubscriptionItem) Swap(ctx context.Context, price string, params *stripe.SubscriptionItemUpdateParams) error {
	subscription, err := i.Subscription(ctx)
	if err != nil {
		return err
	}
	if err := subscription.guardAgainstIncomplete(); err != nil {
		return err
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
		params = &stripe.SubscriptionItemUpdateParams{}
	}
	params.Price = stripe.String(price)
	if params.Quantity == nil && i.Quantity != nil {
		params.Quantity = i.Quantity
	}
	if params.PaymentBehavior == nil {
		params.PaymentBehavior = stripe.String(i.change.payment())
	}
	if params.ProrationBehavior == nil {
		params.ProrationBehavior = stripe.String(i.change.proration())
	}
	if rates := subscription.priceTaxRates(ctx, price); params.TaxRates == nil && rates != nil {
		params.TaxRates = stripe.StringSlice(rates)
	}
	stripeItem, err := i.UpdateStripeSubscriptionItem(ctx, params)
	if err != nil {
		return err
	}
	quantity := quantityPointer(stripeItem)
	err = model.Update(ctx, i, db.Values{
		"stripe_product":   productOf(stripeItem.Price),
		"stripe_price":     stripeItem.Price.ID,
		"meter_id":         meterID,
		"quantity":         quantity,
		"meter_event_name": eventName,
	})
	if err != nil {
		return err
	}

	return i.syncSubscription(ctx, subscription, db.Values{"stripe_price": price, "quantity": quantity})
}

// SwapAndInvoice swaps the price and invoices the prorations straight away.
func (i *SubscriptionItem) SwapAndInvoice(ctx context.Context, price string, params *stripe.SubscriptionItemUpdateParams) error {
	i.AlwaysInvoice()

	return i.Swap(ctx, price, params)
}

// meter returns the item's meter and event name, looking them up in Stripe
// and saving them the first time.
func (i *SubscriptionItem) meter(ctx context.Context, needEventName bool) (meterID, eventName string, err error) {
	if i.MeterEventName != nil && i.MeterID != nil {
		return *i.MeterID, *i.MeterEventName, nil
	}
	if i.MeterID != nil {
		meterID = *i.MeterID
	} else {
		price, err := Stripe(ctx).V1Prices.Retrieve(ctx, i.StripePrice, &stripe.PriceRetrieveParams{})
		if err != nil {
			return "", "", err
		}
		if price.Recurring == nil || price.Recurring.Meter == "" {
			return "", "", ErrNoMeter
		}
		meterID = price.Recurring.Meter
	}
	values := db.Values{"meter_id": meterID}
	if needEventName {
		meter, err := Stripe(ctx).V1BillingMeters.Retrieve(ctx, meterID, &stripe.BillingMeterRetrieveParams{})
		if err != nil {
			return "", "", err
		}
		eventName = meter.EventName
		values["meter_event_name"] = eventName
	}

	return meterID, eventName, model.Update(ctx, i, values)
}

// ReportUsage reports quantity of usage to the item's billing meter, at
// timestamp, or now when that's zero.
func (i *SubscriptionItem) ReportUsage(ctx context.Context, quantity int64, timestamp time.Time) (*stripe.V2BillingMeterEvent, error) {
	subscription, err := i.Subscription(ctx)
	if err != nil {
		return nil, err
	}
	owner, err := subscription.Owner(ctx)
	if err != nil {
		return nil, err
	}
	_, eventName, err := i.meter(ctx, true)
	if err != nil {
		return nil, err
	}
	if timestamp.IsZero() {
		timestamp = date.Now(ctx)
	}

	return Stripe(ctx).V2BillingMeterEvents.Create(ctx, &stripe.V2BillingMeterEventCreateParams{
		EventName:  stripe.String(eventName),
		Payload:    map[string]string{"stripe_customer_id": owner.StripeID(), "value": formatInt(quantity)},
		Timestamp:  stripe.Time(timestamp),
		Identifier: stripe.String(str.UUID()),
	})
}

// UsageRecords summarizes the usage reported to the item's meter, from the
// start of the current period until now unless params say otherwise.
func (i *SubscriptionItem) UsageRecords(ctx context.Context, params *stripe.BillingMeterEventSummaryListParams) ([]*stripe.BillingMeterEventSummary, error) {
	subscription, err := i.Subscription(ctx)
	if err != nil {
		return nil, err
	}
	owner, err := subscription.Owner(ctx)
	if err != nil {
		return nil, err
	}
	meterID, _, err := i.meter(ctx, false)
	if err != nil {
		return nil, err
	}
	if params == nil {
		params = &stripe.BillingMeterEventSummaryListParams{}
	}
	params.ID = stripe.String(meterID)
	if params.Customer == nil {
		params.Customer = stripe.String(owner.StripeID())
	}
	if params.StartTime == nil {
		start := int64(1)
		stripeItem, err := i.AsStripeSubscriptionItem(ctx)
		if err != nil {
			return nil, err
		}
		if stripeItem.CurrentPeriodStart != 0 {
			start = stripeItem.CurrentPeriodStart
		}
		params.StartTime = stripe.Int64(start)
	}
	if params.EndTime == nil {
		params.EndTime = stripe.Int64(date.Now(ctx).Unix())
	}
	params.Single = true
	list := Stripe(ctx).V1BillingMeterEventSummaries.List(ctx, params)

	return list.Data(), list.Err()
}

// OnTrial reports whether the item's subscription is on trial.
func (i *SubscriptionItem) OnTrial(ctx context.Context) (bool, error) {
	subscription, err := i.Subscription(ctx)
	if err != nil {
		return false, err
	}

	return subscription.OnTrial(ctx), nil
}

// OnGracePeriod reports whether the item's subscription is on its grace
// period.
func (i *SubscriptionItem) OnGracePeriod(ctx context.Context) (bool, error) {
	subscription, err := i.Subscription(ctx)
	if err != nil {
		return false, err
	}

	return subscription.OnGracePeriod(ctx), nil
}

// CurrentPeriodStart is the start of the item's current period, or nil.
func (i *SubscriptionItem) CurrentPeriodStart(ctx context.Context) (*time.Time, error) {
	stripeItem, err := i.AsStripeSubscriptionItem(ctx)
	if err != nil || stripeItem.CurrentPeriodStart == 0 {
		return nil, err
	}
	t := time.Unix(stripeItem.CurrentPeriodStart, 0).UTC()

	return &t, nil
}

// CurrentPeriodEnd is the end of the item's current period, or nil.
func (i *SubscriptionItem) CurrentPeriodEnd(ctx context.Context) (*time.Time, error) {
	stripeItem, err := i.AsStripeSubscriptionItem(ctx)
	if err != nil || stripeItem.CurrentPeriodEnd == 0 {
		return nil, err
	}
	t := time.Unix(stripeItem.CurrentPeriodEnd, 0).UTC()

	return &t, nil
}

// UpdateStripeSubscriptionItem updates the item in Stripe.
func (i *SubscriptionItem) UpdateStripeSubscriptionItem(ctx context.Context, params *stripe.SubscriptionItemUpdateParams) (*stripe.SubscriptionItem, error) {
	return Stripe(ctx).V1SubscriptionItems.Update(ctx, i.StripeID, params)
}

// AsStripeSubscriptionItem retrieves the item from Stripe, expanding the
// given fields.
func (i *SubscriptionItem) AsStripeSubscriptionItem(ctx context.Context, expand ...string) (*stripe.SubscriptionItem, error) {
	params := &stripe.SubscriptionItemRetrieveParams{}
	for _, field := range expand {
		params.AddExpand(field)
	}

	return Stripe(ctx).V1SubscriptionItems.Retrieve(ctx, i.StripeID, params)
}
