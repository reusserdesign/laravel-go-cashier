package cashiertest_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stripe/stripe-go/v87"

	"github.com/reusserdesign/laravel-go-cashier/cashiertest"
)

// These tests drive the fake with Stripe's own Go client, so they check that
// what the fake answers decodes and behaves as Stripe's API does.

func newStripe(t *testing.T) (*cashiertest.Fake, *stripe.Client) {
	t.Helper()
	fake := cashiertest.New(t)
	fake.AddPrice(cashiertest.Price{ID: "price_monthly", Product: "prod_app", UnitAmount: 1000})
	fake.AddPrice(cashiertest.Price{ID: "price_yearly", Product: "prod_app", UnitAmount: 10000, Interval: "year", Currency: "eur"})
	fake.AddPrice(cashiertest.Price{ID: "price_metered", Product: "prod_api", UnitAmount: 1, Meter: "mtr_calls"})
	fake.AddMeter("mtr_calls", "api_calls")

	return fake, clientFor(fake, cashiertest.Secret)
}

func clientFor(fake *cashiertest.Fake, secret string) *stripe.Client {
	backends := stripe.NewBackendsWithConfig(&stripe.BackendConfig{
		URL:               stripe.String(fake.URL()),
		MaxNetworkRetries: stripe.Int64(0),
		LeveledLogger:     &stripe.LeveledLogger{Level: stripe.LevelNull},
	})

	return stripe.NewClient(secret, stripe.WithBackends(backends))
}

func must[T any](t *testing.T) func(value T, err error) T {
	return func(value T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}

		return value
	}
}

// stripeError returns err's Stripe error, failing the test when it isn't one
// with status.
func stripeError(t *testing.T, err error, status int) *stripe.Error {
	t.Helper()
	var stripeErr *stripe.Error
	if !errors.As(err, &stripeErr) || stripeErr.HTTPStatusCode != status {
		t.Fatalf("got %v, want a Stripe error with status %d", err, status)
	}

	return stripeErr
}

func newCustomer(t *testing.T, client *stripe.Client, paymentMethod string) *stripe.Customer {
	t.Helper()
	ctx := context.Background()
	customer := must[*stripe.Customer](t)(client.V1Customers.Create(ctx, &stripe.CustomerCreateParams{Email: stripe.String("taylor@laravel.com")}))
	if paymentMethod != "" {
		must[*stripe.PaymentMethod](t)(client.V1PaymentMethods.Attach(ctx, paymentMethod, &stripe.PaymentMethodAttachParams{Customer: stripe.String(customer.ID)}))
		must[*stripe.Customer](t)(client.V1Customers.Update(ctx, customer.ID, &stripe.CustomerUpdateParams{
			InvoiceSettings: &stripe.CustomerUpdateInvoiceSettingsParams{DefaultPaymentMethod: stripe.String(paymentMethod)},
		}))
	}

	return customer
}

func TestTheFakeNeedsTheSecretKey(t *testing.T) {
	fake, _ := newStripe(t)

	_, err := clientFor(fake, "sk_test_wrong").V1Customers.Create(context.Background(), &stripe.CustomerCreateParams{})

	stripeError(t, err, http.StatusUnauthorized)
}

func TestTheFakeRefusesWhatItDoesntFake(t *testing.T) {
	_, client := newStripe(t)

	_, err := client.V1Products.Create(context.Background(), &stripe.ProductCreateParams{Name: stripe.String("App")})

	if stripeErr := stripeError(t, err, http.StatusNotFound); stripeErr.Type != stripe.ErrorTypeInvalidRequest {
		t.Fatalf("got a %s", stripeErr.Type)
	}
}

func TestForcedFailuresAnswerOnce(t *testing.T) {
	fake, client := newStripe(t)
	ctx := context.Background()
	fake.Fail("POST", "/v1/customers", http.StatusTooManyRequests, "rate_limit_error", "Slow down")

	_, err := client.V1Customers.Create(ctx, &stripe.CustomerCreateParams{})

	if stripeErr := stripeError(t, err, http.StatusTooManyRequests); stripeErr.Msg != "Slow down" {
		t.Fatalf("got %q", stripeErr.Msg)
	}
	must[*stripe.Customer](t)(client.V1Customers.Create(ctx, &stripe.CustomerCreateParams{}))
	if len(fake.Requests("POST", "/v1/customers")) != 2 {
		t.Fatal("the fake didn't record both requests")
	}
}

func TestCustomers(t *testing.T) {
	fake, client := newStripe(t)
	ctx := context.Background()
	customer := must[*stripe.Customer](t)(client.V1Customers.Create(ctx, &stripe.CustomerCreateParams{
		Name: stripe.String("Taylor"), Email: stripe.String("taylor@laravel.com"), Phone: stripe.String("555-0100"),
		PreferredLocales: []*string{stripe.String("en")}, TaxExempt: stripe.String("reverse"),
		Params:          stripe.Params{Metadata: map[string]string{"plan": "pro", "team": "core"}},
		InvoiceSettings: &stripe.CustomerCreateInvoiceSettingsParams{DefaultPaymentMethod: stripe.String(cashiertest.CardVisa)},
	}))

	if customer.Name != "Taylor" || customer.TaxExempt != stripe.CustomerTaxExemptReverse || customer.PreferredLocales[0] != "en" {
		t.Fatalf("created %+v", customer)
	}
	if fake.LastRequest(t, "POST", "/v1/customers").Form["email"] != "taylor@laravel.com" {
		t.Fatal("the request's form wasn't recorded")
	}

	// Retrieving expands the default payment method.
	found := must[*stripe.Customer](t)(client.V1Customers.Retrieve(ctx, customer.ID, nil))
	if found.InvoiceSettings.DefaultPaymentMethod == nil || found.InvoiceSettings.DefaultPaymentMethod.Card.Last4 != "4242" {
		t.Fatalf("the default payment method is %+v", found.InvoiceSettings.DefaultPaymentMethod)
	}

	// An empty metadata value deletes the key.
	updated := must[*stripe.Customer](t)(client.V1Customers.Update(ctx, customer.ID, &stripe.CustomerUpdateParams{
		Name: stripe.String("Taylor Otwell"), Description: stripe.String("Founder"),
		Address:          &stripe.AddressParams{Line1: stripe.String("1 Main St"), Country: stripe.String("US")},
		PreferredLocales: []*string{stripe.String("fr")},
		Params:           stripe.Params{Metadata: map[string]string{"team": ""}},
		InvoiceSettings:  &stripe.CustomerUpdateInvoiceSettingsParams{DefaultPaymentMethod: stripe.String("")},
	}))
	if updated.Name != "Taylor Otwell" || updated.Address.Line1 != "1 Main St" || updated.PreferredLocales[0] != "fr" {
		t.Fatalf("updated %+v", updated)
	}
	if updated.Metadata["plan"] != "pro" || updated.Metadata["team"] != "" || len(updated.Metadata) != 1 {
		t.Fatalf("the metadata is %v", updated.Metadata)
	}
	if updated.InvoiceSettings.DefaultPaymentMethod != nil {
		t.Fatal("the default payment method wasn't cleared")
	}
	if object := fake.Object("customer", customer.ID); object["description"] != "Founder" {
		t.Fatalf("the stored customer is %v", object)
	}

	_, err := client.V1Customers.Retrieve(ctx, "cus_missing", nil)
	if stripeErr := stripeError(t, err, http.StatusNotFound); stripeErr.Code != stripe.ErrorCodeResourceMissing {
		t.Fatalf("got code %s", stripeErr.Code)
	}
	_, err = client.V1Customers.Update(ctx, "cus_missing", &stripe.CustomerUpdateParams{})
	stripeError(t, err, http.StatusNotFound)
}

func TestCustomerBalances(t *testing.T) {
	_, client := newStripe(t)
	ctx := context.Background()
	customer := newCustomer(t, client, "")

	must[*stripe.CustomerBalanceTransaction](t)(client.V1CustomerBalanceTransactions.Create(ctx, &stripe.CustomerBalanceTransactionCreateParams{
		Customer: stripe.String(customer.ID), Amount: stripe.Int64(-500), Currency: stripe.String("usd"), Description: stripe.String("Credit"),
	}))
	second := must[*stripe.CustomerBalanceTransaction](t)(client.V1CustomerBalanceTransactions.Create(ctx, &stripe.CustomerBalanceTransactionCreateParams{
		Customer: stripe.String(customer.ID), Amount: stripe.Int64(200), Currency: stripe.String("usd"),
	}))

	if second.EndingBalance != -300 || second.Type != stripe.CustomerBalanceTransactionTypeAdjustment {
		t.Fatalf("the second transaction is %+v", second)
	}
	if balance := must[*stripe.Customer](t)(client.V1Customers.Retrieve(ctx, customer.ID, nil)).Balance; balance != -300 {
		t.Fatalf("the balance is %d", balance)
	}
	list := client.V1CustomerBalanceTransactions.List(ctx, &stripe.CustomerBalanceTransactionListParams{Customer: stripe.String(customer.ID), ListParams: stripe.ListParams{Single: true}})
	if data := list.Data(); list.Err() != nil || len(data) != 2 || data[0].ID != second.ID {
		t.Fatalf("listed %v, %v: want newest first", data, list.Err())
	}

	_, err := client.V1CustomerBalanceTransactions.Create(ctx, &stripe.CustomerBalanceTransactionCreateParams{Customer: stripe.String("cus_missing"), Amount: stripe.Int64(1), Currency: stripe.String("usd")})
	stripeError(t, err, http.StatusNotFound)
}

func TestTaxIDs(t *testing.T) {
	_, client := newStripe(t)
	ctx := context.Background()
	customer := newCustomer(t, client, "")
	other := newCustomer(t, client, "")

	taxID := must[*stripe.TaxID](t)(client.V1TaxIDs.Create(ctx, &stripe.TaxIDCreateParams{
		Customer: stripe.String(customer.ID), Type: stripe.String("eu_vat"), Value: stripe.String("NL123456789B01"),
	}))
	if taxID.Value != "NL123456789B01" || taxID.Type != "eu_vat" {
		t.Fatalf("created %+v", taxID)
	}

	found := must[*stripe.TaxID](t)(client.V1TaxIDs.Retrieve(ctx, taxID.ID, &stripe.TaxIDRetrieveParams{Customer: stripe.String(customer.ID)}))
	if found.ID != taxID.ID {
		t.Fatalf("found %s", found.ID)
	}
	list := client.V1TaxIDs.List(ctx, &stripe.TaxIDListParams{Customer: stripe.String(customer.ID), ListParams: stripe.ListParams{Single: true}})
	if len(list.Data()) != 1 {
		t.Fatalf("listed %d tax IDs", len(list.Data()))
	}
	// Another customer can't see it.
	_, err := client.V1TaxIDs.Retrieve(ctx, taxID.ID, &stripe.TaxIDRetrieveParams{Customer: stripe.String(other.ID)})
	stripeError(t, err, http.StatusNotFound)

	deleted := must[*stripe.TaxID](t)(client.V1TaxIDs.Delete(ctx, taxID.ID, &stripe.TaxIDDeleteParams{Customer: stripe.String(customer.ID)}))
	if !deleted.Deleted {
		t.Fatal("the tax ID wasn't deleted")
	}
	_, err = client.V1TaxIDs.Retrieve(ctx, taxID.ID, &stripe.TaxIDRetrieveParams{Customer: stripe.String(customer.ID)})
	stripeError(t, err, http.StatusNotFound)
	_, err = client.V1TaxIDs.Retrieve(ctx, taxID.ID, &stripe.TaxIDRetrieveParams{Customer: stripe.String("cus_missing")})
	stripeError(t, err, http.StatusNotFound)
}

func TestPaymentMethods(t *testing.T) {
	fake, client := newStripe(t)
	ctx := context.Background()
	fake.AddPaymentMethod("pm_amex", "amex", "0005")
	customer := newCustomer(t, client, cashiertest.CardVisa)
	must[*stripe.PaymentMethod](t)(client.V1PaymentMethods.Attach(ctx, "pm_amex", &stripe.PaymentMethodAttachParams{Customer: stripe.String(customer.ID)}))

	list := client.V1PaymentMethods.List(ctx, &stripe.PaymentMethodListParams{Customer: stripe.String(customer.ID), Type: stripe.String("card"), ListParams: stripe.ListParams{Single: true}})
	if len(list.Data()) != 2 {
		t.Fatalf("listed %d payment methods", len(list.Data()))
	}
	amex := must[*stripe.PaymentMethod](t)(client.V1PaymentMethods.Retrieve(ctx, "pm_amex", nil))
	if amex.Card.Brand != "amex" || amex.Customer.ID != customer.ID {
		t.Fatalf("retrieved %+v", amex)
	}

	_, err := client.V1PaymentMethods.Attach(ctx, cashiertest.CardDeclined, &stripe.PaymentMethodAttachParams{Customer: stripe.String(customer.ID)})
	if stripeErr := stripeError(t, err, http.StatusPaymentRequired); stripeErr.Code != stripe.ErrorCodeCardDeclined {
		t.Fatalf("got code %s", stripeErr.Code)
	}
	_, err = client.V1PaymentMethods.Attach(ctx, "pm_missing", &stripe.PaymentMethodAttachParams{Customer: stripe.String(customer.ID)})
	stripeError(t, err, http.StatusNotFound)
	_, err = client.V1PaymentMethods.Attach(ctx, cashiertest.CardMastercard, &stripe.PaymentMethodAttachParams{Customer: stripe.String("cus_missing")})
	stripeError(t, err, http.StatusNotFound)

	// Detaching the default payment method clears it.
	detached := must[*stripe.PaymentMethod](t)(client.V1PaymentMethods.Detach(ctx, cashiertest.CardVisa, nil))
	if detached.Customer != nil {
		t.Fatal("the payment method is still attached")
	}
	if must[*stripe.Customer](t)(client.V1Customers.Retrieve(ctx, customer.ID, nil)).InvoiceSettings.DefaultPaymentMethod != nil {
		t.Fatal("the detached payment method is still the default")
	}
	_, err = client.V1PaymentMethods.Detach(ctx, "pm_missing", nil)
	stripeError(t, err, http.StatusNotFound)
}

func TestSetupIntents(t *testing.T) {
	_, client := newStripe(t)
	ctx := context.Background()
	customer := newCustomer(t, client, "")

	intent := must[*stripe.SetupIntent](t)(client.V1SetupIntents.Create(ctx, &stripe.SetupIntentCreateParams{
		Customer: stripe.String(customer.ID), Usage: stripe.String("off_session"),
	}))

	if intent.ClientSecret == "" || intent.Usage != stripe.SetupIntentUsageOffSession || intent.Status != stripe.SetupIntentStatusRequiresPaymentMethod {
		t.Fatalf("created %+v", intent)
	}
	if found := must[*stripe.SetupIntent](t)(client.V1SetupIntents.Retrieve(ctx, intent.ID, nil)); found.Customer.ID != customer.ID {
		t.Fatalf("the intent is for %v", found.Customer)
	}
}

func TestPaymentIntentsFollowStripesTestCards(t *testing.T) {
	_, client := newStripe(t)
	ctx := context.Background()
	customer := newCustomer(t, client, "")
	pay := func(paymentMethod string, manual bool) (*stripe.PaymentIntent, error) {
		params := &stripe.PaymentIntentCreateParams{
			Amount: stripe.Int64(1500), Currency: stripe.String("usd"), Customer: stripe.String(customer.ID),
			PaymentMethod: stripe.String(paymentMethod), Confirm: stripe.Bool(true), Description: stripe.String("Order"),
		}
		if manual {
			params.CaptureMethod = stripe.String("manual")
		}

		return client.V1PaymentIntents.Create(ctx, params)
	}

	paid := must[*stripe.PaymentIntent](t)(pay(cashiertest.CardVisa, false))
	if paid.Status != stripe.PaymentIntentStatusSucceeded || paid.Description != "Order" || paid.Amount != 1500 {
		t.Fatalf("the Visa payment is %+v", paid)
	}
	threeDS := must[*stripe.PaymentIntent](t)(pay(cashiertest.CardThreeDSecure, false))
	if threeDS.Status != stripe.PaymentIntentStatusRequiresAction {
		t.Fatalf("the 3D Secure payment is %s", threeDS.Status)
	}
	_, err := pay(cashiertest.CardDeclined, false)
	if stripeErr := stripeError(t, err, http.StatusPaymentRequired); stripeErr.Type != stripe.ErrorTypeCard {
		t.Fatalf("got a %s", stripeErr.Type)
	}

	held := must[*stripe.PaymentIntent](t)(pay(cashiertest.CardMastercard, true))
	if held.Status != stripe.PaymentIntentStatusRequiresCapture {
		t.Fatalf("the manual payment is %s", held.Status)
	}
	if captured := must[*stripe.PaymentIntent](t)(client.V1PaymentIntents.Capture(ctx, held.ID, nil)); captured.Status != stripe.PaymentIntentStatusSucceeded {
		t.Fatalf("the captured payment is %s", captured.Status)
	}

	_, err = client.V1PaymentIntents.Create(ctx, &stripe.PaymentIntentCreateParams{Currency: stripe.String("usd")})
	stripeError(t, err, http.StatusBadRequest)
	_, err = client.V1PaymentIntents.Create(ctx, &stripe.PaymentIntentCreateParams{Amount: stripe.Int64(1), Customer: stripe.String("cus_missing")})
	stripeError(t, err, http.StatusNotFound)
}

func TestConfirmingAndCancelingPaymentIntents(t *testing.T) {
	_, client := newStripe(t)
	ctx := context.Background()
	create := func(paymentMethod string) *stripe.PaymentIntent {
		params := &stripe.PaymentIntentCreateParams{Amount: stripe.Int64(700), Currency: stripe.String("usd")}
		if paymentMethod != "" {
			params.PaymentMethod = stripe.String(paymentMethod)
		}

		return must[*stripe.PaymentIntent](t)(client.V1PaymentIntents.Create(ctx, params))
	}

	pending := create("")
	if pending.Status != stripe.PaymentIntentStatusRequiresPaymentMethod {
		t.Fatalf("a payment without a payment method is %s", pending.Status)
	}
	_, err := client.V1PaymentIntents.Confirm(ctx, pending.ID, &stripe.PaymentIntentConfirmParams{PaymentMethod: stripe.String(cashiertest.CardDeclined)})
	stripeError(t, err, http.StatusPaymentRequired)
	confirmed := must[*stripe.PaymentIntent](t)(client.V1PaymentIntents.Confirm(ctx, pending.ID, &stripe.PaymentIntentConfirmParams{PaymentMethod: stripe.String(cashiertest.CardVisa)}))
	if confirmed.Status != stripe.PaymentIntentStatusSucceeded {
		t.Fatalf("the confirmed payment is %s", confirmed.Status)
	}

	// Confirming without a payment method uses the intent's own.
	ready := create(cashiertest.CardVisa)
	if ready.Status != stripe.PaymentIntentStatusRequiresConfirmation {
		t.Fatalf("a payment with a payment method is %s", ready.Status)
	}
	if again := must[*stripe.PaymentIntent](t)(client.V1PaymentIntents.Confirm(ctx, ready.ID, nil)); again.Status != stripe.PaymentIntentStatusSucceeded {
		t.Fatalf("the confirmed payment is %s", again.Status)
	}

	canceled := must[*stripe.PaymentIntent](t)(client.V1PaymentIntents.Cancel(ctx, create("").ID, nil))
	if canceled.Status != stripe.PaymentIntentStatusCanceled {
		t.Fatalf("the canceled payment is %s", canceled.Status)
	}
	if found := must[*stripe.PaymentIntent](t)(client.V1PaymentIntents.Retrieve(ctx, canceled.ID, nil)); found.Status != stripe.PaymentIntentStatusCanceled {
		t.Fatalf("the stored payment is %s", found.Status)
	}
	_, err = client.V1PaymentIntents.ApplyCustomerBalance(ctx, canceled.ID, nil)
	stripeError(t, err, http.StatusBadRequest)
	_, err = client.V1PaymentIntents.Confirm(ctx, "pi_missing", nil)
	stripeError(t, err, http.StatusNotFound)
}

func TestRefunds(t *testing.T) {
	_, client := newStripe(t)
	ctx := context.Background()
	intent := must[*stripe.PaymentIntent](t)(client.V1PaymentIntents.Create(ctx, &stripe.PaymentIntentCreateParams{
		Amount: stripe.Int64(2000), Currency: stripe.String("eur"), PaymentMethod: stripe.String(cashiertest.CardVisa), Confirm: stripe.Bool(true),
	}))

	full := must[*stripe.Refund](t)(client.V1Refunds.Create(ctx, &stripe.RefundCreateParams{PaymentIntent: stripe.String(intent.ID)}))
	part := must[*stripe.Refund](t)(client.V1Refunds.Create(ctx, &stripe.RefundCreateParams{
		PaymentIntent: stripe.String(intent.ID), Amount: stripe.Int64(500), Reason: stripe.String("requested_by_customer"),
	}))

	if full.Amount != 2000 || full.Currency != "eur" || full.Status != stripe.RefundStatusSucceeded {
		t.Fatalf("the full refund is %+v", full)
	}
	if part.Amount != 500 || part.Reason != stripe.RefundReasonRequestedByCustomer {
		t.Fatalf("the partial refund is %+v", part)
	}
	_, err := client.V1Refunds.Create(ctx, &stripe.RefundCreateParams{PaymentIntent: stripe.String("pi_missing")})
	stripeError(t, err, http.StatusNotFound)
}

func TestSubscriptionsChargeTheFirstInvoice(t *testing.T) {
	fake, client := newStripe(t)
	ctx := context.Background()
	now := time.Unix(1_800_000_000, 0)
	fake.SetClock(func() time.Time { return now })
	customer := newCustomer(t, client, cashiertest.CardVisa)

	subscription := must[*stripe.Subscription](t)(client.V1Subscriptions.Create(ctx, &stripe.SubscriptionCreateParams{
		Customer: stripe.String(customer.ID),
		Items: []*stripe.SubscriptionCreateItemParams{
			{Price: stripe.String("price_monthly"), Quantity: stripe.Int64(2), TaxRates: []*string{stripe.String("txr_vat")}},
			{Price: stripe.String("price_metered")},
		},
		DefaultTaxRates: []*string{stripe.String("txr_default")},
		Params:          stripe.Params{Metadata: map[string]string{"type": "default"}},
	}))

	if subscription.Status != stripe.SubscriptionStatusActive || subscription.Metadata["type"] != "default" {
		t.Fatalf("the subscription is %+v", subscription)
	}
	items := subscription.Items.Data
	if len(items) != 2 || items[0].Quantity != 2 || items[1].Quantity != 0 || items[0].TaxRates[0].ID != "txr_vat" {
		t.Fatalf("the items are %+v", items)
	}
	if items[0].CurrentPeriodStart != now.Unix() || items[0].CurrentPeriodEnd != now.AddDate(0, 1, 0).Unix() {
		t.Fatal("the period didn't follow the fake's clock")
	}
	if subscription.DefaultTaxRates[0].ID != "txr_default" {
		t.Fatalf("the default tax rates are %v", subscription.DefaultTaxRates)
	}
	invoice := subscription.LatestInvoice
	if invoice == nil || invoice.Status != stripe.InvoiceStatusPaid || invoice.AmountPaid != 2000 || invoice.Payments == nil || len(invoice.Payments.Data) != 1 {
		t.Fatalf("the latest invoice is %+v", invoice)
	}
	if invoice.Parent.SubscriptionDetails.Subscription.ID != subscription.ID {
		t.Fatal("the invoice isn't the subscription's")
	}
	if found := must[*stripe.Subscription](t)(client.V1Subscriptions.Retrieve(ctx, subscription.ID, nil)); found.LatestInvoice.ID != invoice.ID {
		t.Fatal("retrieving didn't expand the latest invoice")
	}

	_, err := client.V1Subscriptions.Create(ctx, &stripe.SubscriptionCreateParams{Customer: stripe.String(customer.ID)})
	stripeError(t, err, http.StatusBadRequest)
	_, err = client.V1Subscriptions.Create(ctx, &stripe.SubscriptionCreateParams{Customer: stripe.String(customer.ID), Items: []*stripe.SubscriptionCreateItemParams{{Price: stripe.String("price_missing")}}})
	stripeError(t, err, http.StatusNotFound)
	_, err = client.V1Subscriptions.Create(ctx, &stripe.SubscriptionCreateParams{Customer: stripe.String("cus_missing")})
	stripeError(t, err, http.StatusNotFound)
	_, err = client.V1Subscriptions.Retrieve(ctx, "sub_missing", nil)
	stripeError(t, err, http.StatusNotFound)
}

func TestSubscriptionsThatCantBePaid(t *testing.T) {
	_, client := newStripe(t)
	ctx := context.Background()
	create := func(paymentMethod, behavior string) (*stripe.Subscription, error) {
		customer := newCustomer(t, client, "")
		params := &stripe.SubscriptionCreateParams{
			Customer: stripe.String(customer.ID), Items: []*stripe.SubscriptionCreateItemParams{{Price: stripe.String("price_monthly")}},
			DefaultPaymentMethod: stripe.String(paymentMethod),
		}
		if behavior != "" {
			params.PaymentBehavior = stripe.String(behavior)
		}

		return client.V1Subscriptions.Create(ctx, params)
	}

	incomplete := must[*stripe.Subscription](t)(create(cashiertest.CardThreeDSecure, ""))
	if incomplete.Status != stripe.SubscriptionStatusIncomplete || incomplete.LatestInvoice.Status != stripe.InvoiceStatusOpen {
		t.Fatalf("the subscription is %s with a %s invoice", incomplete.Status, incomplete.LatestInvoice.Status)
	}
	_, err := create(cashiertest.CardDeclined, "error_if_incomplete")
	stripeError(t, err, http.StatusPaymentRequired)

	// Paying the invoice's payment intent makes the subscription active.
	intentID := incomplete.LatestInvoice.Payments.Data[0].Payment.PaymentIntent.ID
	must[*stripe.PaymentIntent](t)(client.V1PaymentIntents.Confirm(ctx, intentID, &stripe.PaymentIntentConfirmParams{PaymentMethod: stripe.String(cashiertest.CardVisa)}))
	active := must[*stripe.Subscription](t)(client.V1Subscriptions.Retrieve(ctx, incomplete.ID, nil))
	if active.Status != stripe.SubscriptionStatusActive || active.LatestInvoice.Status != stripe.InvoiceStatusPaid {
		t.Fatalf("the subscription is %s with a %s invoice", active.Status, active.LatestInvoice.Status)
	}
}

func TestTrialsAndInvoicedSubscriptions(t *testing.T) {
	fake, client := newStripe(t)
	ctx := context.Background()
	customer := newCustomer(t, client, "")
	trialEnd := time.Now().AddDate(0, 0, 14).Unix()

	trialing := must[*stripe.Subscription](t)(client.V1Subscriptions.Create(ctx, &stripe.SubscriptionCreateParams{
		Customer: stripe.String(customer.ID), Items: []*stripe.SubscriptionCreateItemParams{{Price: stripe.String("price_monthly")}},
		TrialEnd: stripe.Int64(trialEnd),
	}))
	if trialing.Status != stripe.SubscriptionStatusTrialing || trialing.TrialEnd != trialEnd || trialing.LatestInvoice.Total != 0 {
		t.Fatalf("the trial subscription is %+v", trialing)
	}

	invoiced := must[*stripe.Subscription](t)(client.V1Subscriptions.Create(ctx, &stripe.SubscriptionCreateParams{
		Customer: stripe.String(customer.ID), Items: []*stripe.SubscriptionCreateItemParams{{Price: stripe.String("price_monthly")}},
		CollectionMethod: stripe.String("send_invoice"), DaysUntilDue: stripe.Int64(30),
	}))
	if invoiced.Status != stripe.SubscriptionStatusActive || invoiced.LatestInvoice.Status != stripe.InvoiceStatusOpen || invoiced.CollectionMethod != "send_invoice" {
		t.Fatalf("the invoiced subscription is %s with a %s invoice", invoiced.Status, invoiced.LatestInvoice.Status)
	}

	// Ending the trial now makes it active; a trial in the future starts one.
	ended := must[*stripe.Subscription](t)(client.V1Subscriptions.Update(ctx, trialing.ID, &stripe.SubscriptionUpdateParams{TrialEndNow: stripe.Bool(true)}))
	if ended.Status != stripe.SubscriptionStatusActive || ended.TrialEnd != 0 {
		t.Fatalf("the ended trial is %s until %d", ended.Status, ended.TrialEnd)
	}
	extended := must[*stripe.Subscription](t)(client.V1Subscriptions.Update(ctx, invoiced.ID, &stripe.SubscriptionUpdateParams{TrialEnd: stripe.Int64(trialEnd)}))
	if extended.Status != stripe.SubscriptionStatusTrialing {
		t.Fatalf("the extended subscription is %s", extended.Status)
	}
	fake.Update("subscription", invoiced.ID, map[string]any{"status": "past_due"})
	if must[*stripe.Subscription](t)(client.V1Subscriptions.Retrieve(ctx, invoiced.ID, nil)).Status != stripe.SubscriptionStatusPastDue {
		t.Fatal("Update didn't change the stored subscription")
	}
}

func TestUpdatingSubscriptions(t *testing.T) {
	fake, client := newStripe(t)
	ctx := context.Background()
	fake.AddPromotionCode("promo_1", "SAVE", "coupon_save", true)
	customer := newCustomer(t, client, cashiertest.CardVisa)
	subscription := must[*stripe.Subscription](t)(client.V1Subscriptions.Create(ctx, &stripe.SubscriptionCreateParams{
		Customer: stripe.String(customer.ID), Items: []*stripe.SubscriptionCreateItemParams{{Price: stripe.String("price_monthly")}},
		Discounts: []*stripe.SubscriptionCreateDiscountParams{{Coupon: stripe.String("coupon_launch")}},
	}))
	if subscription.Discounts[0].Source.Coupon.ID != "coupon_launch" {
		t.Fatalf("the discount is %+v", subscription.Discounts[0])
	}
	first := subscription.Items.Data[0].ID

	updated := must[*stripe.Subscription](t)(client.V1Subscriptions.Update(ctx, subscription.ID, &stripe.SubscriptionUpdateParams{
		Items: []*stripe.SubscriptionUpdateItemParams{
			{ID: stripe.String(first), Price: stripe.String("price_metered")},
			{Price: stripe.String("price_monthly"), Quantity: stripe.Int64(3)},
		},
		Params:          stripe.Params{Metadata: map[string]string{"note": "upgraded"}},
		Discounts:       []*stripe.SubscriptionUpdateDiscountParams{{PromotionCode: stripe.String("promo_1")}},
		DefaultTaxRates: []*string{stripe.String("txr_new")},
	}))
	items := updated.Items.Data
	if len(items) != 2 || items[0].Price.ID != "price_metered" || items[0].Quantity != 0 || items[1].Quantity != 3 {
		t.Fatalf("the items are %+v", items)
	}
	if updated.Metadata["note"] != "upgraded" || updated.Discounts[0].Source.Coupon.ID != "coupon_save" || updated.DefaultTaxRates[0].ID != "txr_new" {
		t.Fatalf("the subscription is %+v", updated)
	}

	// Swapping a metered price back gives the item a quantity; deleting removes it.
	swapped := must[*stripe.Subscription](t)(client.V1Subscriptions.Update(ctx, subscription.ID, &stripe.SubscriptionUpdateParams{
		Items: []*stripe.SubscriptionUpdateItemParams{
			{ID: stripe.String(first), Price: stripe.String("price_yearly"), TaxRates: []*string{stripe.String("txr_item")}},
			{ID: stripe.String(items[1].ID), Deleted: stripe.Bool(true)},
		},
	}))
	if len(swapped.Items.Data) != 1 || swapped.Items.Data[0].Quantity != 1 || swapped.Items.Data[0].TaxRates[0].ID != "txr_item" {
		t.Fatalf("the items are %+v", swapped.Items.Data)
	}

	for _, items := range [][]*stripe.SubscriptionUpdateItemParams{
		{{ID: stripe.String("si_missing"), Quantity: stripe.Int64(1)}},
		{{Price: stripe.String("price_missing")}},
		{{ID: stripe.String(first), Price: stripe.String("price_missing")}},
	} {
		_, err := client.V1Subscriptions.Update(ctx, subscription.ID, &stripe.SubscriptionUpdateParams{Items: items})
		if err == nil {
			t.Fatalf("updating with %v passed", items)
		}
	}
	_, err := client.V1Subscriptions.Update(ctx, "sub_missing", &stripe.SubscriptionUpdateParams{})
	stripeError(t, err, http.StatusNotFound)
}

func TestCancelingSubscriptions(t *testing.T) {
	_, client := newStripe(t)
	ctx := context.Background()
	customer := newCustomer(t, client, cashiertest.CardVisa)
	subscription := must[*stripe.Subscription](t)(client.V1Subscriptions.Create(ctx, &stripe.SubscriptionCreateParams{
		Customer: stripe.String(customer.ID), Items: []*stripe.SubscriptionCreateItemParams{{Price: stripe.String("price_monthly")}},
	}))
	periodEnd := subscription.Items.Data[0].CurrentPeriodEnd

	atPeriodEnd := must[*stripe.Subscription](t)(client.V1Subscriptions.Update(ctx, subscription.ID, &stripe.SubscriptionUpdateParams{CancelAtPeriodEnd: stripe.Bool(true)}))
	if !atPeriodEnd.CancelAtPeriodEnd || atPeriodEnd.CancelAt != periodEnd {
		t.Fatalf("the subscription cancels at %d", atPeriodEnd.CancelAt)
	}
	resumed := must[*stripe.Subscription](t)(client.V1Subscriptions.Update(ctx, subscription.ID, &stripe.SubscriptionUpdateParams{CancelAtPeriodEnd: stripe.Bool(false)}))
	if resumed.CancelAtPeriodEnd || resumed.CancelAt != 0 {
		t.Fatal("the subscription still cancels")
	}
	at := must[*stripe.Subscription](t)(client.V1Subscriptions.Update(ctx, subscription.ID, &stripe.SubscriptionUpdateParams{CancelAt: stripe.Int64(periodEnd - 100)}))
	if at.CancelAt != periodEnd-100 || at.CancelAtPeriodEnd {
		t.Fatalf("the subscription cancels at %d", at.CancelAt)
	}

	canceled := must[*stripe.Subscription](t)(client.V1Subscriptions.Cancel(ctx, subscription.ID, &stripe.SubscriptionCancelParams{InvoiceNow: stripe.Bool(true)}))
	if canceled.Status != stripe.SubscriptionStatusCanceled || canceled.EndedAt == 0 || canceled.LatestInvoice.ID == subscription.LatestInvoice.ID {
		t.Fatalf("the canceled subscription is %+v", canceled)
	}
	_, err := client.V1Subscriptions.Update(ctx, subscription.ID, &stripe.SubscriptionUpdateParams{CancelAtPeriodEnd: stripe.Bool(false)})
	stripeError(t, err, http.StatusBadRequest)
	_, err = client.V1Subscriptions.Cancel(ctx, "sub_missing", nil)
	stripeError(t, err, http.StatusNotFound)
}

func TestSubscriptionItems(t *testing.T) {
	_, client := newStripe(t)
	ctx := context.Background()
	customer := newCustomer(t, client, cashiertest.CardVisa)
	subscription := must[*stripe.Subscription](t)(client.V1Subscriptions.Create(ctx, &stripe.SubscriptionCreateParams{
		Customer: stripe.String(customer.ID), Items: []*stripe.SubscriptionCreateItemParams{{Price: stripe.String("price_monthly")}},
	}))

	item := must[*stripe.SubscriptionItem](t)(client.V1SubscriptionItems.Create(ctx, &stripe.SubscriptionItemCreateParams{
		Subscription: stripe.String(subscription.ID), Price: stripe.String("price_yearly"), Quantity: stripe.Int64(4),
	}))
	if item.Quantity != 4 || item.CurrentPeriodEnd != subscription.Items.Data[0].CurrentPeriodEnd {
		t.Fatalf("the new item is %+v", item)
	}
	updated := must[*stripe.SubscriptionItem](t)(client.V1SubscriptionItems.Update(ctx, item.ID, &stripe.SubscriptionItemUpdateParams{Quantity: stripe.Int64(6)}))
	if updated.Quantity != 6 {
		t.Fatalf("the updated quantity is %d", updated.Quantity)
	}
	if found := must[*stripe.SubscriptionItem](t)(client.V1SubscriptionItems.Retrieve(ctx, item.ID, nil)); found.Quantity != 6 {
		t.Fatalf("the stored quantity is %d", found.Quantity)
	}
	_, err := client.V1SubscriptionItems.Update(ctx, item.ID, &stripe.SubscriptionItemUpdateParams{Price: stripe.String("price_missing")})
	stripeError(t, err, http.StatusNotFound)

	deleted := must[*stripe.SubscriptionItem](t)(client.V1SubscriptionItems.Delete(ctx, item.ID, nil))
	if !deleted.Deleted || len(must[*stripe.Subscription](t)(client.V1Subscriptions.Retrieve(ctx, subscription.ID, nil)).Items.Data) != 1 {
		t.Fatal("the item wasn't removed from the subscription")
	}
	_, err = client.V1SubscriptionItems.Retrieve(ctx, item.ID, nil)
	stripeError(t, err, http.StatusNotFound)
	_, err = client.V1SubscriptionItems.Create(ctx, &stripe.SubscriptionItemCreateParams{Subscription: stripe.String("sub_missing"), Price: stripe.String("price_monthly")})
	stripeError(t, err, http.StatusNotFound)
	_, err = client.V1SubscriptionItems.Create(ctx, &stripe.SubscriptionItemCreateParams{Subscription: stripe.String(subscription.ID), Price: stripe.String("price_missing")})
	stripeError(t, err, http.StatusNotFound)
}

func TestInvoiceItemsAndInvoices(t *testing.T) {
	_, client := newStripe(t)
	ctx := context.Background()
	customer := newCustomer(t, client, cashiertest.CardVisa)
	tab := func(params *stripe.InvoiceItemCreateParams) *stripe.InvoiceItem {
		params.Customer = stripe.String(customer.ID)

		return must[*stripe.InvoiceItem](t)(client.V1InvoiceItems.Create(ctx, params))
	}
	unit := decimal.NewFromInt(300)

	plain := tab(&stripe.InvoiceItemCreateParams{Amount: stripe.Int64(100), Description: stripe.String("Fee")})
	priced := tab(&stripe.InvoiceItemCreateParams{Pricing: &stripe.InvoiceItemCreatePricingParams{Price: stripe.String("price_monthly")}, Quantity: stripe.Int64(2)})
	data := tab(&stripe.InvoiceItemCreateParams{PriceData: &stripe.InvoiceItemCreatePriceDataParams{UnitAmountDecimal: &unit, Currency: stripe.String("usd"), Product: stripe.String("prod_app")}})
	units := tab(&stripe.InvoiceItemCreateParams{UnitAmountDecimal: &unit, Quantity: stripe.Int64(3)})
	if plain.Amount != 100 || priced.Amount != 2000 || data.Amount != 300 || units.Amount != 900 {
		t.Fatalf("the items are %d, %d, %d and %d", plain.Amount, priced.Amount, data.Amount, units.Amount)
	}

	invoice := must[*stripe.Invoice](t)(client.V1Invoices.Create(ctx, &stripe.InvoiceCreateParams{
		Customer: stripe.String(customer.ID), PendingInvoiceItemsBehavior: stripe.String("include"), Currency: stripe.String("usd"),
		Params: stripe.Params{Metadata: map[string]string{"order": "42"}},
	}))
	if invoice.Status != stripe.InvoiceStatusDraft || invoice.Total != 3300 || invoice.Metadata["order"] != "42" || invoice.Parent != nil {
		t.Fatalf("the invoice is %+v", invoice)
	}
	// An item added to the invoice is a line of it.
	tab(&stripe.InvoiceItemCreateParams{Amount: stripe.Int64(50), Invoice: stripe.String(invoice.ID)})
	lines := client.V1Invoices.ListLines(ctx, &stripe.InvoiceListLinesParams{Invoice: stripe.String(invoice.ID), ListParams: stripe.ListParams{Single: true}})
	if len(lines.Data()) != 5 {
		t.Fatalf("the invoice has %d lines", len(lines.Data()))
	}

	paid := must[*stripe.Invoice](t)(client.V1Invoices.Pay(ctx, invoice.ID, nil))
	if paid.Status != stripe.InvoiceStatusPaid || paid.AmountPaid != 3350 || paid.AmountDue != 0 {
		t.Fatalf("the paid invoice is %+v", paid)
	}
	_, err := client.V1Invoices.Pay(ctx, invoice.ID, nil)
	stripeError(t, err, http.StatusBadRequest)

	// The pending items went on the first invoice, so the next one is empty.
	empty := must[*stripe.Invoice](t)(client.V1Invoices.Create(ctx, &stripe.InvoiceCreateParams{Customer: stripe.String(customer.ID), PendingInvoiceItemsBehavior: stripe.String("include")}))
	if empty.Total != 0 {
		t.Fatalf("the next invoice totals %d", empty.Total)
	}
	if paidEmpty := must[*stripe.Invoice](t)(client.V1Invoices.Pay(ctx, empty.ID, nil)); paidEmpty.Status != stripe.InvoiceStatusPaid {
		t.Fatalf("an empty invoice is %s after paying", paidEmpty.Status)
	}

	for _, params := range []*stripe.InvoiceItemCreateParams{
		{Customer: stripe.String("cus_missing"), Amount: stripe.Int64(1)},
		{Customer: stripe.String(customer.ID), Pricing: &stripe.InvoiceItemCreatePricingParams{Price: stripe.String("price_missing")}},
	} {
		_, err := client.V1InvoiceItems.Create(ctx, params)
		stripeError(t, err, http.StatusNotFound)
	}
	_, err = client.V1Invoices.Create(ctx, &stripe.InvoiceCreateParams{Customer: stripe.String("cus_missing")})
	stripeError(t, err, http.StatusNotFound)
	_, err = client.V1Invoices.Retrieve(ctx, "in_missing", nil)
	stripeError(t, err, http.StatusNotFound)
	lines = client.V1Invoices.ListLines(ctx, &stripe.InvoiceListLinesParams{Invoice: stripe.String("in_missing"), ListParams: stripe.ListParams{Single: true}})
	stripeError(t, lines.Err(), http.StatusNotFound)
}

func TestInvoiceActions(t *testing.T) {
	_, client := newStripe(t)
	ctx := context.Background()
	draft := func(paymentMethod string) *stripe.Invoice {
		// Stripe refuses to attach the declined card, so the customer is
		// given it as their default straight away.
		params := &stripe.CustomerCreateParams{}
		if paymentMethod != "" {
			params.InvoiceSettings = &stripe.CustomerCreateInvoiceSettingsParams{DefaultPaymentMethod: stripe.String(paymentMethod)}
		}
		customer := must[*stripe.Customer](t)(client.V1Customers.Create(ctx, params))
		must[*stripe.InvoiceItem](t)(client.V1InvoiceItems.Create(ctx, &stripe.InvoiceItemCreateParams{Customer: stripe.String(customer.ID), Amount: stripe.Int64(400)}))

		return must[*stripe.Invoice](t)(client.V1Invoices.Create(ctx, &stripe.InvoiceCreateParams{
			Customer: stripe.String(customer.ID), PendingInvoiceItemsBehavior: stripe.String("include"),
		}))
	}
	status := func(invoice *stripe.Invoice, err error) stripe.InvoiceStatus {
		t.Helper()

		return must[*stripe.Invoice](t)(invoice, err).Status
	}

	if got := status(client.V1Invoices.FinalizeInvoice(ctx, draft("").ID, nil)); got != stripe.InvoiceStatusOpen {
		t.Fatalf("a finalized invoice is %s", got)
	}
	if got := status(client.V1Invoices.SendInvoice(ctx, draft("").ID, nil)); got != stripe.InvoiceStatusOpen {
		t.Fatalf("a sent invoice is %s", got)
	}
	if got := status(client.V1Invoices.VoidInvoice(ctx, draft("").ID, nil)); got != stripe.InvoiceStatusVoid {
		t.Fatalf("a voided invoice is %s", got)
	}
	if got := status(client.V1Invoices.MarkUncollectible(ctx, draft("").ID, nil)); got != stripe.InvoiceStatusUncollectible {
		t.Fatalf("an uncollectible invoice is %s", got)
	}

	// Paying with a card that needs the customer leaves the invoice open,
	// with the payment that needs them.
	needsAction := draft(cashiertest.CardThreeDSecure)
	_, err := client.V1Invoices.Pay(ctx, needsAction.ID, nil)
	if stripeErr := stripeError(t, err, http.StatusPaymentRequired); stripeErr.Code != stripe.ErrorCodeAuthenticationRequired {
		t.Fatalf("got code %s", stripeErr.Code)
	}
	params := &stripe.InvoiceRetrieveParams{}
	params.AddExpand("payments")
	open := must[*stripe.Invoice](t)(client.V1Invoices.Retrieve(ctx, needsAction.ID, params))
	if open.Status != stripe.InvoiceStatusOpen || len(open.Payments.Data) != 1 || open.Payments.Data[0].Status != "requires_action" {
		t.Fatalf("the invoice is %s with payments %+v", open.Status, open.Payments)
	}
	_, err = client.V1Invoices.Pay(ctx, draft(cashiertest.CardDeclined).ID, nil)
	if stripeErr := stripeError(t, err, http.StatusPaymentRequired); stripeErr.Code != stripe.ErrorCodeCardDeclined {
		t.Fatalf("got code %s", stripeErr.Code)
	}

	// Only drafts are deleted, and their items wait for the next invoice.
	_, err = client.V1Invoices.Delete(ctx, open.ID, nil)
	stripeError(t, err, http.StatusBadRequest)
	deletable := draft("")
	if deleted := must[*stripe.Invoice](t)(client.V1Invoices.Delete(ctx, deletable.ID, nil)); !deleted.Deleted {
		t.Fatal("the draft wasn't deleted")
	}
	_, err = client.V1Invoices.Retrieve(ctx, deletable.ID, nil)
	stripeError(t, err, http.StatusNotFound)
	_, err = client.V1Invoices.Delete(ctx, deletable.ID, nil)
	stripeError(t, err, http.StatusNotFound)
	next := must[*stripe.Invoice](t)(client.V1Invoices.Create(ctx, &stripe.InvoiceCreateParams{
		Customer: stripe.String(deletable.Customer.ID), PendingInvoiceItemsBehavior: stripe.String("include"),
	}))
	if next.Total != 400 {
		t.Fatalf("the next invoice totals %d", next.Total)
	}

	_, err = client.V1Invoices.AttachPayment(ctx, open.ID, nil)
	stripeError(t, err, http.StatusNotFound)
	_, err = client.V1Invoices.Pay(ctx, "in_missing", nil)
	stripeError(t, err, http.StatusNotFound)
}

func TestListingInvoices(t *testing.T) {
	_, client := newStripe(t)
	ctx := context.Background()
	customer := newCustomer(t, client, cashiertest.CardVisa)
	subscription := must[*stripe.Subscription](t)(client.V1Subscriptions.Create(ctx, &stripe.SubscriptionCreateParams{
		Customer: stripe.String(customer.ID), Items: []*stripe.SubscriptionCreateItemParams{{Price: stripe.String("price_monthly")}},
	}))
	for range 2 {
		must[*stripe.Invoice](t)(client.V1Invoices.Create(ctx, &stripe.InvoiceCreateParams{Customer: stripe.String(customer.ID)}))
	}
	list := func(params *stripe.InvoiceListParams) *stripe.V1List[*stripe.Invoice] {
		params.Single = true

		return client.V1Invoices.List(ctx, params)
	}

	if all := list(&stripe.InvoiceListParams{Customer: stripe.String(customer.ID)}); len(all.Data()) != 3 {
		t.Fatalf("listed %d invoices", len(all.Data()))
	}
	limited := list(&stripe.InvoiceListParams{Customer: stripe.String(customer.ID), ListParams: stripe.ListParams{Limit: stripe.Int64(2)}})
	if len(limited.Data()) != 2 || !limited.Meta().HasMore {
		t.Fatalf("a limited list has %d invoices, more: %v", len(limited.Data()), limited.Meta().HasMore)
	}
	ofSubscription := list(&stripe.InvoiceListParams{Subscription: stripe.String(subscription.ID)}).Data()
	if len(ofSubscription) != 1 || ofSubscription[0].Parent.SubscriptionDetails.Subscription.ID != subscription.ID {
		t.Fatalf("the subscription's invoices are %v", ofSubscription)
	}
	if drafts := list(&stripe.InvoiceListParams{Status: stripe.String("draft")}); len(drafts.Data()) != 2 {
		t.Fatalf("listed %d drafts", len(drafts.Data()))
	}
}

func TestPreviewingInvoices(t *testing.T) {
	_, client := newStripe(t)
	ctx := context.Background()
	customer := newCustomer(t, client, cashiertest.CardVisa)
	subscription := must[*stripe.Subscription](t)(client.V1Subscriptions.Create(ctx, &stripe.SubscriptionCreateParams{
		Customer: stripe.String(customer.ID), Items: []*stripe.SubscriptionCreateItemParams{{Price: stripe.String("price_monthly"), Quantity: stripe.Int64(2)}},
	}))
	preview := func(params *stripe.InvoiceCreatePreviewParams) (*stripe.Invoice, error) {
		params.Customer = stripe.String(customer.ID)

		return client.V1Invoices.CreatePreview(ctx, params)
	}

	next := must[*stripe.Invoice](t)(preview(&stripe.InvoiceCreatePreviewParams{Subscription: stripe.String(subscription.ID)}))
	if next.Total != 2000 || next.Parent.SubscriptionDetails.Subscription.ID != subscription.ID {
		t.Fatalf("the preview is %+v", next)
	}
	swapped := must[*stripe.Invoice](t)(preview(&stripe.InvoiceCreatePreviewParams{
		Subscription: stripe.String(subscription.ID),
		SubscriptionDetails: &stripe.InvoiceCreatePreviewSubscriptionDetailsParams{Items: []*stripe.InvoiceCreatePreviewSubscriptionDetailsItemParams{
			{ID: stripe.String(subscription.Items.Data[0].ID), Deleted: stripe.Bool(true)},
			{Price: stripe.String("price_yearly")},
		}},
	}))
	if swapped.Total != 10000 {
		t.Fatalf("the swap's preview totals %d", swapped.Total)
	}
	items := must[*stripe.Invoice](t)(preview(&stripe.InvoiceCreatePreviewParams{
		InvoiceItems: []*stripe.InvoiceCreatePreviewInvoiceItemParams{{Amount: stripe.Int64(250)}},
	}))
	if items.Total != 250 {
		t.Fatalf("the items' preview totals %d", items.Total)
	}

	_, err := preview(&stripe.InvoiceCreatePreviewParams{})
	stripeError(t, err, http.StatusBadRequest)
	_, err = preview(&stripe.InvoiceCreatePreviewParams{Subscription: stripe.String("sub_missing")})
	stripeError(t, err, http.StatusNotFound)
	_, err = preview(&stripe.InvoiceCreatePreviewParams{SubscriptionDetails: &stripe.InvoiceCreatePreviewSubscriptionDetailsParams{
		Items: []*stripe.InvoiceCreatePreviewSubscriptionDetailsItemParams{{Price: stripe.String("price_missing")}},
	}})
	stripeError(t, err, http.StatusNotFound)
	_, err = client.V1Invoices.CreatePreview(ctx, &stripe.InvoiceCreatePreviewParams{Customer: stripe.String("cus_missing")})
	stripeError(t, err, http.StatusNotFound)
}

func TestMetersSumTheirEvents(t *testing.T) {
	fake, client := newStripe(t)
	ctx := context.Background()
	customer := newCustomer(t, client, "")
	other := newCustomer(t, client, "")
	report := func(customer string, value string, at time.Time) {
		params := &stripe.V2BillingMeterEventCreateParams{
			EventName: stripe.String("api_calls"), Payload: map[string]string{"stripe_customer_id": customer, "value": value},
		}
		if !at.IsZero() {
			params.Timestamp = stripe.Time(at)
		}
		must[*stripe.V2BillingMeterEvent](t)(client.V2BillingMeterEvents.Create(ctx, params))
	}
	now := time.Now().Truncate(time.Second)
	report(customer.ID, "5", time.Time{})
	report(customer.ID, "2.5", now.Add(-time.Hour))
	report(customer.ID, "100", now.Add(-48*time.Hour))
	report(other.ID, "7", time.Time{})

	summaries := client.V1BillingMeterEventSummaries.List(ctx, &stripe.BillingMeterEventSummaryListParams{
		ID: stripe.String("mtr_calls"), Customer: stripe.String(customer.ID),
		StartTime: stripe.Int64(now.Add(-24 * time.Hour).Unix()), EndTime: stripe.Int64(now.Add(time.Minute).Unix()),
		ListParams: stripe.ListParams{Single: true},
	})
	if data := summaries.Data(); summaries.Err() != nil || len(data) != 1 || data[0].AggregatedValue != 7.5 {
		t.Fatalf("the summaries are %v, %v", data, summaries.Err())
	}
	if len(fake.Objects("v2.billing.meter_event")) != 4 {
		t.Fatal("the fake didn't keep every event")
	}

	meters := client.V1BillingMeters.List(ctx, &stripe.BillingMeterListParams{ListParams: stripe.ListParams{Single: true}})
	if len(meters.Data()) != 1 || meters.Data()[0].EventName != "api_calls" {
		t.Fatalf("the meters are %v", meters.Data())
	}
	must[*stripe.BillingMeter](t)(client.V1BillingMeters.Retrieve(ctx, "mtr_calls", nil))
	missing := client.V1BillingMeterEventSummaries.List(ctx, &stripe.BillingMeterEventSummaryListParams{ID: stripe.String("mtr_missing"), Customer: stripe.String(customer.ID), StartTime: stripe.Int64(1), EndTime: stripe.Int64(2)})
	stripeError(t, missing.Err(), http.StatusNotFound)
}

func TestCheckoutAndPortalSessions(t *testing.T) {
	_, client := newStripe(t)
	ctx := context.Background()
	customer := newCustomer(t, client, "")

	hosted := must[*stripe.CheckoutSession](t)(client.V1CheckoutSessions.Create(ctx, &stripe.CheckoutSessionCreateParams{
		Customer: stripe.String(customer.ID), Mode: stripe.String("payment"),
		SuccessURL: stripe.String("https://example.com/ok"), CancelURL: stripe.String("https://example.com/cancel"),
	}))
	if hosted.URL == "" || hosted.ClientSecret != "" || hosted.Mode != stripe.CheckoutSessionModePayment {
		t.Fatalf("the hosted session is %+v", hosted)
	}
	embedded := must[*stripe.CheckoutSession](t)(client.V1CheckoutSessions.Create(ctx, &stripe.CheckoutSessionCreateParams{
		Mode: stripe.String("subscription"), UIMode: stripe.String("embedded"), ReturnURL: stripe.String("https://example.com/return"),
	}))
	if embedded.URL != "" || embedded.ClientSecret == "" {
		t.Fatalf("the embedded session is %+v", embedded)
	}

	portal := must[*stripe.BillingPortalSession](t)(client.V1BillingPortalSessions.Create(ctx, &stripe.BillingPortalSessionCreateParams{
		Customer: stripe.String(customer.ID), ReturnURL: stripe.String("https://example.com/billing"),
	}))
	if portal.URL == "" || portal.ReturnURL != "https://example.com/billing" {
		t.Fatalf("the portal session is %+v", portal)
	}
}

func TestPromotionCodesAndWebhookEndpoints(t *testing.T) {
	fake, client := newStripe(t)
	ctx := context.Background()
	fake.AddPromotionCode("promo_1", "SAVE", "coupon_save", true)
	fake.AddPromotionCode("promo_2", "OLD", "coupon_old", false)

	codes := client.V1PromotionCodes.List(ctx, &stripe.PromotionCodeListParams{Code: stripe.String("SAVE"), Active: stripe.Bool(true), ListParams: stripe.ListParams{Single: true}})
	if len(codes.Data()) != 1 || codes.Data()[0].ID != "promo_1" {
		t.Fatalf("found %v", codes.Data())
	}
	inactive := client.V1PromotionCodes.List(ctx, &stripe.PromotionCodeListParams{Code: stripe.String("OLD"), Active: stripe.Bool(true), ListParams: stripe.ListParams{Single: true}})
	if len(inactive.Data()) != 0 {
		t.Fatal("an inactive code was found")
	}

	endpoint := must[*stripe.WebhookEndpoint](t)(client.V1WebhookEndpoints.Create(ctx, &stripe.WebhookEndpointCreateParams{
		URL: stripe.String("https://example.com/stripe/webhook"), EnabledEvents: []*string{stripe.String("invoice.paid")}, APIVersion: stripe.String(stripe.APIVersion),
	}))
	if endpoint.Status != "enabled" || endpoint.Secret != cashiertest.WebhookSecret || endpoint.EnabledEvents[0] != "invoice.paid" {
		t.Fatalf("the endpoint is %+v", endpoint)
	}
	disabled := must[*stripe.WebhookEndpoint](t)(client.V1WebhookEndpoints.Update(ctx, endpoint.ID, &stripe.WebhookEndpointUpdateParams{Disabled: stripe.Bool(true)}))
	if disabled.Status != "disabled" {
		t.Fatalf("the endpoint is %s", disabled.Status)
	}
	_, err := client.V1WebhookEndpoints.Update(ctx, "we_missing", &stripe.WebhookEndpointUpdateParams{Disabled: stripe.Bool(false)})
	stripeError(t, err, http.StatusNotFound)
}

func TestReadingTheFakesState(t *testing.T) {
	fake, client := newStripe(t)
	first := newCustomer(t, client, "")
	second := newCustomer(t, client, "")

	objects := fake.Objects("customer")
	if len(objects) != 2 || objects[0]["id"] != first.ID || objects[1]["id"] != second.ID {
		t.Fatalf("the customers are %v", objects)
	}
	// Object returns a copy, which changing doesn't change the fake.
	objects[0]["email"] = "changed@example.com"
	if fake.Object("customer", first.ID)["email"] != "taylor@laravel.com" {
		t.Fatal("changing a copy changed the fake")
	}
	if fake.Object("customer", "cus_missing") != nil || fake.Objects("refund") != nil {
		t.Fatal("the fake made up objects")
	}
	if env := fake.Env(); env["STRIPE_API_BASE"] != fake.URL() || env["STRIPE_SECRET"] != cashiertest.Secret {
		t.Fatalf("the environment is %v", env)
	}
}
