package cashier

import (
	"context"
	"strconv"
	"time"

	"github.com/stripe/stripe-go/v87"

	"go.laravel.com/date"
	"go.laravel.com/str"
)

// Meters lists the account's billing meters.
func (b *Billable[U]) Meters(ctx context.Context, params *stripe.BillingMeterListParams) ([]*stripe.BillingMeter, error) {
	if params == nil {
		params = &stripe.BillingMeterListParams{}
	}
	params.Single = true
	list := Stripe(ctx).V1BillingMeters.List(ctx, params)

	return list.Data(), list.Err()
}

// ReportMeterEvent reports quantity of usage of the customer to the meter
// whose event name is meter. params may be nil, or set a timestamp.
func (b *Billable[U]) ReportMeterEvent(ctx context.Context, meter string, quantity int64, params *stripe.V2BillingMeterEventCreateParams) (*stripe.V2BillingMeterEvent, error) {
	if err := b.assertCustomerExists(); err != nil {
		return nil, err
	}
	if params == nil {
		params = &stripe.V2BillingMeterEventCreateParams{}
	}
	params.EventName = stripe.String(meter)
	params.Payload = map[string]string{"stripe_customer_id": b.StripeID(), "value": formatInt(quantity)}
	if params.Identifier == nil {
		params.Identifier = stripe.String(str.UUID())
	}

	return Stripe(ctx).V2BillingMeterEvents.Create(ctx, params)
}

// MeterEventSummaries summarizes the customer's usage reported to the meter
// with meterID, from start until end, or now when end is zero.
func (b *Billable[U]) MeterEventSummaries(ctx context.Context, meterID string, start, end time.Time, params *stripe.BillingMeterEventSummaryListParams) ([]*stripe.BillingMeterEventSummary, error) {
	if err := b.assertCustomerExists(); err != nil {
		return nil, err
	}
	if end.IsZero() {
		end = date.Now(ctx)
	}
	startTime := start.Unix()
	if start.IsZero() {
		startTime = 1
	}
	if params == nil {
		params = &stripe.BillingMeterEventSummaryListParams{}
	}
	params.ID = stripe.String(meterID)
	params.Customer = stripe.String(b.StripeID())
	params.StartTime = stripe.Int64(startTime)
	params.EndTime = stripe.Int64(end.Unix())
	params.Single = true
	list := Stripe(ctx).V1BillingMeterEventSummaries.List(ctx, params)

	return list.Data(), list.Err()
}

func formatInt(n int64) string {
	return strconv.FormatInt(n, 10)
}
