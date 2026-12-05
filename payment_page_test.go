package cashier_test

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"

	cashier "github.com/reusserdesign/laravel-go-cashier"
	"github.com/reusserdesign/laravel-go-cashier/cashiertest"
)

// incompletePayment starts taylor on a subscription whose payment needs 3D
// Secure, returning the payment.
func incompletePayment(t testing.TB, client interface{ Context() context.Context }, user *User) *cashier.Payment {
	t.Helper()
	_, err := cashier.For(user).NewSubscription("default", monthly).Create(client.Context(), cashiertest.CardThreeDSecure)
	var incomplete *cashier.IncompletePaymentError
	if !errors.As(err, &incomplete) {
		t.Fatalf("got %v, want an IncompletePaymentError", err)
	}

	return incomplete.Payment
}

func TestThePaymentPageShowsThePayment(t *testing.T) {
	client, _ := newApp(t)
	user := taylor(t, client)
	payment := incompletePayment(t, client, user)

	res := client.Get(client.Route("cashier.payment", "id", payment.ID()) + "?redirect=/home").AssertOK()

	res.AssertSee("Your $10.00 payment").AssertSee("pk_test_cashiertest").AssertSee(payment.ClientSecret())
	res.AssertSee(`data-redirect="http://localhost/home"`).AssertSee("Taylor Otwell").AssertSee("taylor@laravel.com")
	if !strings.Contains(res.Body, `"status":"requires_action"`) {
		t.Fatalf("the page doesn't carry the payment intent: %s", res.Body)
	}
	if !strings.Contains(res.Body, url.QueryEscape("http://localhost/home")) {
		t.Fatal("the return URL doesn't carry the redirect")
	}
}

func TestThePaymentPageSaysWhenConfirmationFailed(t *testing.T) {
	client, _ := newApp(t)
	payment := incompletePayment(t, client, taylor(t, client))

	client.Get("/stripe/payment/" + payment.ID() + "?redirect_status=failed").AssertOK().
		AssertSee("Something went wrong when trying to confirm the payment")
}

func TestAnUnknownPaymentIsNotFound(t *testing.T) {
	client, _ := newApp(t)

	client.Get("/stripe/payment/pi_missing").AssertNotFound()
}

func TestThePaymentPageOnlyRedirectsWithinTheSite(t *testing.T) {
	client, _ := newApp(t)
	payment := incompletePayment(t, client, taylor(t, client))
	page := "/stripe/payment/" + payment.ID()

	client.Get(page + "?redirect=" + url.QueryEscape("https://evil.example/steal")).AssertForbidden()
	client.Get(page + "?redirect=" + url.QueryEscape("//evil.example/steal")).AssertForbidden()
	client.Get(page + "?redirect=" + url.QueryEscape("javascript:alert(1)")).AssertForbidden()
	// The test client's requests are for example.com.
	client.Get(page + "?redirect=" + url.QueryEscape("http://example.com/billing")).AssertOK().
		AssertSee(`data-redirect="http://example.com/billing"`)
}

func TestTheWebhookCommandCreatesTheEndpoint(t *testing.T) {
	client, fake := newApp(t)

	client.Command("cashier:webhook").AssertSuccessful().AssertErrorOutputContains("The Stripe webhook was created successfully")

	endpoints := fake.Objects("webhook_endpoint")
	if len(endpoints) != 1 || endpoints[0]["url"] != "http://localhost/stripe/webhook" || endpoints[0]["status"] != "enabled" {
		t.Fatalf("got endpoints %v", endpoints)
	}
	events, _ := endpoints[0]["enabled_events"].([]any)
	if len(events) != len(cashier.DefaultWebhookEvents) || endpoints[0]["api_version"] == nil {
		t.Fatalf("the endpoint has events %v and version %v", events, endpoints[0]["api_version"])
	}

	client.Command("cashier:webhook --url=https://example.com/hook --api-version=2025-01-01 --disabled").AssertSuccessful().
		AssertErrorOutputContains("disabled as requested")
	latest := fake.Objects("webhook_endpoint")[1]
	if latest["url"] != "https://example.com/hook" || latest["api_version"] != "2025-01-01" || latest["status"] != "disabled" {
		t.Fatalf("got endpoint %v", latest)
	}
}

func TestStripeErrorsReachTheCaller(t *testing.T) {
	client, fake := newApp(t)
	user := customer(t, client)
	fake.Fail("GET", "/v1/customers/"+*user.StripeID, 500, "api_error", "Stripe is down")

	_, err := cashier.For(user).AsStripeCustomer(client.Context())

	if err == nil || !strings.Contains(err.Error(), "Stripe is down") {
		t.Fatalf("got %v", err)
	}
}

func TestAmountsMayBeFormattedByTheApplication(t *testing.T) {
	client, _ := newApp(t, func(cfg *cashier.Config) {
		cfg.FormatAmount = func(amount int64, currency, locale string) string {
			return strings.ToUpper(currency) + " " + locale
		}
	})

	if got := cashier.From(client.Context()).FormatAmount(1000, ""); got != "USD en" {
		t.Fatalf("got %q", got)
	}
}
