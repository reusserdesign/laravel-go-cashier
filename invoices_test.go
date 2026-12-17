package cashier_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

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

// An invoice reads its amounts, balances, discounts and taxes the way Laravel
// Cashier's Invoice does, from what Stripe sends.
func TestAnInvoicesDetails(t *testing.T) {
	client, fake := newApp(t)
	user, subscription := subscribed(t, client)
	ctx := client.Context()
	invoice := must[*cashier.Invoice](t)(subscription.LatestInvoice(ctx))
	due := time.Date(2030, 1, 31, 0, 0, 0, 0, time.UTC)
	fake.Update("invoice", invoice.ID(), map[string]any{
		"number": "INV-0001", "due_date": due.Unix(), "customer_tax_exempt": "reverse",
		"total": 1100, "subtotal": 1000, "amount_due": 600, "amount_paid": 500,
		"starting_balance": -500, "ending_balance": -200,
		"discounts":              []any{map[string]any{"id": "di_1", "object": "discount"}},
		"total_discount_amounts": []any{map[string]any{"amount": 150, "discount": "di_1"}, map[string]any{"amount": 50, "discount": "di_2"}},
		"total_taxes": []any{
			map[string]any{"amount": 210, "type": "tax_rate_details", "tax_rate_details": map[string]any{"tax_rate": map[string]any{"id": "txr_vat", "object": "tax_rate", "inclusive": true, "percentage": 21}}},
			map[string]any{"amount": 40, "type": "tax_rate_details"},
		},
		"confirmation_secret": map[string]any{"client_secret": "in_secret", "type": "payment_intent"},
	})
	check(t, invoice.Refresh(ctx))

	if invoice.Number() != "INV-0001" || !invoice.DueDate().Equal(due) || invoice.Date().IsZero() {
		t.Fatalf("the invoice is %s, due %v", invoice.Number(), invoice.DueDate())
	}
	amounts := map[string]string{
		"total": invoice.Total(), "real total": invoice.RealTotal(), "subtotal": invoice.Subtotal(),
		"amount due": invoice.AmountDue(), "starting balance": invoice.StartingBalance(), "ending balance": invoice.EndingBalance(),
		"applied balance": invoice.AppliedBalance(), "discount": invoice.Discount(), "tax": invoice.Tax(),
	}
	want := map[string]string{
		"total": "$6.00", "real total": "$11.00", "subtotal": "$10.00", "amount due": "$6.00", "starting balance": "-$5.00",
		"ending balance": "-$2.00", "applied balance": "-$3.00", "discount": "$2.00", "tax": "$2.50",
	}
	for name, amount := range want {
		if amounts[name] != amount {
			t.Errorf("the %s is %s, want %s", name, amounts[name], amount)
		}
	}
	if invoice.RawRealTotal() != 1100 || invoice.RawAmountDue() != 600 || invoice.RawAmountPaid() != 500 ||
		invoice.RawStartingBalance() != -500 || invoice.RawEndingBalance() != -200 || invoice.RawAppliedBalance() != -300 || invoice.RawDiscount() != 200 {
		t.Fatal("a raw amount is wrong")
	}
	if !invoice.HasStartingBalance() || !invoice.HasAppliedBalance() || !invoice.HasDiscount() || len(invoice.Discounts()) != 1 {
		t.Fatal("the invoice's balance or discount went unnoticed")
	}
	if !invoice.ReverseChargeApplies() || invoice.IsTaxExempt() || invoice.IsNotTaxExempt() {
		t.Fatal("the reverse charge went unnoticed")
	}
	if invoice.ConfirmationSecret() != "in_secret" || !strings.HasPrefix(invoice.HostedInvoiceURL(), "https://") || !strings.HasSuffix(invoice.InvoicePDF(), "/pdf") {
		t.Fatal("the invoice's links are wrong")
	}

	taxes := invoice.Taxes()
	if len(taxes) != 2 || taxes[0].RawAmount() != 210 || taxes[0].Amount() != "$2.10" || taxes[0].Currency() != "usd" {
		t.Fatalf("the taxes are %+v", taxes)
	}
	if !taxes[0].IsInclusive() || taxes[0].TaxRate().ID != "txr_vat" || taxes[1].IsInclusive() || taxes[1].TaxRate() != nil {
		t.Fatal("the tax rates are wrong")
	}

	encoded := string(must[[]byte](t)(json.Marshal(invoice)))
	if !strings.Contains(encoded, `"number":"INV-0001"`) || invoice.AsStripeInvoice().Customer.ID != *user.StripeID {
		t.Fatalf("the invoice encodes as %s", encoded)
	}

	// An invoice with nothing to say about tax or a due date says so.
	fake.Update("invoice", invoice.ID(), map[string]any{"customer_tax_exempt": nil, "due_date": nil, "confirmation_secret": nil})
	check(t, invoice.Refresh(ctx))
	if invoice.DueDate() != nil || invoice.IsNotTaxExempt() || invoice.ConfirmationSecret() != "" {
		t.Fatal("missing details were made up")
	}
}

func TestInvoicesThatAreSentRatherThanCharged(t *testing.T) {
	client, fake := newApp(t)
	user := customer(t, client)
	billable := cashier.For(user)
	ctx := client.Context()
	must[*stripe.InvoiceItem](t)(billable.Tab(ctx, "Consulting", 5000, nil))

	invoice := must[*cashier.Invoice](t)(billable.Invoice(ctx, &stripe.InvoiceCreateParams{
		CollectionMethod: stripe.String("send_invoice"), DaysUntilDue: stripe.Int64(14),
	}, nil))

	if !invoice.SendsInvoice() || invoice.ChargesAutomatically() || !invoice.IsOpen() {
		t.Fatalf("the invoice is %s, collected by %s", invoice.AsStripeInvoice().Status, invoice.AsStripeInvoice().CollectionMethod)
	}
	fake.LastRequest(t, "POST", "/v1/invoices/"+invoice.ID()+"/send")

	check(t, invoice.MarkUncollectible(ctx, nil))
	if !invoice.IsUncollectible() {
		t.Fatalf("the invoice is %s", invoice.AsStripeInvoice().Status)
	}
}

func TestDeletingADraftInvoice(t *testing.T) {
	client, _ := newApp(t)
	user := customer(t, client)
	billable := cashier.For(user)
	ctx := client.Context()
	must[*stripe.InvoiceItem](t)(billable.Tab(ctx, "Fee", 100, nil))
	draft := must[*cashier.Invoice](t)(billable.CreateInvoice(ctx, &stripe.InvoiceCreateParams{PendingInvoiceItemsBehavior: stripe.String("include")}))

	check(t, draft.Delete(ctx))

	if !draft.AsStripeInvoice().Deleted {
		t.Fatal("the invoice wasn't deleted")
	}
	if found := must[*cashier.Invoice](t)(billable.FindInvoice(ctx, draft.ID())); found != nil {
		t.Fatal("the deleted invoice was found")
	}
	// The tab is billed on the next invoice instead.
	if next := must[*cashier.Invoice](t)(billable.CreateInvoice(ctx, &stripe.InvoiceCreateParams{PendingInvoiceItemsBehavior: stripe.String("include")})); next.RawTotal() != 100 {
		t.Fatalf("the next invoice totals %d", next.RawTotal())
	}
}
