package cashier_test

import (
	"errors"
	"testing"
	"time"

	"github.com/stripe/stripe-go/v87"

	"go.laravel.com/laraveltest"
	"go.laravel.com/model"

	cashier "github.com/reusserdesign/laravel-go-cashier"
	"github.com/reusserdesign/laravel-go-cashier/cashiertest"
)

// teamSubscription starts taylor on the monthly price and two seats.
func teamSubscription(t *testing.T) (*laraveltest.Client, *cashiertest.Fake, *cashier.Subscription, *cashier.SubscriptionItem) {
	t.Helper()
	client, fake := newApp(t)
	user := taylor(t, client)
	subscription := must[*cashier.Subscription](t)(cashier.For(user).NewSubscription("default", monthly).Price(seats, 2).Create(client.Context(), cashiertest.CardVisa))
	item := must[*cashier.SubscriptionItem](t)(subscription.FindItemOrFail(client.Context(), seats))

	return client, fake, subscription, item
}

func TestChangingAnItemsQuantity(t *testing.T) {
	client, fake, _, item := teamSubscription(t)
	ctx := client.Context()
	itemPath := "/v1/subscription_items/" + item.StripeID

	check(t, item.IncrementAndInvoice(ctx, 3))
	if *item.Quantity != 5 {
		t.Fatalf("the seats are %d", *item.Quantity)
	}
	if form := fake.LastRequest(t, "POST", itemPath).Form; form["proration_behavior"] != cashier.ProrationAlwaysInvoice || form["quantity"] != "5" {
		t.Fatalf("Stripe got %v", form)
	}

	// The quantity stays at least one.
	check(t, item.NoProrate().DecrementQuantity(ctx, 10))
	if *item.Quantity != 1 {
		t.Fatalf("decrementing below one left %d", *item.Quantity)
	}
	if form := fake.LastRequest(t, "POST", itemPath).Form; form["proration_behavior"] != cashier.ProrationNone {
		t.Fatalf("Stripe got %v", form)
	}

	check(t, item.SetProrationBehavior(cashier.ProrationCreate).SetPaymentBehavior(cashier.PaymentBehaviorErrorIfIncomplete).UpdateQuantity(ctx, 4))
	if form := fake.LastRequest(t, "POST", itemPath).Form; form["proration_behavior"] != cashier.ProrationCreate || form["payment_behavior"] != cashier.PaymentBehaviorErrorIfIncomplete {
		t.Fatalf("Stripe got %v", form)
	}
	client.AssertDatabaseHas("subscription_items", map[string]any{"stripe_id": item.StripeID, "quantity": 4})
	// The subscription has several prices, so it keeps no quantity of its own.
	client.AssertDatabaseHas("subscriptions", map[string]any{"id": item.SubscriptionID, "quantity": nil})
}

func TestAnItemOfASinglePriceSubscriptionUpdatesTheSubscription(t *testing.T) {
	client, _ := newApp(t)
	_, subscription := subscribed(t, client)
	ctx := client.Context()
	// Loaded on its own, the item finds its subscription.
	item := must[cashier.SubscriptionItem](t)(model.Find[cashier.SubscriptionItem](ctx, subscription.Items[0].ID))

	check(t, item.IncrementQuantity(ctx, 2))

	check(t, model.Refresh(ctx, subscription))
	if *subscription.Quantity != 3 {
		t.Fatalf("the subscription's quantity is %d", *subscription.Quantity)
	}
	if owner := must[*cashier.Subscription](t)(item.Subscription(ctx)); owner.ID != subscription.ID {
		t.Fatalf("the item belongs to %d", owner.ID)
	}
}

func TestSwappingAnItemsPrice(t *testing.T) {
	client, fake, _, item := teamSubscription(t)
	ctx := client.Context()

	check(t, item.SwapAndInvoice(ctx, yearly, nil))

	if item.StripePrice != yearly || item.StripeProduct != product || *item.Quantity != 2 || item.MeterID != nil {
		t.Fatalf("the swapped item is %+v", item)
	}
	if form := fake.LastRequest(t, "POST", "/v1/subscription_items/"+item.StripeID).Form; form["proration_behavior"] != cashier.ProrationAlwaysInvoice || form["quantity"] != "2" {
		t.Fatalf("Stripe got %v", form)
	}

	// Swapping to a metered price records its meter and drops the quantity.
	check(t, item.Swap(ctx, metered, &stripe.SubscriptionItemUpdateParams{ProrationBehavior: stripe.String(cashier.ProrationNone)}))
	if item.Quantity != nil || item.MeterID == nil || *item.MeterID != meterID || *item.MeterEventName != meterName {
		t.Fatalf("the metered item is %+v", item)
	}
	if _, err := item.ReportUsage(ctx, 3, time.Time{}); err != nil {
		t.Fatal(err)
	}

	if err := item.Swap(ctx, "price_missing", nil); err == nil {
		t.Fatal("swapping to an unknown price passed")
	}
}

func TestAnItemReadsItsSubscriptionsState(t *testing.T) {
	client, fake, subscription, item := teamSubscription(t)
	ctx := client.Context()

	start := must[*time.Time](t)(item.CurrentPeriodStart(ctx))
	end := must[*time.Time](t)(item.CurrentPeriodEnd(ctx))
	if start == nil || end == nil || !end.Equal(start.AddDate(0, 1, 0)) {
		t.Fatalf("the period is %v to %v", start, end)
	}
	if onTrial := must[bool](t)(item.OnTrial(ctx)); onTrial {
		t.Fatal("the item is on trial")
	}
	if onGrace := must[bool](t)(item.OnGracePeriod(ctx)); onGrace {
		t.Fatal("the item is on a grace period")
	}

	check(t, subscription.Cancel(ctx))
	reloaded := must[cashier.SubscriptionItem](t)(model.Find[cashier.SubscriptionItem](ctx, item.ID))
	if onGrace := must[bool](t)(reloaded.OnGracePeriod(ctx)); !onGrace {
		t.Fatal("the canceled subscription's item isn't on a grace period")
	}

	// Without a period, Stripe's item gives none.
	fake.Update("subscription", subscription.StripeID, map[string]any{"items": map[string]any{"object": "list", "data": []any{
		map[string]any{"id": item.StripeID, "object": "subscription_item", "price": map[string]any{"id": seats}, "quantity": 2},
	}}})
	if start := must[*time.Time](t)(item.CurrentPeriodStart(ctx)); start != nil {
		t.Fatalf("the period starts at %v", start)
	}
	if end := must[*time.Time](t)(item.CurrentPeriodEnd(ctx)); end != nil {
		t.Fatalf("the period ends at %v", end)
	}
}

func TestAnIncompleteSubscriptionsItemsCantChange(t *testing.T) {
	client, _ := newApp(t)
	user := taylor(t, client)
	ctx := client.Context()
	subscription, _ := cashier.For(user).NewSubscription("default", monthly).Price(seats, 2).Create(ctx, cashiertest.CardThreeDSecure)
	item := must[*cashier.SubscriptionItem](t)(subscription.FindItemOrFail(ctx, seats))

	var update *cashier.SubscriptionUpdateError
	if err := item.UpdateQuantity(ctx, 3); !errors.As(err, &update) {
		t.Fatalf("changing the quantity returned %v", err)
	}
	if err := item.Swap(ctx, yearly, nil); !errors.As(err, &update) {
		t.Fatalf("swapping returned %v", err)
	}
	client.AssertDatabaseHas("subscription_items", map[string]any{"stripe_id": item.StripeID, "quantity": 2, "stripe_price": seats})
}

func TestUsageNeedsTheItemsPriceToBeMetered(t *testing.T) {
	client, _, _, item := teamSubscription(t)

	if _, err := item.ReportUsage(client.Context(), 1, time.Time{}); !errors.Is(err, cashier.ErrNoMeter) {
		t.Fatalf("got %v, want ErrNoMeter", err)
	}
	if _, err := item.UsageRecords(client.Context(), nil); !errors.Is(err, cashier.ErrNoMeter) {
		t.Fatalf("got %v, want ErrNoMeter", err)
	}
}
