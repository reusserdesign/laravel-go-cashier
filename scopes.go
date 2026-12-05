package cashier

import (
	"context"

	"go.laravel.com/date"
	"go.laravel.com/model"
)

// SubscriptionScope narrows a query of subscriptions, as Laravel Cashier's
// query scopes on Subscription do:
//
//	active, err := model.Query[cashier.Subscription]().Scope(cashier.ActiveScope(r)).Get(r)
type SubscriptionScope = func(*model.Builder[Subscription]) *model.Builder[Subscription]

// ActiveScope keeps the subscriptions [Subscription.Active] reports active.
func ActiveScope(ctx context.Context) SubscriptionScope {
	cfg := From(ctx).config
	now := date.Now(ctx)

	return func(query *model.Builder[Subscription]) *model.Builder[Subscription] {
		query = query.WhereGroup(func(q *model.Builder[Subscription]) *model.Builder[Subscription] {
			return q.WhereNull("ends_at").OrWhereGt("ends_at", now)
		}).WhereNe("stripe_status", StatusIncompleteExpired).WhereNe("stripe_status", StatusUnpaid)
		if cfg.DeactivatePastDue {
			query = query.WhereNe("stripe_status", StatusPastDue)
		}
		if cfg.DeactivateIncomplete {
			query = query.WhereNe("stripe_status", StatusIncomplete)
		}

		return query
	}
}

// IncompleteScope keeps incomplete subscriptions.
func IncompleteScope(query *model.Builder[Subscription]) *model.Builder[Subscription] {
	return query.WhereEq("stripe_status", StatusIncomplete)
}

// PastDueScope keeps past due subscriptions.
func PastDueScope(query *model.Builder[Subscription]) *model.Builder[Subscription] {
	return query.WhereEq("stripe_status", StatusPastDue)
}

// CanceledScope keeps canceled subscriptions, ended or not.
func CanceledScope(query *model.Builder[Subscription]) *model.Builder[Subscription] {
	return query.WhereNotNull("ends_at")
}

// NotCanceledScope keeps subscriptions that weren't canceled.
func NotCanceledScope(query *model.Builder[Subscription]) *model.Builder[Subscription] {
	return query.WhereNull("ends_at")
}

// OnTrialScope keeps subscriptions on trial.
func OnTrialScope(ctx context.Context) SubscriptionScope {
	now := date.Now(ctx)

	return func(query *model.Builder[Subscription]) *model.Builder[Subscription] {
		return query.WhereNotNull("trial_ends_at").WhereGt("trial_ends_at", now)
	}
}

// ExpiredTrialScope keeps subscriptions whose trial has ended.
func ExpiredTrialScope(ctx context.Context) SubscriptionScope {
	now := date.Now(ctx)

	return func(query *model.Builder[Subscription]) *model.Builder[Subscription] {
		return query.WhereNotNull("trial_ends_at").WhereLt("trial_ends_at", now)
	}
}

// NotOnTrialScope keeps subscriptions without a running trial.
func NotOnTrialScope(ctx context.Context) SubscriptionScope {
	now := date.Now(ctx)

	return func(query *model.Builder[Subscription]) *model.Builder[Subscription] {
		return query.WhereGroup(func(q *model.Builder[Subscription]) *model.Builder[Subscription] {
			return q.WhereNull("trial_ends_at").OrWhereLe("trial_ends_at", now)
		})
	}
}

// OnGracePeriodScope keeps canceled subscriptions that are still running.
func OnGracePeriodScope(ctx context.Context) SubscriptionScope {
	now := date.Now(ctx)

	return func(query *model.Builder[Subscription]) *model.Builder[Subscription] {
		return query.WhereNotNull("ends_at").WhereGt("ends_at", now)
	}
}

// NotOnGracePeriodScope keeps subscriptions that aren't on a grace period.
func NotOnGracePeriodScope(ctx context.Context) SubscriptionScope {
	now := date.Now(ctx)

	return func(query *model.Builder[Subscription]) *model.Builder[Subscription] {
		return query.WhereGroup(func(q *model.Builder[Subscription]) *model.Builder[Subscription] {
			return q.WhereNull("ends_at").OrWhereLe("ends_at", now)
		})
	}
}

// RecurringScope keeps subscriptions neither on trial nor canceled.
func RecurringScope(ctx context.Context) SubscriptionScope {
	notOnTrial := NotOnTrialScope(ctx)

	return func(query *model.Builder[Subscription]) *model.Builder[Subscription] {
		return NotCanceledScope(notOnTrial(query))
	}
}

// EndedScope keeps canceled subscriptions that have stopped.
func EndedScope(ctx context.Context) SubscriptionScope {
	notOnGracePeriod := NotOnGracePeriodScope(ctx)

	return func(query *model.Builder[Subscription]) *model.Builder[Subscription] {
		return notOnGracePeriod(CanceledScope(query))
	}
}
