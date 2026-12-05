package cashier_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/stripe/stripe-go/v87"

	"go.laravel.com/laraveltest"

	cashier "github.com/reusserdesign/laravel-go-cashier"
	"github.com/reusserdesign/laravel-go-cashier/cashiertest"
)

// An application's tests point its Cashier at the fake through the
// environment, without changing bootstrap.Options.
func TestTheFakeWorksThroughTheEnvironment(t *testing.T) {
	fake := cashiertest.New(t)
	fake.AddPrice(cashiertest.Price{ID: monthly, Product: product, UnitAmount: 1000})
	client := newAppFor(t, fake, cashier.New[User](), laraveltest.Env(fake.Env()))
	user := taylor(t, client)

	subscription := must[*cashier.Subscription](t)(cashier.For(user).NewSubscription("default", monthly).Create(client.Context(), cashiertest.CardVisa))

	if fake.Object("subscription", subscription.StripeID) == nil {
		t.Fatal("the fake has no subscription")
	}
	if cashier.From(client.Context()).Config().Key != "pk_test_cashiertest" {
		t.Fatal("STRIPE_KEY wasn't read")
	}
}

func TestTheFakeRefusesAWrongKey(t *testing.T) {
	fake := cashiertest.New(t)
	client := newAppFor(t, fake, cashier.New[User](fake.Configure, func(cfg *cashier.Config) { cfg.Secret = "sk_test_wrong" }))
	user := taylor(t, client)

	_, err := cashier.For(user).CreateAsStripeCustomer(client.Context(), nil)

	var stripeErr *stripe.Error
	if !errors.As(err, &stripeErr) || stripeErr.HTTPStatusCode != http.StatusUnauthorized {
		t.Fatalf("got %v, want a 401", err)
	}
}

func TestTheFakeRecordsRequests(t *testing.T) {
	client, fake := newApp(t)
	customer(t, client)

	if len(fake.Requests("", "")) != 1 || len(fake.Requests("POST", "")) != 1 || len(fake.Requests("GET", "")) != 0 {
		t.Fatalf("got requests %v", fake.Requests("", ""))
	}
}
