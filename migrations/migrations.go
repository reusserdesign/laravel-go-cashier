// Package migrations adds Cashier's columns to the users table and creates
// the subscriptions and subscription_items tables, with Laravel Cashier's
// names, so an application moving from PHP keeps its data.
package migrations

import (
	"context"

	"go.laravel.com/db"
	"go.laravel.com/schema"
)

// All are Cashier's migrations, in the order Laravel Cashier runs them. The
// users table must exist first.
var All = []db.Migration{
	{Name: "2019_05_03_000001_create_customer_columns", Run: createCustomerColumns},
	{Name: "2019_05_03_000002_create_subscriptions_table", Run: createSubscriptionsTable},
	{Name: "2019_05_03_000003_create_subscription_items_table", Run: createSubscriptionItemsTable},
	{Name: "2025_06_06_000004_add_meter_id_to_subscription_items_table", Run: addMeterID},
	{Name: "2025_06_06_000005_add_meter_event_name_to_subscription_items_table", Run: addMeterEventName},
}

// createCustomerColumns adds the user's Stripe customer ID, the brand and
// last four digits of their default payment method, and a generic trial
// that needs no subscription.
func createCustomerColumns(ctx context.Context) error {
	return schema.Alter(ctx, "users", func(table *schema.Blueprint) {
		table.String("stripe_id").Nullable().Index()
		table.String("pm_type").Nullable()
		table.String("pm_last_four").Length(4).Nullable()
		table.Timestamp("trial_ends_at").Nullable()
	})
}

func createSubscriptionsTable(ctx context.Context) error {
	return schema.Create(ctx, "subscriptions", func(table *schema.Blueprint) {
		table.ID()
		table.ForeignID("user_id")
		table.String("type")
		table.String("stripe_id").Unique()
		table.String("stripe_status")
		table.String("stripe_price").Nullable()
		table.Integer("quantity").Nullable()
		table.Timestamp("trial_ends_at").Nullable()
		table.Timestamp("ends_at").Nullable()
		table.Timestamps()
		table.Index("user_id", "stripe_status")
	})
}

func createSubscriptionItemsTable(ctx context.Context) error {
	return schema.Create(ctx, "subscription_items", func(table *schema.Blueprint) {
		table.ID()
		table.ForeignID("subscription_id")
		table.String("stripe_id").Unique()
		table.String("stripe_product")
		table.String("stripe_price")
		table.Integer("quantity").Nullable()
		table.Timestamps()
		table.Index("subscription_id", "stripe_price")
	})
}

// addMeterID records the billing meter a metered price reports usage to.
func addMeterID(ctx context.Context) error {
	return schema.Alter(ctx, "subscription_items", func(table *schema.Blueprint) {
		table.String("meter_id").Nullable()
	})
}

// addMeterEventName records the event name usage for that meter is sent as.
func addMeterEventName(ctx context.Context) error {
	return schema.Alter(ctx, "subscription_items", func(table *schema.Blueprint) {
		table.String("meter_event_name").Nullable()
	})
}
