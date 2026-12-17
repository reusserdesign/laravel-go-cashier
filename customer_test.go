package cashier_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stripe/stripe-go/v87"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/laraveltest"

	cashier "github.com/reusserdesign/laravel-go-cashier"
)

func TestCreatingACustomerSavesTheStripeIDAndSendsTheUsersDetails(t *testing.T) {
	client, fake := newApp(t)
	user := taylor(t, client)
	billable := cashier.For(user)
	if billable.HasStripeID() {
		t.Fatal("a new user is already a customer")
	}

	created := must[*stripe.Customer](t)(billable.CreateAsStripeCustomer(client.Context(), nil))

	if billable.StripeID() != created.ID || *user.StripeID != created.ID {
		t.Fatalf("the user's stripe_id is %q, want %q", billable.StripeID(), created.ID)
	}
	client.AssertDatabaseHas("users", map[string]any{"id": user.ID, "stripe_id": created.ID})
	form := fake.LastRequest(t, "POST", "/v1/customers").Form
	if form["name"] != "Taylor Otwell" || form["email"] != "taylor@laravel.com" {
		t.Fatalf("the customer was created with %v", form)
	}

	_, err := billable.CreateAsStripeCustomer(client.Context(), nil)
	var already *cashier.CustomerAlreadyCreatedError
	if !errors.As(err, &already) {
		t.Fatalf("creating the customer again returned %v", err)
	}
}

func TestCreateOrGetReturnsTheExistingCustomer(t *testing.T) {
	client, fake := newApp(t)
	user := customer(t, client)

	got := must[*stripe.Customer](t)(cashier.For(user).CreateOrGetStripeCustomer(client.Context(), nil))

	if got.ID != *user.StripeID {
		t.Fatalf("got customer %s, want %s", got.ID, *user.StripeID)
	}
	if len(fake.Requests("POST", "/v1/customers")) != 1 {
		t.Fatal("a second customer was created")
	}
}

func TestCallsThatNeedACustomerSayWhenThereIsNone(t *testing.T) {
	client, _ := newApp(t)
	user := taylor(t, client)

	_, err := cashier.For(user).AsStripeCustomer(client.Context())
	var invalid *cashier.InvalidCustomerError
	if !errors.As(err, &invalid) || !strings.Contains(err.Error(), "not a Stripe customer yet") {
		t.Fatalf("got %v, want an InvalidCustomerError", err)
	}
	balance := must[int64](t)(cashier.For(user).RawBalance(client.Context()))
	if balance != 0 {
		t.Fatalf("a user who isn't a customer has a balance of %d", balance)
	}
}

type namedUser struct {
	User
}

func (namedUser) StripeName() string  { return "Laravel LLC" }
func (namedUser) StripeEmail() string { return "billing@laravel.com" }

func TestTheUserTypeMayNameTheCustomer(t *testing.T) {
	client, fake := newApp(t)
	user := namedUser{User: *taylor(t, client)}

	// namedUser embeds User, whose Customer gives it BillingCustomer.
	billable := cashier.For(&user)
	if billable.StripeName() != "Laravel LLC" || billable.StripeEmail() != "billing@laravel.com" {
		t.Fatalf("got %q <%s>", billable.StripeName(), billable.StripeEmail())
	}

	_ = fake
}

func TestSyncingCopiesTheDetailsToStripe(t *testing.T) {
	client, fake := newApp(t)
	user := customer(t, client)
	user.Name = "Taylor"

	must[*stripe.Customer](t)(cashier.For(user).SyncStripeCustomerDetails(client.Context()))

	stored := fake.Object("customer", *user.StripeID)
	if stored["name"] != "Taylor" {
		t.Fatalf("Stripe has the name %v", stored["name"])
	}
	updated := must[*stripe.Customer](t)(cashier.For(user).UpdateStripeCustomer(client.Context(), &stripe.CustomerUpdateParams{Phone: stripe.String("555-0100")}))
	if updated.Phone != "555-0100" {
		t.Fatalf("the phone is %q", updated.Phone)
	}
}

func TestBalances(t *testing.T) {
	client, _ := newApp(t)
	user := customer(t, client)
	billable := cashier.For(user)
	ctx := client.Context()

	credit := must[*cashier.CustomerBalanceTransaction](t)(billable.CreditBalance(ctx, 500, "Welcome"))
	if credit.RawAmount() != -500 || credit.Amount() != "-$5.00" {
		t.Fatalf("the credit is %d (%s)", credit.RawAmount(), credit.Amount())
	}
	must[*cashier.CustomerBalanceTransaction](t)(billable.DebitBalance(ctx, 200, ""))

	if balance := must[string](t)(billable.Balance(ctx)); balance != "-$3.00" {
		t.Fatalf("the balance is %s", balance)
	}
	transactions := must[[]*cashier.CustomerBalanceTransaction](t)(billable.BalanceTransactions(ctx, 0, nil))
	if len(transactions) != 2 || transactions[0].RawEndingBalance() != -300 {
		t.Fatalf("got %d transactions", len(transactions))
	}
	latest := transactions[0]
	if latest.EndingBalance() != "-$3.00" || latest.Type() != "adjustment" || latest.AsStripeCustomerBalanceTransaction().ID == "" {
		t.Fatalf("the latest transaction is %s, %s", latest.EndingBalance(), latest.Type())
	}
	if encoded := string(must[[]byte](t)(json.Marshal(latest))); !strings.Contains(encoded, `"ending_balance":-300`) {
		t.Fatalf("the transaction encodes as %s", encoded)
	}
}

func TestTaxIDs(t *testing.T) {
	client, _ := newApp(t)
	user := customer(t, client)
	billable := cashier.For(user)
	ctx := client.Context()

	created := must[*stripe.TaxID](t)(billable.CreateTaxID(ctx, "eu_vat", "BE0123456789"))
	ids := must[[]*stripe.TaxID](t)(billable.TaxIDs(ctx))
	if len(ids) != 1 || ids[0].Value != "BE0123456789" {
		t.Fatalf("got tax IDs %v", ids)
	}
	if found := must[*stripe.TaxID](t)(billable.FindTaxID(ctx, created.ID)); found == nil || found.ID != created.ID {
		t.Fatalf("found %v", found)
	}
	check(t, billable.DeleteTaxID(ctx, created.ID))
	if found := must[*stripe.TaxID](t)(billable.FindTaxID(ctx, created.ID)); found != nil {
		t.Fatal("the deleted tax ID was found")
	}
	check(t, billable.DeleteTaxID(ctx, "txi_missing"))
}

func TestTaxExemption(t *testing.T) {
	client, fake := newApp(t)
	user := customer(t, client)
	ctx := client.Context()

	if exempt := must[bool](t)(cashier.For(user).IsNotTaxExempt(ctx)); !exempt {
		t.Fatal("a new customer is tax exempt")
	}
	fake.Update("customer", *user.StripeID, map[string]any{"tax_exempt": "reverse"})
	if reverse := must[bool](t)(cashier.For(user).ReverseChargeApplies(ctx)); !reverse {
		t.Fatal("the reverse charge doesn't apply")
	}
}

func TestTheBillingPortalReturnsHomeUnlessToldOtherwise(t *testing.T) {
	client, fake := newApp(t)
	user := customer(t, client)

	url := must[string](t)(cashier.For(user).BillingPortalURL(client.Context(), "", nil))
	if !strings.HasPrefix(url, "https://billing.stripe.com/") {
		t.Fatalf("the portal is at %s", url)
	}
	if form := fake.LastRequest(t, "POST", "/v1/billing_portal/sessions").Form; form["return_url"] != "http://localhost/home" {
		t.Fatalf("the portal returns to %v", form["return_url"])
	}

	res := cashier.For(user).RedirectToBillingPortal(client.Context(), "https://example.com/account", nil)
	if res.Status != 302 && res.Status != 303 {
		t.Fatalf("got status %d", res.Status)
	}
}

func TestPromotionCodes(t *testing.T) {
	client, fake := newApp(t)
	user := customer(t, client)
	fake.AddPromotionCode("promo_1", "LAUNCH", "coupon_launch", true)
	fake.AddPromotionCode("promo_2", "OLD", "coupon_old", false)
	ctx := client.Context()

	if code := must[*stripe.PromotionCode](t)(cashier.For(user).FindPromotionCode(ctx, "OLD")); code == nil || code.ID != "promo_2" {
		t.Fatalf("found %v", code)
	}
	if code := must[*stripe.PromotionCode](t)(cashier.For(user).FindActivePromotionCode(ctx, "OLD")); code != nil {
		t.Fatal("an inactive code was found as active")
	}
}

func TestAUserTypeWithoutCustomerStopsTheApplication(t *testing.T) {
	type Plain struct{ ID int64 }
	_, err := laravel.New(laravel.Options{
		Config:   laraveltest.Config(),
		Env:      config.NewEnv(nil),
		Packages: []laravel.Package{cashier.New[Plain]()},
	})
	if err == nil || !strings.Contains(err.Error(), "must embed cashier.Customer") {
		t.Fatalf("got %v, want an error about cashier.Customer", err)
	}
}
