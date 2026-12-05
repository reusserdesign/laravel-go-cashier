package cashier_test

import (
	"errors"
	"testing"

	"github.com/stripe/stripe-go/v87"

	cashier "github.com/reusserdesign/laravel-go-cashier"
	"github.com/reusserdesign/laravel-go-cashier/cashiertest"
)

func TestTabsAreInvoicedAndPaid(t *testing.T) {
	client, fake := newApp(t)
	user := customer(t, client)
	billable := cashier.For(user)
	ctx := client.Context()
	must[*stripe.PaymentMethod](t)(billable.UpdateDefaultPaymentMethod(ctx, cashiertest.CardVisa))

	must[*stripe.InvoiceItem](t)(billable.Tab(ctx, "Setup fee", 2000, nil))
	must[*stripe.InvoiceItem](t)(billable.TabPrice(ctx, seats, 2, nil))
	invoice := must[*cashier.Invoice](t)(billable.Invoice(ctx, nil, nil))

	if !invoice.IsPaid() || invoice.RawTotal() != 3000 || invoice.Total() != "$30.00" || invoice.AmountPaid() != "$30.00" {
		t.Fatalf("the invoice is %s for %s", invoice.AsStripeInvoice().Status, invoice.Total())
	}
	if form := fake.LastRequest(t, "POST", "/v1/invoices").Form; form["pending_invoice_items_behavior"] != "include" || form["currency"] != "usd" {
		t.Fatalf("the invoice was created with %v", form)
	}
	if item := fake.Requests("POST", "/v1/invoiceitems")[0].Form; item["amount"] != "2000" || item["description"] != "Setup fee" {
		t.Fatalf("the tab sent %v", item)
	}
	lines := must[[]*stripe.InvoiceLineItem](t)(invoice.LineItems(ctx))
	if len(lines) != 2 {
		t.Fatalf("the invoice has %d lines", len(lines))
	}

	again := must[*cashier.Invoice](t)(billable.InvoiceFor(ctx, "Consulting", 5000, nil, nil))
	if again.RawTotal() != 5000 {
		t.Fatalf("invoice for totals %d", again.RawTotal())
	}
	priced := must[*cashier.Invoice](t)(billable.InvoicePrice(ctx, monthly, 1, nil, nil))
	if priced.RawTotal() != 1000 {
		t.Fatalf("invoice price totals %d", priced.RawTotal())
	}
}

func TestADeclinedInvoiceNeedsTheCustomer(t *testing.T) {
	client, _ := newApp(t)
	user := customer(t, client)
	billable := cashier.For(user)
	ctx := client.Context()
	must[*stripe.PaymentMethod](t)(billable.UpdateDefaultPaymentMethod(ctx, cashiertest.CardThreeDSecure))

	_, err := billable.InvoiceFor(ctx, "Setup fee", 2000, nil, nil)

	var incomplete *cashier.IncompletePaymentError
	if !errors.As(err, &incomplete) || !incomplete.Payment.RequiresAction() {
		t.Fatalf("got %v, want an IncompletePaymentError", err)
	}
}

func TestTabsNeedPriceDataWhenTaxesAreCalculated(t *testing.T) {
	client, _ := newApp(t, func(cfg *cashier.Config) { cfg.CalculateTaxes = true })
	user := customer(t, client)

	if _, err := cashier.For(user).Tab(client.Context(), "Fee", 100, nil); !errors.Is(err, cashier.ErrTabNeedsPriceData) {
		t.Fatalf("got %v, want ErrTabNeedsPriceData", err)
	}
}

func TestListingInvoices(t *testing.T) {
	client, fake := newApp(t)
	user, subscription := subscribed(t, client)
	billable := cashier.For(user)
	ctx := client.Context()
	must[*stripe.InvoiceItem](t)(billable.Tab(ctx, "Pending", 100, &stripe.InvoiceItemCreateParams{}))
	draft := must[*cashier.Invoice](t)(billable.CreateInvoice(ctx, nil))

	paid := must[[]*cashier.Invoice](t)(billable.Invoices(ctx, false, nil))
	all := must[[]*cashier.Invoice](t)(billable.InvoicesIncludingPending(ctx, nil))
	if len(paid) != 1 || len(all) != 2 {
		t.Fatalf("got %d paid and %d in all", len(paid), len(all))
	}
	if paid[0].SubscriptionID() != subscription.StripeID {
		t.Fatalf("the paid invoice is for %q", paid[0].SubscriptionID())
	}
	if form := fake.LastRequest(t, "GET", "/v1/invoices").Form; form["limit"] != "24" || form["customer"] != *user.StripeID {
		t.Fatalf("the list sent %v", form)
	}
	ofSubscription := must[[]*cashier.Invoice](t)(subscription.Invoices(ctx, true, nil))
	if len(ofSubscription) != 1 {
		t.Fatalf("the subscription has %d invoices", len(ofSubscription))
	}

	found := must[*cashier.Invoice](t)(billable.FindInvoice(ctx, draft.ID()))
	if found == nil || !found.IsDraft() {
		t.Fatalf("found %v", found)
	}
	if missing := must[*cashier.Invoice](t)(billable.FindInvoice(ctx, "in_missing")); missing != nil {
		t.Fatal("a missing invoice was found")
	}
	latest := must[*cashier.Invoice](t)(subscription.LatestInvoice(ctx))
	if latest == nil || !latest.IsPaid() {
		t.Fatal("the subscription has no paid latest invoice")
	}

	check(t, draft.Finalize(ctx, nil))
	check(t, draft.Void(ctx, nil))
	if !draft.IsVoid() {
		t.Fatal("the invoice wasn't voided")
	}
}

func TestAnotherCustomersInvoiceIsRefused(t *testing.T) {
	client, _ := newApp(t)
	first, _ := subscribed(t, client)
	second := createUser(t, client, "abigail@laravel.com")
	ctx := client.Context()
	must[*stripe.Customer](t)(cashier.For(second).CreateAsStripeCustomer(ctx, nil))
	invoice := must[[]*cashier.Invoice](t)(cashier.For(first).Invoices(ctx, false, nil))[0]

	_, err := cashier.For(second).FindInvoice(ctx, invoice.ID())

	var invalid *cashier.InvalidInvoiceError
	if !errors.As(err, &invalid) || invalid.StatusCode() != 403 {
		t.Fatalf("got %v, want an InvalidInvoiceError", err)
	}
}

func TestUpcomingAndPreviewInvoices(t *testing.T) {
	client, fake := newApp(t)
	user, subscription := subscribed(t, client)
	ctx := client.Context()

	upcoming := must[*cashier.Invoice](t)(cashier.For(user).UpcomingInvoice(ctx, nil))
	if upcoming == nil || upcoming.RawTotal() != 1000 {
		t.Fatalf("the upcoming invoice is %v", upcoming)
	}
	if form := fake.LastRequest(t, "POST", "/v1/invoices/create_preview").Form; form["subscription"] != subscription.StripeID {
		t.Fatalf("the preview sent %v", form)
	}

	preview := must[*cashier.Invoice](t)(subscription.PreviewInvoice(ctx, yearly))
	if preview.RawTotal() != 10000 {
		t.Fatalf("the preview totals %d", preview.RawTotal())
	}

	stranger := createUser(t, client, "nobody@laravel.com")
	if none := must[*cashier.Invoice](t)(cashier.For(stranger).UpcomingInvoice(ctx, nil)); none != nil {
		t.Fatal("a user who isn't a customer has an upcoming invoice")
	}
	must[*stripe.Customer](t)(cashier.For(stranger).CreateAsStripeCustomer(ctx, nil))
	if none := must[*cashier.Invoice](t)(cashier.For(stranger).UpcomingInvoice(ctx, nil)); none != nil {
		t.Fatal("a customer with nothing to invoice has an upcoming invoice")
	}

	check(t, subscription.Cancel(ctx))
	if none := must[*cashier.Invoice](t)(subscription.UpcomingInvoice(ctx, nil)); none != nil {
		t.Fatal("a canceled subscription has an upcoming invoice")
	}
}

func TestSubscriptionsSentAnInvoice(t *testing.T) {
	client, fake := newApp(t)
	user := taylor(t, client)

	subscription := must[*cashier.Subscription](t)(cashier.For(user).NewSubscription("default", monthly).CreateAndSendInvoice(client.Context(), nil, nil))

	if !subscription.Active(client.Context()) {
		t.Fatalf("the subscription is %s", subscription.StripeStatus)
	}
	if form := fake.LastRequest(t, "POST", "/v1/subscriptions").Form; form["collection_method"] != "send_invoice" || form["days_until_due"] != "30" {
		t.Fatalf("the subscription was created with %v", form)
	}
}
