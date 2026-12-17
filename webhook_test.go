package cashier_test

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stripe/stripe-go/v87"

	"go.laravel.com/eventtest"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"
	"go.laravel.com/notificationtest"

	cashier "github.com/reusserdesign/laravel-go-cashier"
	"github.com/reusserdesign/laravel-go-cashier/cashiertest"
)

func TestWebhooksNeedAValidSignature(t *testing.T) {
	client, _ := newApp(t)
	payload := cashiertest.Event("invoice.created", map[string]any{"id": "in_1"})

	client.PostBody(client.Route("cashier.webhook"), "application/json", payload).AssertForbidden()
	client.WithHeader("Stripe-Signature", cashier.SignPayload(payload, "whsec_wrong", client.Now())).
		PostBody("/stripe/webhook", "application/json", payload).AssertForbidden()
	client.WithHeader("Stripe-Signature", cashier.SignPayload(payload, cashiertest.WebhookSecret, client.Now().Add(-10*time.Minute))).
		PostBody("/stripe/webhook", "application/json", payload).AssertForbidden()

	// An event Cashier doesn't handle is still answered, with an empty body.
	res := cashiertest.PostWebhook(t, client, payload).AssertOK()
	if res.Body != "" {
		t.Fatalf("an unhandled event answered %q", res.Body)
	}
}

func TestWebhooksAreUncheckedWithoutASecret(t *testing.T) {
	client, _ := newApp(t, func(cfg *cashier.Config) { cfg.Webhook.Secret = "" })

	client.PostBody("/stripe/webhook", "application/json", cashiertest.Event("invoice.created", map[string]any{})).AssertOK()
}

func TestTheSignatureToleranceIsConfigurable(t *testing.T) {
	payload := []byte(`{}`)
	now := time.Unix(1_800_000_000, 0)
	header := cashier.SignPayload(payload, "secret", now.Add(-time.Hour))

	if err := cashier.VerifySignature(payload, header, "secret", 5*time.Minute, now); err == nil {
		t.Fatal("an old signature passed")
	}
	if err := cashier.VerifySignature(payload, header, "secret", 2*time.Hour, now); err != nil {
		t.Fatal(err)
	}
	if err := cashier.VerifySignature(payload, "t=1,v1=zz", "secret", 0, now); err == nil {
		t.Fatal("a malformed signature passed")
	}
}

func TestWebhooksDispatchEvents(t *testing.T) {
	client, _ := newApp(t)
	user, subscription := subscribed(t, client)
	dispatched := eventtest.New(client, eventtest.Only(cashier.WebhookReceived{}, cashier.WebhookHandled{}))

	cashiertest.PostWebhook(t, client, cashiertest.Event("invoice.created", map[string]any{"id": "in_1"})).AssertOK()
	dispatched.AssertDispatched(func(e cashier.WebhookReceived) bool { return e.Type() == "invoice.created" })
	dispatched.AssertNotDispatched[cashier.WebhookHandled]()

	payload := cashiertest.Event("customer.subscription.deleted", map[string]any{"id": subscription.StripeID, "customer": *user.StripeID})
	cashiertest.PostWebhook(t, client, payload).AssertOK().AssertSee("Webhook Handled")
	dispatched.AssertDispatched(func(e cashier.WebhookHandled) bool { return e.Type() == "customer.subscription.deleted" })
}

func TestASubscriptionCreatedInStripeIsRecorded(t *testing.T) {
	client, fake := newApp(t)
	user := customer(t, client)
	ctx := client.Context()
	check(t, model.Update(ctx, user, map[string]any{"trial_ends_at": client.Now().AddDate(0, 0, 3)}))

	// A subscription made in Stripe's dashboard, with two prices.
	stripeClient := cashier.Stripe(ctx)
	created, err := stripeClient.V1Subscriptions.Create(ctx, &stripe.SubscriptionCreateParams{
		Customer: user.StripeID,
		Items:    []*stripe.SubscriptionCreateItemParams{{Price: stripe.String(monthly)}, {Price: stripe.String(seats), Quantity: stripe.Int64(2)}},
		Metadata: map[string]string{"type": "team"},
		TrialEnd: stripe.Int64(client.Now().AddDate(0, 0, 10).Unix()),
	})
	check(t, err)
	fake.Webhook(t, client, "customer.subscription.created", "subscription", created.ID).AssertOK()

	subscription := must[*cashier.Subscription](t)(cashier.For(fresh(t, client, user)).Subscription(ctx, "team"))
	if subscription == nil || subscription.StripeStatus != "trialing" || subscription.StripePrice != nil || len(subscription.Items) != 2 || !subscription.OnTrial(ctx) {
		t.Fatalf("got %+v", subscription)
	}
	if fresh(t, client, user).TrialEndsAt != nil {
		t.Fatal("the generic trial didn't end")
	}

	// The same event again changes nothing.
	fake.Webhook(t, client, "customer.subscription.created", "subscription", created.ID).AssertOK()
	client.AssertDatabaseCount("subscriptions", 1)
}

func TestASubscriptionWithoutATypeIsNamedByTheApplication(t *testing.T) {
	client, fake := newApp(t, func(cfg *cashier.Config) {
		cfg.Webhook.NewSubscriptionType = func(_ context.Context, payload map[string]any) string { return "imported" }
	})
	user := customer(t, client)
	ctx := client.Context()
	created, err := cashier.Stripe(ctx).V1Subscriptions.Create(ctx, &stripe.SubscriptionCreateParams{
		Customer: user.StripeID, Items: []*stripe.SubscriptionCreateItemParams{{Price: stripe.String(monthly)}},
	})
	check(t, err)

	fake.Webhook(t, client, "customer.subscription.created", "subscription", created.ID).AssertOK()

	client.AssertDatabaseHas("subscriptions", map[string]any{"stripe_id": created.ID, "type": "imported"})
}

func TestUpdatesFromStripeAreCopied(t *testing.T) {
	client, fake := newApp(t)
	user, subscription := subscribed(t, client)
	ctx := client.Context()
	stripeClient := cashier.Stripe(ctx)

	// Swapped to another price and quantity in Stripe's dashboard.
	item := fake.Object("subscription", subscription.StripeID)["items"].(map[string]any)["data"].([]any)[0].(map[string]any)
	_, err := stripeClient.V1Subscriptions.Update(ctx, subscription.StripeID, &stripe.SubscriptionUpdateParams{
		Items: []*stripe.SubscriptionUpdateItemParams{{ID: stripe.String(item["id"].(string)), Price: stripe.String(yearly), Quantity: stripe.Int64(4)}},
	})
	check(t, err)
	fake.Update("subscription", subscription.StripeID, map[string]any{"status": "past_due"})
	fake.Webhook(t, client, "customer.subscription.updated", "subscription", subscription.StripeID).AssertOK()

	check(t, model.Refresh(ctx, subscription))
	if *subscription.StripePrice != yearly || *subscription.Quantity != 4 || subscription.StripeStatus != "past_due" {
		t.Fatalf("got %+v", subscription)
	}
	client.AssertDatabaseHas("subscription_items", map[string]any{"subscription_id": subscription.ID, "stripe_price": yearly, "quantity": 4})

	// Canceled at the period's end in Stripe.
	_, err = stripeClient.V1Subscriptions.Update(ctx, subscription.StripeID, &stripe.SubscriptionUpdateParams{CancelAtPeriodEnd: stripe.Bool(true)})
	check(t, err)
	fake.Webhook(t, client, "customer.subscription.updated", "subscription", subscription.StripeID).AssertOK()
	check(t, model.Refresh(ctx, subscription))
	if subscription.EndsAt == nil || !subscription.OnGracePeriod(ctx) {
		t.Fatalf("the cancellation wasn't copied: %+v", subscription)
	}

	// A new item in Stripe replaces the old one here.
	_, err = stripeClient.V1Subscriptions.Update(ctx, subscription.StripeID, &stripe.SubscriptionUpdateParams{
		CancelAtPeriodEnd: stripe.Bool(false),
		Items: []*stripe.SubscriptionUpdateItemParams{
			{ID: stripe.String(item["id"].(string)), Deleted: stripe.Bool(true)},
			{Price: stripe.String(monthly)},
			{Price: stripe.String(seats), Quantity: stripe.Int64(2)},
		},
	})
	check(t, err)
	fake.Webhook(t, client, "customer.subscription.updated", "subscription", subscription.StripeID).AssertOK()
	check(t, model.Refresh(ctx, subscription))
	if subscription.StripePrice != nil || subscription.EndsAt != nil {
		t.Fatalf("got %+v", subscription)
	}
	client.AssertDatabaseCount("subscription_items", 2)
	client.AssertDatabaseMissing("subscription_items", map[string]any{"stripe_price": yearly})
	_ = user
}

func TestAnExpiredIncompleteSubscriptionIsDeleted(t *testing.T) {
	client, fake := newApp(t)
	user := taylor(t, client)
	ctx := client.Context()
	subscription, _ := cashier.For(user).NewSubscription("default", monthly).Create(ctx, cashiertest.CardThreeDSecure)

	fake.Update("subscription", subscription.StripeID, map[string]any{"status": "incomplete_expired"})
	fake.Webhook(t, client, "customer.subscription.updated", "subscription", subscription.StripeID).AssertOK()

	client.AssertDatabaseCount("subscriptions", 0).AssertDatabaseCount("subscription_items", 0)
}

func TestADeletedSubscriptionIsMarkedCanceled(t *testing.T) {
	client, _ := newApp(t)
	user, subscription := subscribed(t, client)
	ctx := client.Context()

	payload := cashiertest.Event("customer.subscription.deleted", map[string]any{"id": subscription.StripeID, "customer": *user.StripeID})
	cashiertest.PostWebhook(t, client, payload).AssertOK()

	check(t, model.Refresh(ctx, subscription))
	if subscription.StripeStatus != cashier.StatusCanceled || !subscription.Ended(ctx) && !subscription.Canceled() {
		t.Fatalf("got %+v", subscription)
	}
	if subscribed := must[bool](t)(cashier.For(user).Subscribed(ctx, "default", "")); subscribed {
		t.Fatal("the user is still subscribed")
	}
}

func TestCustomerUpdatesSyncTheDefaultPaymentMethod(t *testing.T) {
	client, fake := newApp(t)
	user := customer(t, client)
	ctx := client.Context()
	must[*stripe.PaymentMethod](t)(cashier.Stripe(ctx).V1PaymentMethods.Attach(ctx, cashiertest.CardMastercard, &stripe.PaymentMethodAttachParams{Customer: user.StripeID}))
	fake.Update("customer", *user.StripeID, map[string]any{"invoice_settings": map[string]any{"default_payment_method": cashiertest.CardMastercard}})

	fake.Webhook(t, client, "customer.updated", "customer", *user.StripeID).AssertOK()

	if reloaded := fresh(t, client, user); reloaded.PMType == nil || *reloaded.PMType != "mastercard" || *reloaded.PMLastFour != "4444" {
		t.Fatalf("got pm_type %v", reloaded.PMType)
	}

	// The card was replaced automatically, as Stripe's card updater does.
	fake.Update("customer", *user.StripeID, map[string]any{"invoice_settings": map[string]any{"default_payment_method": nil}})
	payload := cashiertest.Event("payment_method.automatically_updated", map[string]any{"id": cashiertest.CardMastercard, "customer": *user.StripeID})
	cashiertest.PostWebhook(t, client, payload).AssertOK()
	if fresh(t, client, user).PMType != nil {
		t.Fatal("the default wasn't cleared")
	}
}

func TestADeletedCustomerIsForgotten(t *testing.T) {
	client, fake := newApp(t)
	user, subscription := subscribed(t, client)
	ctx := client.Context()

	fake.Webhook(t, client, "customer.deleted", "customer", *user.StripeID).AssertOK()

	reloaded := fresh(t, client, user)
	if reloaded.StripeID != nil || reloaded.PMType != nil || reloaded.PMLastFour != nil {
		t.Fatalf("the user kept %+v", reloaded.Customer)
	}
	check(t, model.Refresh(ctx, subscription))
	if subscription.StripeStatus != cashier.StatusCanceled {
		t.Fatalf("the subscription is %s", subscription.StripeStatus)
	}
}

func TestWebhooksForUnknownCustomersAreIgnored(t *testing.T) {
	client, _ := newApp(t)

	payload := cashiertest.Event("customer.subscription.updated", map[string]any{"id": "sub_x", "customer": "cus_unknown", "items": map[string]any{"data": []any{}}})
	cashiertest.PostWebhook(t, client, payload).AssertOK()
	client.AssertDatabaseCount("subscriptions", 0)
}

func TestAPaymentThatNeedsActionEmailsTheCustomer(t *testing.T) {
	client, fake := newApp(t, func(cfg *cashier.Config) { cfg.PaymentNotification = true })
	user := taylor(t, client)
	ctx := client.Context()
	subscription, _ := cashier.For(user).NewSubscription("default", monthly).Create(ctx, cashiertest.CardThreeDSecure)
	invoiceID := fake.Object("subscription", subscription.StripeID)["latest_invoice"].(string)
	sent := notificationtest.New(client)

	fake.Webhook(t, client, "invoice.payment_action_required", "invoice", invoiceID).AssertOK()

	sent.AssertSentTo(fresh(t, client, user), func(n notificationtest.Sent[cashier.ConfirmPayment[User]]) bool {
		return n.Notification.Amount == "$10.00" && strings.Contains(n.Notification.URL, "/stripe/payment/pi_")
	})
}

func TestNoEmailWithoutThePaymentNotification(t *testing.T) {
	client, fake := newApp(t)
	user := taylor(t, client)
	subscription, _ := cashier.For(user).NewSubscription("default", monthly).Create(client.Context(), cashiertest.CardThreeDSecure)
	invoiceID := fake.Object("subscription", subscription.StripeID)["latest_invoice"].(string)
	sent := notificationtest.New(client)

	fake.Webhook(t, client, "invoice.payment_action_required", "invoice", invoiceID).AssertOK()

	sent.AssertNothingSent()
}

func TestAnOnSessionCheckoutPaymentClearsTheMarker(t *testing.T) {
	client, fake := newApp(t)
	user, subscription := subscribed(t, client)
	fake.Update("subscription", subscription.StripeID, map[string]any{"metadata": map[string]any{"is_on_session_checkout": "true"}})
	invoice := map[string]any{
		"id": "in_checkout", "customer": *user.StripeID,
		"parent": map[string]any{"subscription_details": map[string]any{
			"subscription": subscription.StripeID, "metadata": map[string]any{"is_on_session_checkout": "true"},
		}},
	}

	cashiertest.PostWebhook(t, client, cashiertest.Event("invoice.payment_succeeded", invoice)).AssertOK()

	if meta := fake.Object("subscription", subscription.StripeID)["metadata"].(map[string]any); meta["is_on_session_checkout"] != nil {
		t.Fatalf("the marker is left: %v", meta)
	}
}

func TestApplicationsMayDefineTheRoutesThemselves(t *testing.T) {
	fake := cashiertest.New(t)
	client := newAppFor(t, fake, cashier.New[User](fake.Configure, func(cfg *cashier.Config) { cfg.RegisterRoutes = false }))

	client.PostBody("/stripe/webhook", "application/json", []byte(`{}`)).AssertNotFound()
}

func TestTheCashierPathMovesTheRoutes(t *testing.T) {
	fake := cashiertest.New(t)
	client := newAppFor(t, fake, cashier.New[User](fake.Configure), laraveltest.Env(map[string]string{"CASHIER_PATH": "billing"}))

	if route := client.Route("cashier.webhook"); !strings.HasSuffix(route, "/billing/webhook") {
		t.Fatalf("the webhook is at %s", route)
	}
}

func TestMalformedWebhooksAreRefused(t *testing.T) {
	client, _ := newApp(t, func(cfg *cashier.Config) { cfg.Webhook.Secret = "" })

	client.PostBody("/stripe/webhook", "application/json", []byte(`not json`)).AssertStatus(http.StatusBadRequest)
	client.PostBody("/stripe/webhook", "application/json", []byte(`{"type":"invoice.created"}`)).AssertStatus(http.StatusBadRequest)
	client.PostBody("/stripe/webhook", "application/json", []byte(`{"type":"invoice.created","data":{"object":[]}}`)).AssertStatus(http.StatusBadRequest)
	huge := append([]byte(`{"type":"invoice.created","data":{"object":{"id":"`), bytes.Repeat([]byte("x"), 1<<20)...)
	huge = append(huge, `"}}}`...)
	client.PostBody("/stripe/webhook", "application/json", huge).AssertStatus(http.StatusRequestEntityTooLarge)
}

func TestEveryWebhookForAnUnknownCustomerIsIgnored(t *testing.T) {
	client, fake := newApp(t, func(cfg *cashier.Config) { cfg.PaymentNotification = true })
	sent := notificationtest.New(client)

	for _, eventType := range []string{
		"customer.subscription.created", "customer.subscription.updated", "customer.subscription.deleted",
		"payment_method.automatically_updated", "invoice.payment_action_required",
	} {
		payload := cashiertest.Event(eventType, map[string]any{"id": "obj_1", "object": "subscription", "customer": "cus_unknown", "status": "active"})
		cashiertest.PostWebhook(t, client, payload).AssertOK().AssertSee("Webhook Handled")
	}
	for _, eventType := range []string{"customer.updated", "customer.deleted"} {
		cashiertest.PostWebhook(t, client, cashiertest.Event(eventType, map[string]any{"id": "cus_unknown", "object": "customer"})).AssertOK()
	}
	onSession := map[string]any{"id": "in_1", "customer": "cus_unknown", "parent": map[string]any{"subscription_details": map[string]any{
		"subscription": "sub_1", "metadata": map[string]any{"is_on_session_checkout": "1"},
	}}}
	cashiertest.PostWebhook(t, client, cashiertest.Event("invoice.payment_succeeded", onSession)).AssertOK()

	client.AssertDatabaseCount("subscriptions", 0)
	sent.AssertNothingSent()
	if requests := fake.Requests("", ""); len(requests) != 0 {
		t.Fatalf("Stripe was asked %v", requests)
	}
}

func TestAnUpdateToASubscriptionMadeElsewhereRecordsIt(t *testing.T) {
	client, _ := newApp(t)
	user := customer(t, client)
	ctx := client.Context()
	canceledAt := client.Now().Add(-time.Hour).Truncate(time.Second)
	object := map[string]any{
		"id": "sub_elsewhere", "object": "subscription", "customer": *user.StripeID, "status": "canceled",
		"metadata": map[string]any{"name": "legacy"}, "canceled_at": canceledAt.Unix(),
	}

	cashiertest.PostWebhook(t, client, cashiertest.Event("customer.subscription.updated", object)).AssertOK()

	subscription := must[*cashier.Subscription](t)(cashier.For(user).Subscription(ctx, "legacy"))
	if subscription == nil || subscription.StripeID != "sub_elsewhere" || subscription.StripeStatus != "canceled" {
		t.Fatalf("got %+v", subscription)
	}
	if subscription.EndsAt == nil || !subscription.EndsAt.Equal(canceledAt) {
		t.Fatalf("the subscription ends at %v, want %v", subscription.EndsAt, canceledAt)
	}

	// An expired incomplete subscription that was never recorded stays unrecorded.
	expired := map[string]any{"id": "sub_expired", "object": "subscription", "customer": *user.StripeID, "status": "incomplete_expired"}
	cashiertest.PostWebhook(t, client, cashiertest.Event("customer.subscription.updated", expired)).AssertOK()
	client.AssertDatabaseMissing("subscriptions", map[string]any{"stripe_id": "sub_expired"})
}

func TestAnUpdateWithoutAStatusKeepsTheRecordedOne(t *testing.T) {
	client, _ := newApp(t)
	user, subscription := subscribed(t, client)
	ctx := client.Context()
	cancelAt := client.Now().AddDate(0, 0, 5).Truncate(time.Second)

	object := map[string]any{"id": subscription.StripeID, "object": "subscription", "customer": *user.StripeID, "cancel_at": cancelAt.Unix()}
	cashiertest.PostWebhook(t, client, cashiertest.Event("customer.subscription.updated", object)).AssertOK()

	check(t, model.Refresh(ctx, subscription))
	if subscription.StripeStatus != "active" || subscription.EndsAt == nil || !subscription.EndsAt.Equal(cancelAt) {
		t.Fatalf("got %s, ending %v", subscription.StripeStatus, subscription.EndsAt)
	}
}

func TestATrialCanceledAtThePeriodsEndEndsWithTheTrial(t *testing.T) {
	client, fake := newApp(t)
	user := taylor(t, client)
	ctx := client.Context()
	subscription := must[*cashier.Subscription](t)(cashier.For(user).NewSubscription("default", monthly).TrialDays(ctx, 7).Create(ctx, cashiertest.CardVisa))

	fake.Update("subscription", subscription.StripeID, map[string]any{"cancel_at_period_end": true})
	fake.Webhook(t, client, "customer.subscription.updated", "subscription", subscription.StripeID).AssertOK()

	check(t, model.Refresh(ctx, subscription))
	if subscription.EndsAt == nil || subscription.TrialEndsAt == nil || !subscription.EndsAt.Equal(*subscription.TrialEndsAt) {
		t.Fatalf("the subscription ends at %v, its trial at %v", subscription.EndsAt, subscription.TrialEndsAt)
	}
}

func TestInvoiceWebhooksOutsideACheckoutChangeNothing(t *testing.T) {
	client, fake := newApp(t, func(cfg *cashier.Config) { cfg.PaymentNotification = true })
	user := taylor(t, client)
	ctx := client.Context()
	subscription, _ := cashier.For(user).NewSubscription("default", monthly).Create(ctx, cashiertest.CardThreeDSecure)
	sent := notificationtest.New(client)
	before := len(fake.Requests("", ""))

	// The customer is paying in Checkout, so isn't emailed.
	onSession := map[string]any{"id": "in_1", "customer": *user.StripeID, "metadata": map[string]any{"is_on_session_checkout": true}}
	cashiertest.PostWebhook(t, client, cashiertest.Event("invoice.payment_action_required", onSession)).AssertOK()
	// A paid invoice that no Checkout session made, or that is no subscription's.
	cashiertest.PostWebhook(t, client, cashiertest.Event("invoice.payment_succeeded", map[string]any{
		"id": "in_2", "customer": *user.StripeID,
		"parent": map[string]any{"subscription_details": map[string]any{"subscription": subscription.StripeID, "metadata": map[string]any{"is_on_session_checkout": "false"}}},
	})).AssertOK()
	cashiertest.PostWebhook(t, client, cashiertest.Event("invoice.payment_succeeded", map[string]any{
		"id": "in_3", "customer": *user.StripeID, "metadata": map[string]any{"is_on_session_checkout": "true"},
	})).AssertOK()

	sent.AssertNothingSent()
	if after := len(fake.Requests("", "")); after != before {
		t.Fatalf("Stripe was asked %d more requests", after-before)
	}
}
