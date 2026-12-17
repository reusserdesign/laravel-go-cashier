package migrations_test

import (
	"cmp"
	"context"
	"os"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/db"
	"go.laravel.com/db/mysql"
	"go.laravel.com/db/postgres"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/schema"

	"github.com/reusserdesign/laravel-go-cashier/migrations"
)

func createUsersTable(ctx context.Context) error {
	return schema.Create(ctx, "users", func(table *schema.Blueprint) {
		table.ID()
		table.String("email")
	})
}

// The migrations give an application Laravel Cashier's tables and columns, so
// data moved from a PHP application fits.
func TestTheMigrationsCreateLaravelCashiersSchema(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{
		Drivers:    []db.Driver{sqlite.Driver, postgres.Driver, mysql.Driver},
		Migrations: append([]db.Migration{{Name: "0001_01_01_000000_create_users_table", Run: createUsersTable}}, migrations.All...),
	}, laraveltest.Env(map[string]string{
		"DATABASE_URL": cmp.Or(os.Getenv("CASHIER_TEST_DATABASE_URL"), "sqlite::memory:"),
	}), laraveltest.RefreshDatabase)
	ctx := client.Context()

	columns := map[string][]string{
		"users":              {"stripe_id", "pm_type", "pm_last_four", "trial_ends_at"},
		"subscriptions":      {"id", "user_id", "type", "stripe_id", "stripe_status", "stripe_price", "quantity", "trial_ends_at", "ends_at", "created_at", "updated_at"},
		"subscription_items": {"id", "subscription_id", "stripe_id", "stripe_product", "stripe_price", "meter_id", "meter_event_name", "quantity", "created_at", "updated_at"},
	}
	for table, names := range columns {
		has, err := schema.HasColumns(ctx, table, names...)
		if err != nil {
			t.Fatal(err)
		}
		if !has {
			t.Errorf("%s is missing some of %v", table, names)
		}
	}

	for _, check := range []struct {
		name    string
		has     func(ctx context.Context, table string, columns ...string) (bool, error)
		table   string
		columns []string
	}{
		{"an index", schema.HasIndex, "users", []string{"stripe_id"}},
		{"an index", schema.HasIndex, "subscriptions", []string{"user_id", "stripe_status"}},
		{"an index", schema.HasIndex, "subscription_items", []string{"subscription_id", "stripe_price"}},
		{"a unique index", schema.HasUnique, "subscriptions", []string{"stripe_id"}},
		{"a unique index", schema.HasUnique, "subscription_items", []string{"stripe_id"}},
	} {
		has, err := check.has(ctx, check.table, check.columns...)
		if err != nil {
			t.Fatal(err)
		}
		if !has {
			t.Errorf("%s has no %s on %v", check.table, check.name, check.columns)
		}
	}
}
