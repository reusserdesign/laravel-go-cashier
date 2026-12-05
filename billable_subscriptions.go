package cashier

import (
	"context"
	"time"

	"github.com/stripe/stripe-go/v87"

	"go.laravel.com/date"
	"go.laravel.com/model"
)

// Owner is the user a subscription belongs to, whatever the user type: what
// [Subscription] needs from it.
type Owner interface {
	// StripeID is the user's Stripe customer ID.
	StripeID() string
	// TaxRates are the tax rates applied to all of the user's subscriptions.
	TaxRates() []string
	// PriceTaxRates are the tax rates applied to each price.
	PriceTaxRates() map[string][]string
	// Invoice invoices what the user owes now.
	Invoice(ctx context.Context, params *stripe.InvoiceCreateParams, pay *stripe.InvoicePayParams) (*Invoice, error)
	// UpcomingInvoice previews the user's next invoice.
	UpcomingInvoice(ctx context.Context, params *stripe.InvoiceCreatePreviewParams) (*Invoice, error)
	// Invoices lists the user's invoices.
	Invoices(ctx context.Context, includePending bool, params *stripe.InvoiceListParams) ([]*Invoice, error)
}

var _ Owner = (*Billable[struct{ Customer }])(nil)

// owner returns the user whose key is id as an Owner.
func (s *Service) owner(ctx context.Context, id int64) (Owner, error) {
	return s.findOwner(ctx, id)
}

// findOwnerOf returns the user of type U whose key is id.
func findOwnerOf[U any](ctx context.Context, id int64) (Owner, error) {
	user, err := model.Find[U](ctx, id)
	if err != nil {
		return nil, err
	}

	return forAny(&user), nil
}

// Subscriptions returns the user's subscriptions, newest first, with their
// items.
func (b *Billable[U]) Subscriptions(ctx context.Context) ([]Subscription, error) {
	id, err := b.key()
	if err != nil {
		return nil, err
	}

	return model.Query[Subscription]().With("items").WhereEq("user_id", id).OrderByDesc("created_at").OrderByDesc("id").Get(ctx)
}

// Subscription returns the user's newest subscription of type kind, or nil.
func (b *Billable[U]) Subscription(ctx context.Context, kind string) (*Subscription, error) {
	id, err := b.key()
	if err != nil {
		return nil, err
	}
	subscriptions, err := model.Query[Subscription]().With("items").WhereEq("user_id", id).WhereEq("type", kind).
		OrderByDesc("created_at").OrderByDesc("id").Limit(1).Get(ctx)
	if err != nil || len(subscriptions) == 0 {
		return nil, err
	}

	return &subscriptions[0], nil
}

// Subscribed reports whether the user has a valid subscription of type kind,
// to price when price isn't "".
func (b *Billable[U]) Subscribed(ctx context.Context, kind string, price string) (bool, error) {
	subscription, err := b.Subscription(ctx, kind)
	if err != nil || subscription == nil || !subscription.Valid(ctx) {
		return false, err
	}

	return price == "" || subscription.HasPrice(price), nil
}

// SubscribedToProduct reports whether the user's valid subscription of type
// kind is to one of products.
func (b *Billable[U]) SubscribedToProduct(ctx context.Context, kind string, products ...string) (bool, error) {
	subscription, err := b.Subscription(ctx, kind)
	if err != nil || subscription == nil || !subscription.Valid(ctx) {
		return false, err
	}
	for _, product := range products {
		if subscription.HasProduct(product) {
			return true, nil
		}
	}

	return false, nil
}

// SubscribedToPrice reports whether the user's valid subscription of type
// kind is to one of prices.
func (b *Billable[U]) SubscribedToPrice(ctx context.Context, kind string, prices ...string) (bool, error) {
	subscription, err := b.Subscription(ctx, kind)
	if err != nil || subscription == nil || !subscription.Valid(ctx) {
		return false, err
	}
	for _, price := range prices {
		if subscription.HasPrice(price) {
			return true, nil
		}
	}

	return false, nil
}

// OnProduct reports whether any of the user's valid subscriptions is to
// product.
func (b *Billable[U]) OnProduct(ctx context.Context, product string) (bool, error) {
	subscriptions, err := b.Subscriptions(ctx)
	if err != nil {
		return false, err
	}
	for i := range subscriptions {
		if subscriptions[i].Valid(ctx) && subscriptions[i].HasProduct(product) {
			return true, nil
		}
	}

	return false, nil
}

// OnPrice reports whether any of the user's valid subscriptions is to price.
func (b *Billable[U]) OnPrice(ctx context.Context, price string) (bool, error) {
	subscriptions, err := b.Subscriptions(ctx)
	if err != nil {
		return false, err
	}
	for i := range subscriptions {
		if subscriptions[i].Valid(ctx) && subscriptions[i].HasPrice(price) {
			return true, nil
		}
	}

	return false, nil
}

// OnTrial reports whether the user's subscription of type kind is on trial,
// with price when price isn't "". Called with kind "", it also reports a
// generic trial, then checks the default subscription.
func (b *Billable[U]) OnTrial(ctx context.Context, kind string, price string) (bool, error) {
	if kind == "" {
		if b.OnGenericTrial(ctx) {
			return true, nil
		}
		kind = DefaultType
	}
	subscription, err := b.Subscription(ctx, kind)
	if err != nil || subscription == nil || !subscription.OnTrial(ctx) {
		return false, err
	}

	return price == "" || subscription.HasPrice(price), nil
}

// HasExpiredTrial reports whether the trial of the user's subscription of
// type kind has ended. Called with kind "", it also reports an expired
// generic trial, then checks the default subscription.
func (b *Billable[U]) HasExpiredTrial(ctx context.Context, kind string, price string) (bool, error) {
	if kind == "" {
		if b.HasExpiredGenericTrial(ctx) {
			return true, nil
		}
		kind = DefaultType
	}
	subscription, err := b.Subscription(ctx, kind)
	if err != nil || subscription == nil || !subscription.HasExpiredTrial(ctx) {
		return false, err
	}

	return price == "" || subscription.HasPrice(price), nil
}

// OnGenericTrial reports whether the user's trial without a subscription is
// running.
func (b *Billable[U]) OnGenericTrial(ctx context.Context) bool {
	return b.customer.TrialEndsAt != nil && b.customer.TrialEndsAt.After(date.Now(ctx))
}

// HasExpiredGenericTrial reports whether the user's trial without a
// subscription has ended.
func (b *Billable[U]) HasExpiredGenericTrial(ctx context.Context) bool {
	return b.customer.TrialEndsAt != nil && b.customer.TrialEndsAt.Before(date.Now(ctx))
}

// TrialEndsAt is when the trial of the user's subscription of type kind
// ends. Called with kind "" during a generic trial, it's the generic trial's
// end.
func (b *Billable[U]) TrialEndsAt(ctx context.Context, kind string) (*time.Time, error) {
	if kind == "" {
		if b.OnGenericTrial(ctx) {
			return b.customer.TrialEndsAt, nil
		}
		kind = DefaultType
	}
	subscription, err := b.Subscription(ctx, kind)
	if err != nil {
		return nil, err
	}
	if subscription != nil {
		return subscription.TrialEndsAt, nil
	}

	return b.customer.TrialEndsAt, nil
}

// HasIncompletePayment reports whether the payment of the user's subscription
// of type kind needs them.
func (b *Billable[U]) HasIncompletePayment(ctx context.Context, kind string) (bool, error) {
	subscription, err := b.Subscription(ctx, kind)
	if err != nil || subscription == nil {
		return false, err
	}

	return subscription.HasIncompletePayment(), nil
}

// OnGenericTrialScope limits a query of users to those on a generic trial.
func OnGenericTrialScope[U any](ctx context.Context) func(*model.Builder[U]) *model.Builder[U] {
	return func(query *model.Builder[U]) *model.Builder[U] {
		return query.WhereNotNull("trial_ends_at").WhereGt("trial_ends_at", date.Now(ctx))
	}
}

// HasExpiredGenericTrialScope limits a query of users to those whose generic
// trial has ended.
func HasExpiredGenericTrialScope[U any](ctx context.Context) func(*model.Builder[U]) *model.Builder[U] {
	return func(query *model.Builder[U]) *model.Builder[U] {
		return query.WhereNotNull("trial_ends_at").WhereLt("trial_ends_at", date.Now(ctx))
	}
}
