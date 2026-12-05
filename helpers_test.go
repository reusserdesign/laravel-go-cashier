package cashier_test

import (
	"cmp"
	"context"
	"os"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/mysql"
	"go.laravel.com/db/postgres"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/mail"
	"go.laravel.com/model"
	"go.laravel.com/routing"
	"go.laravel.com/schema"
	"go.laravel.com/web"

	cashier "github.com/reusserdesign/laravel-go-cashier"
	"github.com/reusserdesign/laravel-go-cashier/cashiertest"
)

// Prices in the fake's catalog.
const (
	monthly   = "price_monthly"
	yearly    = "price_yearly"
	seats     = "price_seats"
	metered   = "price_metered"
	product   = "prod_app"
	meterID   = "mtr_api_calls"
	meterName = "api_calls"
)

// User is the host application's user, with Cashier's columns.
type User struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Email     string    `json:"email"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	cashier.Customer
}

func (u User) MailAddress() mail.Address {
	return mail.Address{Name: u.Name, Email: u.Email}
}

func createUsersTable(ctx context.Context) error {
	return schema.Create(ctx, "users", func(table *schema.Blueprint) {
		table.ID()
		table.String("name")
		table.String("email").Unique()
		table.Timestamps()
	})
}

// newApp builds a host application with Cashier pointed at a fake Stripe,
// which has a few prices and a meter.
func newApp(t testing.TB, configure ...func(cfg *cashier.Config)) (*laraveltest.Client, *cashiertest.Fake) {
	t.Helper()
	fake := cashiertest.New(t)
	fake.AddPrice(cashiertest.Price{ID: monthly, Product: product, UnitAmount: 1000})
	fake.AddPrice(cashiertest.Price{ID: yearly, Product: product, UnitAmount: 10000, Interval: "year"})
	fake.AddPrice(cashiertest.Price{ID: seats, Product: "prod_seats", UnitAmount: 500})
	fake.AddPrice(cashiertest.Price{ID: metered, Product: "prod_api", UnitAmount: 1, Meter: meterID})
	fake.AddMeter(meterID, meterName)

	client := newAppFor(t, fake, cashier.New[User](append([]func(cfg *cashier.Config){fake.Configure}, configure...)...))
	fake.SetClock(client.Now)

	return client, fake
}

func newAppFor(t testing.TB, fake *cashiertest.Fake, pkg laravel.Package, with ...laraveltest.Option) *laraveltest.Client {
	t.Helper()
	with = append([]laraveltest.Option{
		// CASHIER_TEST_DATABASE_URL runs the tests on another database, such as
		// a Postgres or MySQL database kept for them, which they wipe.
		laraveltest.Env(map[string]string{
			"DATABASE_URL":          cmp.Or(os.Getenv("CASHIER_TEST_DATABASE_URL"), "sqlite::memory:"),
			"STRIPE_WEBHOOK_SECRET": cashiertest.WebhookSecret,
			"APP_URL":               "http://localhost",
		}),
		laraveltest.RefreshDatabase,
	}, with...)

	return laraveltest.New(t, laravel.Options{
		Drivers:    []db.Driver{sqlite.Driver, postgres.Driver, mysql.Driver},
		Packages:   []laravel.Package{pkg},
		Migrations: []db.Migration{{Name: "0001_01_01_000000_create_users_table", Run: createUsersTable}},
		Routes: laravel.Routes{
			Web: func(route *routing.Router, _ *config.Config) {
				route.Get("/home", func(*web.Request) *web.Response { return web.Text("Home") }).Name("home")
			},
		},
	}, with...)
}

func createUser(t testing.TB, client *laraveltest.Client, email string) *User {
	t.Helper()
	user := User{Name: "Taylor Otwell", Email: email}
	if err := model.Create(client.Context(), &user); err != nil {
		t.Fatal(err)
	}

	return &user
}

func taylor(t testing.TB, client *laraveltest.Client) *User {
	return createUser(t, client, "taylor@laravel.com")
}

// customer makes taylor a Stripe customer.
func customer(t testing.TB, client *laraveltest.Client) *User {
	t.Helper()
	user := taylor(t, client)
	if _, err := cashier.For(user).CreateAsStripeCustomer(client.Context(), nil); err != nil {
		t.Fatal(err)
	}

	return user
}

// subscribed starts taylor on the monthly price with a Visa card.
func subscribed(t testing.TB, client *laraveltest.Client) (*User, *cashier.Subscription) {
	t.Helper()
	user := taylor(t, client)
	subscription, err := cashier.For(user).NewSubscription("default", monthly).Create(client.Context(), cashiertest.CardVisa)
	if err != nil {
		t.Fatal(err)
	}

	return user, subscription
}

func must[T any](t testing.TB) func(value T, err error) T {
	return func(value T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}

		return value
	}
}

func check(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func fresh(t testing.TB, client *laraveltest.Client, user *User) *User {
	t.Helper()
	reloaded, err := model.Find[User](client.Context(), user.ID)
	check(t, err)

	return &reloaded
}
