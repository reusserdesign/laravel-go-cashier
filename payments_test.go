package cashier_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stripe/stripe-go/v87"

	cashier "github.com/reusserdesign/laravel-go-cashier"
	"github.com/reusserdesign/laravel-go-cashier/cashiertest"
)

func TestSetupIntentsAreForTheCustomer(t *testing.T) {
	client, fake := newApp(t)
	user := taylor(t, client)
	ctx := client.Context()

	guest := must[*stripe.SetupIntent](t)(cashier.For(user).CreateSetupIntent(ctx, nil))
	if guest.Customer != nil {
		t.Fatal("a setup intent before the user is a customer has a customer")
	}
	must[*stripe.Customer](t)(cashier.For(user).CreateAsStripeCustomer(ctx, nil))
	intent := must[*stripe.SetupIntent](t)(cashier.For(user).CreateSetupIntent(ctx, nil))
	if intent.Customer == nil || intent.Customer.ID != *user.StripeID || intent.ClientSecret == "" {
		t.Fatalf("got setup intent %+v", intent)
	}
	found := must[*stripe.SetupIntent](t)(cashier.For(user).FindSetupIntent(ctx, intent.ID, nil))
	if found.ID != intent.ID {
		t.Fatalf("found %s", found.ID)
	}
	_ = fake
}

func TestDefaultPaymentMethods(t *testing.T) {
	client, fake := newApp(t)
	user := customer(t, client)
	billable := cashier.For(user)
	ctx := client.Context()

	if method := must[*stripe.PaymentMethod](t)(billable.DefaultPaymentMethod(ctx)); method != nil {
		t.Fatal("a new customer has a default payment method")
	}
	must[*stripe.PaymentMethod](t)(billable.UpdateDefaultPaymentMethod(ctx, cashiertest.CardMastercard))

	if *user.PMType != "mastercard" || *user.PMLastFour != "4444" {
		t.Fatalf("pm_type %s, pm_last_four %s", *user.PMType, *user.PMLastFour)
	}
	client.AssertDatabaseHas("users", map[string]any{"id": user.ID, "pm_type": "mastercard", "pm_last_four": "4444"})
	method := must[*stripe.PaymentMethod](t)(billable.DefaultPaymentMethod(ctx))
	if method == nil || method.ID != cashiertest.CardMastercard {
		t.Fatalf("the default is %v", method)
	}

	// Making it the default again changes nothing in Stripe.
	updates := len(fake.Requests("POST", "/v1/customers/"+*user.StripeID))
	must[*stripe.PaymentMethod](t)(billable.UpdateDefaultPaymentMethod(ctx, cashiertest.CardMastercard))
	if len(fake.Requests("POST", "/v1/customers/"+*user.StripeID)) != updates {
		t.Fatal("the customer was updated again")
	}

	// Changes made in Stripe come back with UpdateDefaultPaymentMethodFromStripe.
	fake.Update("customer", *user.StripeID, map[string]any{"invoice_settings": map[string]any{"default_payment_method": nil}})
	check(t, billable.UpdateDefaultPaymentMethodFromStripe(ctx))
	if user.PMType != nil || billable.HasDefaultPaymentMethod() {
		t.Fatal("the default wasn't cleared")
	}
}

func TestAddingListingAndDeletingPaymentMethods(t *testing.T) {
	client, _ := newApp(t)
	user := customer(t, client)
	billable := cashier.For(user)
	ctx := client.Context()

	must[*stripe.PaymentMethod](t)(billable.AddPaymentMethod(ctx, cashiertest.CardVisa))
	must[*stripe.PaymentMethod](t)(billable.UpdateDefaultPaymentMethod(ctx, cashiertest.CardMastercard))

	methods := must[[]*stripe.PaymentMethod](t)(billable.PaymentMethods(ctx, "card", nil))
	if len(methods) != 2 {
		t.Fatalf("got %d payment methods", len(methods))
	}
	if has := must[bool](t)(billable.HasPaymentMethod(ctx, "")); !has {
		t.Fatal("the customer has no payment method")
	}
	if found := must[*stripe.PaymentMethod](t)(billable.FindPaymentMethod(ctx, cashiertest.CardVisa)); found == nil {
		t.Fatal("the payment method wasn't found")
	}
	if found := must[*stripe.PaymentMethod](t)(billable.FindPaymentMethod(ctx, "pm_missing")); found != nil {
		t.Fatal("a missing payment method was found")
	}

	check(t, billable.DeletePaymentMethod(ctx, cashiertest.CardMastercard))
	if user.PMType != nil {
		t.Fatal("deleting the default didn't clear it")
	}
	check(t, billable.DeletePaymentMethods(ctx, ""))
	if has := must[bool](t)(billable.HasPaymentMethod(ctx, "")); has {
		t.Fatal("payment methods are left")
	}
}

func TestAnotherCustomersPaymentMethodIsRefused(t *testing.T) {
	client, _ := newApp(t)
	first := customer(t, client)
	second := createUser(t, client, "abigail@laravel.com")
	ctx := client.Context()
	must[*stripe.Customer](t)(cashier.For(second).CreateAsStripeCustomer(ctx, nil))
	must[*stripe.PaymentMethod](t)(cashier.For(first).AddPaymentMethod(ctx, cashiertest.CardVisa))

	_, err := cashier.For(second).FindPaymentMethod(ctx, cashiertest.CardVisa)
	var invalid *cashier.InvalidPaymentMethodError
	if !errors.As(err, &invalid) {
		t.Fatalf("got %v, want an InvalidPaymentMethodError", err)
	}
	// Deleting it as the other customer leaves it alone.
	check(t, cashier.For(second).DeletePaymentMethod(ctx, cashiertest.CardVisa))
	if methods := must[[]*stripe.PaymentMethod](t)(cashier.For(first).PaymentMethods(ctx, "", nil)); len(methods) != 1 {
		t.Fatal("the other customer deleted the payment method")
	}
}

func TestCharges(t *testing.T) {
	client, fake := newApp(t)
	user := customer(t, client)
	billable := cashier.For(user)
	ctx := client.Context()

	payment := must[*cashier.Payment](t)(billable.Charge(ctx, 1500, cashiertest.CardVisa, nil))
	if !payment.IsSucceeded() || payment.RawAmount() != 1500 || payment.Amount(ctx) != "$15.00" {
		t.Fatalf("the payment is %s for %s", payment.Status(), payment.Amount(ctx))
	}
	form := fake.LastRequest(t, "POST", "/v1/payment_intents").Form
	if form["customer"] != *user.StripeID || form["currency"] != "usd" || form["confirm"] != "true" || form["confirmation_method"] != "automatic" {
		t.Fatalf("the charge sent %v", form)
	}

	_, err := billable.Charge(ctx, 1500, cashiertest.CardThreeDSecure, nil)
	var incomplete *cashier.IncompletePaymentError
	if !errors.As(err, &incomplete) || !strings.Contains(err.Error(), "additional action") {
		t.Fatalf("got %v, want an IncompletePaymentError", err)
	}

	_, err = billable.Charge(ctx, 1500, cashiertest.CardDeclined, nil)
	var stripeErr *stripe.Error
	if !errors.As(err, &stripeErr) || stripeErr.Type != stripe.ErrorTypeCard {
		t.Fatalf("got %v, want a card error", err)
	}

	refund := must[*stripe.Refund](t)(billable.Refund(ctx, payment.ID(), nil))
	if refund.Amount != 1500 || refund.PaymentIntent.ID != payment.ID() {
		t.Fatalf("got refund %+v", refund)
	}
	if found := must[*cashier.Payment](t)(billable.FindPayment(ctx, payment.ID())); found == nil || found.ID() != payment.ID() {
		t.Fatal("the payment wasn't found")
	}
	if found := must[*cashier.Payment](t)(billable.FindPayment(ctx, "pi_missing")); found != nil {
		t.Fatal("a missing payment was found")
	}
	owner := must[any](t)(payment.Customer(ctx))
	if got, ok := owner.(*User); !ok || got.ID != user.ID {
		t.Fatalf("the payment's customer is %v", owner)
	}
}

func TestPayAndPayWith(t *testing.T) {
	client, fake := newApp(t)
	user := taylor(t, client)
	billable := cashier.For(user)
	ctx := client.Context()

	payment := must[*cashier.Payment](t)(billable.Pay(ctx, 2500, nil))
	if !payment.RequiresPaymentMethod() || payment.ClientSecret() == "" {
		t.Fatalf("the payment is %s", payment.Status())
	}
	if form := fake.LastRequest(t, "POST", "/v1/payment_intents").Form; form["automatic_payment_methods"].(map[string]any)["enabled"] != "true" {
		t.Fatalf("pay sent %v", form)
	}

	must[*cashier.Payment](t)(billable.PayWith(ctx, 2500, []string{"card", "bancontact"}, nil))
	types, _ := fake.LastRequest(t, "POST", "/v1/payment_intents").Form["payment_method_types"].([]any)
	if len(types) != 2 || types[1] != "bancontact" {
		t.Fatalf("pay with sent payment method types %v", types)
	}
}

func TestPaymentsCanBeCapturedAndCanceled(t *testing.T) {
	client, _ := newApp(t)
	user := customer(t, client)
	ctx := client.Context()

	payment := must[*cashier.Payment](t)(cashier.For(user).Charge(ctx, 1000, cashiertest.CardVisa, &stripe.PaymentIntentCreateParams{CaptureMethod: stripe.String("manual")}))
	if !payment.RequiresCapture() {
		t.Fatalf("the payment is %s", payment.Status())
	}
	check(t, payment.Capture(ctx, nil))
	if !payment.IsSucceeded() {
		t.Fatalf("after capture the payment is %s", payment.Status())
	}

	pending := must[*cashier.Payment](t)(cashier.For(user).Pay(ctx, 1000, nil))
	check(t, pending.Cancel(ctx, nil))
	if !pending.IsCanceled() {
		t.Fatalf("after cancel the payment is %s", pending.Status())
	}
	check(t, pending.Refresh(ctx))
}

func TestCheckout(t *testing.T) {
	client, fake := newApp(t)
	user := taylor(t, client)
	ctx := client.Context()

	checkout := must[*cashier.Checkout](t)(cashier.For(user).Checkout(ctx, []cashier.CheckoutItem{{Price: monthly, Quantity: 2}, {Price: seats}}, nil, nil))

	if !strings.HasPrefix(checkout.URL(), "https://checkout.stripe.com/") {
		t.Fatalf("the session is at %s", checkout.URL())
	}
	form := fake.LastRequest(t, "POST", "/v1/checkout/sessions").Form
	if form["mode"] != "payment" || form["customer"] != *user.StripeID {
		t.Fatalf("the session was created with %v", form)
	}
	if form["success_url"] != "http://localhost/home?checkout=success" || form["cancel_url"] != "http://localhost/home?checkout=cancelled" {
		t.Fatalf("the session returns to %v and %v", form["success_url"], form["cancel_url"])
	}
	lines, _ := form["line_items"].([]any)
	if len(lines) != 2 || lines[0].(map[string]any)["quantity"] != "2" || lines[1].(map[string]any)["quantity"] != "1" {
		t.Fatalf("the session's lines are %v", lines)
	}
	res := checkout.Redirect()
	if res.Status != 303 {
		t.Fatalf("the redirect's status is %d", res.Status)
	}
}

func TestCheckoutCharge(t *testing.T) {
	client, fake := newApp(t)
	user := taylor(t, client)

	must[*cashier.Checkout](t)(cashier.For(user).CheckoutCharge(client.Context(), 1200, "T-shirt", 2, nil, nil))

	line := fake.LastRequest(t, "POST", "/v1/checkout/sessions").Form["line_items"].([]any)[0].(map[string]any)
	data := line["price_data"].(map[string]any)
	if data["unit_amount_decimal"] != "1200" || data["product_data"].(map[string]any)["name"] != "T-shirt" || line["quantity"] != "2" {
		t.Fatalf("the line is %v", line)
	}
}

func TestSubscriptionCheckoutMarksTheSessionAndLengthensShortTrials(t *testing.T) {
	client, fake := newApp(t)
	user := taylor(t, client)
	ctx := client.Context()

	must[*cashier.Checkout](t)(cashier.For(user).NewSubscription("premium", monthly).TrialDays(ctx, 1).AllowPromotionCodes().Checkout(ctx, nil, nil))

	form := fake.LastRequest(t, "POST", "/v1/checkout/sessions").Form
	data := form["subscription_data"].(map[string]any)
	meta := data["metadata"].(map[string]any)
	if form["mode"] != "subscription" || meta["type"] != "premium" || meta["name"] != "premium" || meta["is_on_session_checkout"] != "true" {
		t.Fatalf("the session was created with %v", form)
	}
	if minimum := client.Now().Add(48 * time.Hour).Unix(); toInt(data["trial_end"]) < minimum {
		t.Fatalf("the trial ends at %v, before %d", data["trial_end"], minimum)
	}
	if form["allow_promotion_codes"] != "true" {
		t.Fatal("promotion codes aren't allowed")
	}
}

func TestEmbeddedCheckoutReturnsHome(t *testing.T) {
	client, fake := newApp(t)

	session := &stripe.CheckoutSessionCreateParams{UIMode: stripe.String("embedded")}
	must[*cashier.Checkout](t)(cashier.GuestCheckout().Create(client.Context(), []cashier.CheckoutItem{{Price: monthly}}, session, nil))

	form := fake.LastRequest(t, "POST", "/v1/checkout/sessions").Form
	if form["ui_mode"] != "embedded_page" || form["return_url"] != "http://localhost/home" || form["success_url"] != nil || form["customer"] != nil {
		t.Fatalf("the session was created with %v", form)
	}
}

func TestCheckoutWithTaxes(t *testing.T) {
	client, fake := newApp(t, func(cfg *cashier.Config) { cfg.CalculateTaxes = true })
	user := taylor(t, client)

	must[*cashier.Checkout](t)(cashier.For(user).Checkout(client.Context(), []cashier.CheckoutItem{{Price: monthly}}, nil, nil))

	form := fake.LastRequest(t, "POST", "/v1/checkout/sessions").Form
	if form["automatic_tax"].(map[string]any)["enabled"] != "true" || form["tax_id_collection"].(map[string]any)["enabled"] != "true" {
		t.Fatalf("the session was created with %v", form)
	}
	if form["billing_address_collection"] != "required" || form["customer_update"].(map[string]any)["name"] != "auto" {
		t.Fatalf("tax ID collection doesn't collect the name and address: %v", form)
	}
}
