package cashier_test

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/stripe/stripe-go/v87"

	"go.laravel.com/model"

	cashier "github.com/reusserdesign/laravel-go-cashier"
	"github.com/reusserdesign/laravel-go-cashier/cashiertest"
)

func TestSubscribingRecordsTheSubscriptionAndItsItem(t *testing.T) {
	client, fake := newApp(t)
	user, subscription := subscribed(t, client)
	ctx := client.Context()

	if subscription.Type != "default" || subscription.StripeStatus != cashier.StatusActive || *subscription.StripePrice != monthly || *subscription.Quantity != 1 {
		t.Fatalf("got subscription %+v", subscription)
	}
	client.AssertDatabaseHas("subscriptions", map[string]any{"user_id": user.ID, "stripe_id": subscription.StripeID, "stripe_price": monthly})
	client.AssertDatabaseHas("subscription_items", map[string]any{"subscription_id": subscription.ID, "stripe_price": monthly, "stripe_product": product, "quantity": 1})
	if !subscription.Active(ctx) || !subscription.Valid(ctx) || !subscription.Recurring(ctx) || subscription.Canceled() || subscription.OnTrial(ctx) {
		t.Fatal("a new subscription isn't active and recurring")
	}

	billable := cashier.For(user)
	for name, got := range map[string]bool{
		"Subscribed":          must[bool](t)(billable.Subscribed(ctx, "default", "")),
		"Subscribed to price": must[bool](t)(billable.Subscribed(ctx, "default", monthly)),
		"SubscribedToProduct": must[bool](t)(billable.SubscribedToProduct(ctx, "default", product)),
		"SubscribedToPrice":   must[bool](t)(billable.SubscribedToPrice(ctx, "default", yearly, monthly)),
		"OnProduct":           must[bool](t)(billable.OnProduct(ctx, product)),
		"OnPrice":             must[bool](t)(billable.OnPrice(ctx, monthly)),
	} {
		if !got {
			t.Errorf("%s is false", name)
		}
	}
	if must[bool](t)(billable.Subscribed(ctx, "default", yearly)) || must[bool](t)(billable.Subscribed(ctx, "other", "")) {
		t.Error("the user is subscribed to a price or type they aren't")
	}

	// The card became the customer's default, and its details were saved.
	if *user.PMType != "visa" || *user.PMLastFour != "4242" || !billable.HasDefaultPaymentMethod() {
		t.Fatalf("pm_type %v, pm_last_four %v", user.PMType, user.PMLastFour)
	}
	form := fake.LastRequest(t, "POST", "/v1/subscriptions").Form
	if form["payment_behavior"] != "default_incomplete" || form["proration_behavior"] != "create_prorations" || form["off_session"] != "true" {
		t.Fatalf("the subscription was created with %v", form)
	}
	if billingMode, _ := form["billing_mode"].(map[string]any); billingMode["type"] != "classic" {
		t.Fatalf("the billing mode is %v", form["billing_mode"])
	}
}

func TestSubscribingWithSeveralPricesAndQuantities(t *testing.T) {
	client, fake := newApp(t)
	user := taylor(t, client)
	builder := cashier.For(user).NewSubscription("default", monthly).Price(seats, 3).MeteredPrice(metered)

	subscription := must[*cashier.Subscription](t)(builder.Create(client.Context(), cashiertest.CardVisa))

	if subscription.HasSinglePrice() || subscription.Quantity != nil || len(subscription.Items) != 3 {
		t.Fatalf("got %+v with %d items", subscription, len(subscription.Items))
	}
	if !subscription.HasPrice(seats) || !subscription.HasProduct("prod_api") {
		t.Fatal("the subscription lacks a price or product")
	}
	item := must[*cashier.SubscriptionItem](t)(subscription.FindItemOrFail(client.Context(), metered))
	if item.Quantity != nil || *item.MeterID != meterID || *item.MeterEventName != meterName {
		t.Fatalf("the metered item is %+v", item)
	}
	items, _ := fake.LastRequest(t, "POST", "/v1/subscriptions").Form["items"].([]any)
	if len(items) != 3 {
		t.Fatalf("Stripe got items %v", items)
	}
	if _, ok := items[2].(map[string]any)["quantity"]; ok {
		t.Fatal("the metered price was sent with a quantity")
	}
}

func TestQuantityNeedsAPriceWhenThereAreSeveral(t *testing.T) {
	client, _ := newApp(t)
	user := taylor(t, client)

	if _, err := cashier.For(user).NewSubscription("default").Quantity(2, ""); err == nil {
		t.Error("a quantity without prices was accepted")
	}
	builder, err := cashier.For(user).NewSubscription("default", monthly).Quantity(5, "")
	check(t, err)
	if q := *builder.Items()[0].Quantity; q != 5 {
		t.Fatalf("the quantity is %d", q)
	}
	if _, err := cashier.For(user).NewSubscription("default", monthly, yearly).Quantity(2, ""); err == nil {
		t.Error("a quantity without a price was accepted for several prices")
	}
	if _, err := cashier.For(user).NewSubscription("default").Create(client.Context(), ""); !errors.Is(err, cashier.ErrNoPrices) {
		t.Errorf("got %v, want ErrNoPrices", err)
	}
}

func TestTrials(t *testing.T) {
	client, fake := newApp(t)
	user := taylor(t, client)
	ctx := client.Context()

	subscription := must[*cashier.Subscription](t)(cashier.For(user).NewSubscription("default", monthly).TrialDays(ctx, 14).Create(ctx, cashiertest.CardVisa))

	if !subscription.OnTrial(ctx) || subscription.StripeStatus != cashier.StatusTrialing || subscription.Recurring(ctx) {
		t.Fatalf("the subscription isn't on trial: %+v", subscription)
	}
	if onTrial := must[bool](t)(cashier.For(user).OnTrial(ctx, "default", monthly)); !onTrial {
		t.Fatal("the user isn't on trial")
	}
	trialEnd := toInt(fake.LastRequest(t, "POST", "/v1/subscriptions").Form["trial_end"])
	if want := client.Now().AddDate(0, 0, 14).Unix(); trialEnd != want {
		t.Fatalf("trial_end is %d, want %d", trialEnd, want)
	}

	until := client.Now().AddDate(0, 1, 0)
	check(t, subscription.ExtendTrial(ctx, until))
	if subscription.TrialEndsAt.Unix() != until.Unix() {
		t.Fatalf("the trial ends at %v", subscription.TrialEndsAt)
	}
	if err := subscription.ExtendTrial(ctx, client.Now().Add(-time.Hour)); err == nil {
		t.Fatal("a trial was extended into the past")
	}
	check(t, subscription.EndTrial(ctx))
	if subscription.OnTrial(ctx) || subscription.TrialEndsAt != nil {
		t.Fatal("the trial didn't end")
	}
	if form := fake.LastRequest(t, "POST", "/v1/subscriptions/"+subscription.StripeID).Form; form["trial_end"] != "now" {
		t.Fatalf("the trial was ended with %v", form)
	}
}

func TestExpiredTrials(t *testing.T) {
	client, _ := newApp(t)
	user := taylor(t, client)
	ctx := client.Context()
	must[*cashier.Subscription](t)(cashier.For(user).NewSubscription("default", monthly).TrialDays(ctx, 1).Create(ctx, cashiertest.CardVisa))

	client.Travel(48 * time.Hour)

	if expired := must[bool](t)(cashier.For(user).HasExpiredTrial(ctx, "default", "")); !expired {
		t.Fatal("the trial hasn't expired")
	}
	if onTrial := must[bool](t)(cashier.For(user).OnTrial(ctx, "default", "")); onTrial {
		t.Fatal("the user is still on trial")
	}
	if n := must[int](t)(model.Query[cashier.Subscription]().Scope(cashier.ExpiredTrialScope(ctx)).Count(ctx)); n != 1 {
		t.Fatalf("%d subscriptions have an expired trial", n)
	}
}

func TestSkipTrialEndsTheTrialNow(t *testing.T) {
	client, fake := newApp(t)
	user := taylor(t, client)
	ctx := client.Context()

	subscription := must[*cashier.Subscription](t)(cashier.For(user).NewSubscription("default", monthly).TrialDays(ctx, 14).SkipTrial().Create(ctx, cashiertest.CardVisa))

	if subscription.OnTrial(ctx) || subscription.TrialEndsAt != nil {
		t.Fatal("the subscription is on trial")
	}
	if form := fake.LastRequest(t, "POST", "/v1/subscriptions").Form; form["trial_end"] != "now" {
		t.Fatalf("trial_end is %v", form["trial_end"])
	}
}

func TestGenericTrials(t *testing.T) {
	client, _ := newApp(t)
	user := taylor(t, client)
	ctx := client.Context()
	ends := client.Now().AddDate(0, 0, 7).Truncate(time.Second)
	check(t, model.Update(ctx, user, map[string]any{"trial_ends_at": ends}))
	billable := cashier.For(user)

	if !billable.OnGenericTrial(ctx) || !must[bool](t)(billable.OnTrial(ctx, "", "")) {
		t.Fatal("the user isn't on a generic trial")
	}
	if got := must[*time.Time](t)(billable.TrialEndsAt(ctx, "")); !got.Equal(ends) {
		t.Fatalf("the trial ends at %v", got)
	}
	onTrial := must[[]User](t)(model.Query[User]().Scope(cashier.OnGenericTrialScope[User](ctx)).Get(ctx))
	if len(onTrial) != 1 {
		t.Fatalf("%d users are on a generic trial", len(onTrial))
	}

	client.Travel(8 * 24 * time.Hour)
	if billable.OnGenericTrial(ctx) || !billable.HasExpiredGenericTrial(ctx) || !must[bool](t)(billable.HasExpiredTrial(ctx, "", "")) {
		t.Fatal("the generic trial didn't expire")
	}
}

func TestCancelingKeepsTheSubscriptionUntilThePeriodEnds(t *testing.T) {
	client, fake := newApp(t)
	_, subscription := subscribed(t, client)
	ctx := client.Context()
	periodEnd := must[*time.Time](t)(subscription.CurrentPeriodEnd(ctx))

	check(t, subscription.Cancel(ctx))

	if !subscription.Canceled() || !subscription.OnGracePeriod(ctx) || !subscription.Valid(ctx) || subscription.Ended(ctx) {
		t.Fatal("a canceled subscription isn't on its grace period")
	}
	if !subscription.EndsAt.Equal(*periodEnd) {
		t.Fatalf("it ends at %v, want %v", subscription.EndsAt, periodEnd)
	}
	if fake.Object("subscription", subscription.StripeID)["cancel_at_period_end"] != true {
		t.Fatal("Stripe wasn't told")
	}

	check(t, subscription.Resume(ctx))
	if subscription.Canceled() || fake.Object("subscription", subscription.StripeID)["cancel_at_period_end"] != false {
		t.Fatal("the subscription didn't resume")
	}
	if err := subscription.Resume(ctx); !errors.Is(err, cashier.ErrNotOnGracePeriod) {
		t.Fatalf("resuming an active subscription returned %v", err)
	}

	check(t, subscription.Cancel(ctx))
	client.Travel(40 * 24 * time.Hour)
	if !subscription.Ended(ctx) || subscription.Valid(ctx) {
		t.Fatal("the subscription didn't end")
	}
}

func TestCancelingDuringATrialEndsWithTheTrial(t *testing.T) {
	client, _ := newApp(t)
	user := taylor(t, client)
	ctx := client.Context()
	subscription := must[*cashier.Subscription](t)(cashier.For(user).NewSubscription("default", monthly).TrialDays(ctx, 5).Create(ctx, ""))

	check(t, subscription.Cancel(ctx))

	if !subscription.EndsAt.Equal(*subscription.TrialEndsAt) {
		t.Fatalf("it ends at %v, the trial at %v", subscription.EndsAt, subscription.TrialEndsAt)
	}
}

func TestCancelNowAndCancelAt(t *testing.T) {
	client, fake := newApp(t)
	user, subscription := subscribed(t, client)
	ctx := client.Context()

	at := client.Now().AddDate(0, 0, 10).Truncate(time.Second)
	check(t, subscription.CancelAt(ctx, at))
	if !subscription.EndsAt.Equal(at) {
		t.Fatalf("it ends at %v, want %v", subscription.EndsAt, at)
	}

	check(t, subscription.CancelNow(ctx))
	if subscription.StripeStatus != cashier.StatusCanceled || subscription.Valid(ctx) {
		t.Fatalf("the subscription is %s", subscription.StripeStatus)
	}
	if fake.Object("subscription", subscription.StripeID)["status"] != "canceled" {
		t.Fatal("Stripe didn't cancel it")
	}
	if subscribed := must[bool](t)(cashier.For(user).Subscribed(ctx, "default", "")); subscribed {
		t.Fatal("the user is still subscribed")
	}
	if form := fake.LastRequest(t, "DELETE", "/v1/subscriptions/"+subscription.StripeID).Form; form["prorate"] != "true" {
		t.Fatalf("the cancellation sent %v", form)
	}
}

func TestSwappingPrices(t *testing.T) {
	client, fake := newApp(t)
	_, subscription := subscribed(t, client)
	ctx := client.Context()
	check(t, subscription.UpdateQuantity(ctx, 3, ""))

	check(t, subscription.NoProrate().Swap(ctx, yearly))

	if *subscription.StripePrice != yearly || *subscription.Quantity != 3 || len(subscription.Items) != 1 || subscription.Items[0].StripePrice != yearly {
		t.Fatalf("after the swap: %+v", subscription)
	}
	form := fake.LastRequest(t, "POST", "/v1/subscriptions/"+subscription.StripeID).Form
	if form["proration_behavior"] != "none" || form["cancel_at_period_end"] != "false" || form["trial_end"] != "now" {
		t.Fatalf("the swap sent %v", form)
	}
	client.AssertDatabaseCount("subscription_items", 1)

	// Swapping to several prices deletes the old item.
	check(t, subscription.Swap(ctx, monthly, seats))
	if subscription.HasSinglePrice() || len(subscription.Items) != 2 || subscription.HasPrice(yearly) {
		t.Fatalf("after swapping to two prices: %+v", subscription.Items)
	}
	if err := subscription.Swap(ctx); err == nil {
		t.Fatal("a swap to no prices was accepted")
	}
}

func TestQuantities(t *testing.T) {
	client, fake := newApp(t)
	_, subscription := subscribed(t, client)
	ctx := client.Context()

	check(t, subscription.IncrementQuantity(ctx, 2, ""))
	if *subscription.Quantity != 3 || *subscription.Items[0].Quantity != 3 {
		t.Fatalf("the quantity is %d", *subscription.Quantity)
	}
	check(t, subscription.DecrementQuantity(ctx, 5, ""))
	if *subscription.Quantity != 1 {
		t.Fatalf("decrementing below one left %d", *subscription.Quantity)
	}
	check(t, subscription.IncrementAndInvoice(ctx, 1, ""))
	if form := fake.LastRequest(t, "POST", "/v1/subscriptions/"+subscription.StripeID).Form; form["proration_behavior"] != "always_invoice" {
		t.Fatalf("increment and invoice sent %v", form)
	}

	// With several prices, a quantity needs its price.
	check(t, subscription.AddPrice(ctx, seats, stripe.Int64(2), nil))
	if err := subscription.IncrementQuantity(ctx, 1, ""); !errors.Is(err, cashier.ErrMultiplePrices) {
		t.Fatalf("got %v, want ErrMultiplePrices", err)
	}
	check(t, subscription.IncrementQuantity(ctx, 3, seats))
	item := must[*cashier.SubscriptionItem](t)(subscription.FindItemOrFail(ctx, seats))
	if *item.Quantity != 5 {
		t.Fatalf("the seats are %d", *item.Quantity)
	}
}

func TestAddingAndRemovingPrices(t *testing.T) {
	client, _ := newApp(t)
	_, subscription := subscribed(t, client)
	ctx := client.Context()

	check(t, subscription.AddPrice(ctx, seats, stripe.Int64(4), nil))
	if subscription.StripePrice != nil || subscription.Quantity != nil || len(subscription.Items) != 2 {
		t.Fatalf("after adding a price: %+v", subscription)
	}
	var update *cashier.SubscriptionUpdateError
	if err := subscription.AddPrice(ctx, seats, nil, nil); !errors.As(err, &update) {
		t.Fatalf("adding a price twice returned %v", err)
	}
	check(t, subscription.AddMeteredPrice(ctx, metered, nil))
	item := must[*cashier.SubscriptionItem](t)(subscription.FindItemOrFail(ctx, metered))
	if item.MeterEventName == nil || *item.MeterEventName != meterName {
		t.Fatalf("the metered item is %+v", item)
	}

	check(t, subscription.RemovePrice(ctx, metered))
	check(t, subscription.RemovePrice(ctx, seats))
	if *subscription.StripePrice != monthly || *subscription.Quantity != 1 {
		t.Fatalf("after removing prices: %+v", subscription)
	}
	if err := subscription.RemovePrice(ctx, monthly); !errors.As(err, &update) {
		t.Fatalf("removing the last price returned %v", err)
	}
}

func TestAPaymentThatNeedsTheCustomerLeavesTheSubscriptionIncomplete(t *testing.T) {
	client, _ := newApp(t)
	user := taylor(t, client)
	ctx := client.Context()

	subscription, err := cashier.For(user).NewSubscription("default", monthly).Create(ctx, cashiertest.CardThreeDSecure)

	var incomplete *cashier.IncompletePaymentError
	if !errors.As(err, &incomplete) || !incomplete.Payment.RequiresAction() {
		t.Fatalf("got %v, want an IncompletePaymentError that requires action", err)
	}
	if incomplete.StatusCode() != 402 {
		t.Fatalf("the error's status is %d", incomplete.StatusCode())
	}
	if subscription == nil || !subscription.Incomplete() || subscription.Active(ctx) || !subscription.HasIncompletePayment() {
		t.Fatalf("got subscription %+v", subscription)
	}
	if has := must[bool](t)(cashier.For(user).HasIncompletePayment(ctx, "default")); !has {
		t.Fatal("the user has no incomplete payment")
	}
	var update *cashier.SubscriptionUpdateError
	if err := subscription.Swap(ctx, yearly); !errors.As(err, &update) {
		t.Fatalf("swapping an incomplete subscription returned %v", err)
	}

	// Once the customer confirms, the subscription is active.
	check(t, incomplete.Payment.Confirm(ctx, &stripe.PaymentIntentConfirmParams{PaymentMethod: stripe.String(cashiertest.CardVisa)}))
	check(t, subscription.SyncStripeStatus(ctx))
	if !subscription.Active(ctx) {
		t.Fatalf("the subscription is %s", subscription.StripeStatus)
	}
}

func TestIncompleteSubscriptionsMayStayActive(t *testing.T) {
	client, _ := newApp(t, func(cfg *cashier.Config) { cfg.DeactivateIncomplete = false })
	user := taylor(t, client)
	ctx := client.Context()

	subscription := must[*cashier.Subscription](t)(cashier.For(user).NewSubscription("default", monthly).IgnoreIncompletePayments().Create(ctx, cashiertest.CardThreeDSecure))

	if !subscription.Incomplete() || !subscription.Active(ctx) {
		t.Fatal("an incomplete subscription isn't kept active")
	}
}

func TestErrorIfPaymentFailsStartsNoSubscription(t *testing.T) {
	client, _ := newApp(t)
	user := taylor(t, client)
	ctx := client.Context()

	// The declined card can't even become the default.
	_, err := cashier.For(user).NewSubscription("default", monthly).Create(ctx, cashiertest.CardDeclined)
	var stripeErr *stripe.Error
	if !errors.As(err, &stripeErr) || stripeErr.Type != stripe.ErrorTypeCard {
		t.Fatalf("got %v, want a card error", err)
	}
	client.AssertDatabaseCount("subscriptions", 0)

	// A card that needs 3D Secure fails the subscription outright.
	must[*stripe.PaymentMethod](t)(cashier.For(user).UpdateDefaultPaymentMethod(ctx, cashiertest.CardThreeDSecure))
	_, err = cashier.For(user).NewSubscription("default", monthly).ErrorIfPaymentFails().Add(ctx, nil, nil)
	if !errors.As(err, &stripeErr) {
		t.Fatalf("got %v, want a card error", err)
	}
	client.AssertDatabaseCount("subscriptions", 0)
}

func TestSubscriptionScopes(t *testing.T) {
	client, _ := newApp(t)
	_, subscription := subscribed(t, client)
	ctx := client.Context()

	count := func(scope cashier.SubscriptionScope) int {
		t.Helper()

		return must[int](t)(model.Query[cashier.Subscription]().Scope(scope).Count(ctx))
	}
	if count(cashier.ActiveScope(ctx)) != 1 || count(cashier.RecurringScope(ctx)) != 1 || count(cashier.NotCanceledScope) != 1 {
		t.Fatal("an active subscription isn't in the active scopes")
	}
	if count(cashier.CanceledScope) != 0 || count(cashier.OnTrialScope(ctx)) != 0 || count(cashier.IncompleteScope) != 0 || count(cashier.PastDueScope) != 0 {
		t.Fatal("an active subscription is in another scope")
	}

	check(t, subscription.Cancel(ctx))
	if count(cashier.OnGracePeriodScope(ctx)) != 1 || count(cashier.ActiveScope(ctx)) != 1 || count(cashier.EndedScope(ctx)) != 0 {
		t.Fatal("a subscription on its grace period is scoped wrongly")
	}
	client.Travel(40 * 24 * time.Hour)
	if count(cashier.EndedScope(ctx)) != 1 || count(cashier.ActiveScope(ctx)) != 0 || count(cashier.NotOnGracePeriodScope(ctx)) != 1 {
		t.Fatal("an ended subscription is scoped wrongly")
	}
}

func TestPastDueSubscriptions(t *testing.T) {
	for _, keep := range []bool{false, true} {
		t.Run(map[bool]string{false: "deactivated", true: "kept active"}[keep], func(t *testing.T) {
			client, _ := newApp(t, func(cfg *cashier.Config) { cfg.DeactivatePastDue = !keep })
			_, subscription := subscribed(t, client)
			ctx := client.Context()
			check(t, model.Update(ctx, subscription, map[string]any{"stripe_status": cashier.StatusPastDue}))

			if subscription.Active(ctx) != keep {
				t.Errorf("a past due subscription's Active is %v", subscription.Active(ctx))
			}
			count := must[int](t)(model.Query[cashier.Subscription]().Scope(cashier.ActiveScope(ctx)).Count(ctx))
			if (count == 1) != keep {
				t.Errorf("the active scope has %d", count)
			}
		})
	}
}

func TestCouponsAndPromotionCodes(t *testing.T) {
	client, fake := newApp(t)
	user := taylor(t, client)
	ctx := client.Context()
	fake.AddPromotionCode("promo_launch", "LAUNCH", "coupon_launch", true)

	subscription := must[*cashier.Subscription](t)(cashier.For(user).NewSubscription("default", monthly).WithCoupon("coupon_first").Create(ctx, cashiertest.CardVisa))
	discounts, _ := fake.LastRequest(t, "POST", "/v1/subscriptions").Form["discounts"].([]any)
	if len(discounts) != 1 || discounts[0].(map[string]any)["coupon"] != "coupon_first" {
		t.Fatalf("the subscription was created with discounts %v", discounts)
	}

	check(t, cashier.For(user).ApplyPromotionCode(ctx, "promo_launch"))
	discount := must[*stripe.Discount](t)(subscription.Discount(ctx))
	if discount == nil || discount.PromotionCode == nil || discount.PromotionCode.ID != "promo_launch" {
		t.Fatalf("the discount is %+v", discount)
	}
	check(t, subscription.ApplyCoupon(ctx, "coupon_other"))
	all := must[[]*stripe.Discount](t)(cashier.For(user).Discounts(ctx))
	if len(all) != 1 {
		t.Fatalf("got %d discounts", len(all))
	}
}

func TestMeteredUsage(t *testing.T) {
	client, fake := newApp(t)
	user := taylor(t, client)
	ctx := client.Context()
	subscription := must[*cashier.Subscription](t)(cashier.For(user).NewSubscription("default").MeteredPrice(metered).Create(ctx, cashiertest.CardVisa))

	must[*stripe.V2BillingMeterEvent](t)(subscription.ReportUsage(ctx, 5, time.Time{}, ""))
	must[*stripe.V2BillingMeterEvent](t)(subscription.ReportUsageFor(ctx, metered, 7, client.Now()))
	must[*stripe.V2BillingMeterEvent](t)(cashier.For(user).ReportMeterEvent(ctx, meterName, 3, nil))

	event := fake.LastRequest(t, "POST", "/v2/billing/meter_events").Form
	if event["event_name"] != meterName || event["payload"].(map[string]any)["stripe_customer_id"] != *user.StripeID {
		t.Fatalf("the meter event was %v", event)
	}
	records := must[[]*stripe.BillingMeterEventSummary](t)(subscription.UsageRecords(ctx, nil, ""))
	if len(records) != 1 || records[0].AggregatedValue != 15 {
		t.Fatalf("the usage is %+v", records)
	}
	summaries := must[[]*stripe.BillingMeterEventSummary](t)(cashier.For(user).MeterEventSummaries(ctx, meterID, time.Time{}, time.Time{}, nil))
	if len(summaries) != 1 || summaries[0].AggregatedValue != 15 {
		t.Fatalf("the summaries are %+v", summaries)
	}
	meters := must[[]*stripe.BillingMeter](t)(cashier.For(user).Meters(ctx, nil))
	if len(meters) != 1 {
		t.Fatalf("got %d meters", len(meters))
	}
}

func TestUsageNeedsAMeteredPrice(t *testing.T) {
	client, _ := newApp(t)
	_, subscription := subscribed(t, client)

	if _, err := subscription.ReportUsage(client.Context(), 1, time.Time{}, ""); !errors.Is(err, cashier.ErrNoMeter) {
		t.Fatalf("got %v, want ErrNoMeter", err)
	}
}

func TestSyncingTaxRates(t *testing.T) {
	client, fake := newApp(t)
	_, subscription := subscribed(t, client)

	check(t, subscription.SyncTaxRates(client.Context()))

	form := fake.LastRequest(t, "POST", "/v1/subscriptions/"+subscription.StripeID).Form
	if form["default_tax_rates"] != "" {
		t.Fatalf("a user without tax rates sent %v", form["default_tax_rates"])
	}
}

func toInt(value any) int64 {
	var n int64
	if s, ok := value.(string); ok {
		for _, c := range s {
			n = n*10 + int64(c-'0')
		}
	}

	return n
}

func TestTheBuildersOptionsReachStripe(t *testing.T) {
	client, fake := newApp(t)
	user := taylor(t, client)
	ctx := client.Context()
	trialEnd := client.Now().AddDate(0, 0, 3).Add(500 * time.Millisecond)
	anchor := client.Now().AddDate(0, 0, 10)

	subscription := must[*cashier.Subscription](t)(cashier.For(user).NewSubscription("default", monthly).
		TrialUntil(trialEnd).
		AnchorBillingCycleOn(anchor).
		WithBillingThresholds(&stripe.SubscriptionCreateBillingThresholdsParams{AmountGTE: stripe.Int64(5000)}).
		WithMetadata(map[string]string{"source": "invite"}).
		WithCoupon("coupon_launch").
		WithPromotionCode("promo_friends").
		NoProrate().
		AllowPaymentFailures().
		Create(ctx, cashiertest.CardVisa))

	form := fake.LastRequest(t, "POST", "/v1/subscriptions").Form
	thresholds, _ := form["billing_thresholds"].(map[string]any)
	discounts, _ := form["discounts"].([]any)
	if form["trial_end"] != strconv.FormatInt(trialEnd.Unix(), 10) || form["billing_cycle_anchor"] != strconv.FormatInt(anchor.Unix(), 10) || thresholds["amount_gte"] != "5000" {
		t.Fatalf("Stripe got %v", form)
	}
	if len(discounts) != 2 || discounts[0].(map[string]any)["coupon"] != "coupon_launch" || discounts[1].(map[string]any)["promotion_code"] != "promo_friends" {
		t.Fatalf("Stripe got discounts %v", discounts)
	}
	if form["proration_behavior"] != cashier.ProrationNone || form["payment_behavior"] != cashier.PaymentBehaviorAllowIncomplete {
		t.Fatalf("Stripe got %v", form)
	}
	if metadata, _ := form["metadata"].(map[string]any); metadata["source"] != "invite" {
		t.Fatalf("Stripe got metadata %v", metadata)
	}
	// The trial is kept to the second, as Stripe keeps it.
	if !subscription.OnTrial(ctx) || !subscription.TrialEndsAt.Equal(trialEnd.Truncate(time.Second)) {
		t.Fatalf("the trial ends at %v", subscription.TrialEndsAt)
	}

	other := createUser(t, client, "abigail@laravel.com")
	must[*cashier.Subscription](t)(cashier.For(other).NewSubscription("default", monthly).DefaultIncomplete().Create(ctx, cashiertest.CardVisa))
	if form := fake.LastRequest(t, "POST", "/v1/subscriptions").Form; form["payment_behavior"] != cashier.PaymentBehaviorDefaultIncomplete {
		t.Fatalf("Stripe got %v", form)
	}
}

func TestASwapsOptionsReachStripe(t *testing.T) {
	client, fake := newApp(t)
	_, subscription := subscribed(t, client)
	ctx := client.Context()
	path := "/v1/subscriptions/" + subscription.StripeID
	anchor := client.Now().AddDate(0, 0, 10)

	subscription.WithCoupon("coupon_upgrade").
		AnchorBillingCycleOn(anchor).
		WithBillingThresholds(&stripe.SubscriptionUpdateBillingThresholdsParams{AmountGTE: stripe.Int64(9000)}).
		PendingIfPaymentFails().
		Prorate()
	if subscription.PaymentBehavior() != cashier.PaymentBehaviorPendingIfIncomplete || subscription.ProrateBehavior() != cashier.ProrationCreate {
		t.Fatalf("the next change is %s, %s", subscription.PaymentBehavior(), subscription.ProrateBehavior())
	}
	check(t, subscription.SwapAndInvoice(ctx, yearly))

	form := fake.LastRequest(t, "POST", path).Form
	thresholds, _ := form["billing_thresholds"].(map[string]any)
	discounts, _ := form["discounts"].([]any)
	if len(discounts) != 1 || discounts[0].(map[string]any)["coupon"] != "coupon_upgrade" || thresholds["amount_gte"] != "9000" {
		t.Fatalf("Stripe got %v", form)
	}
	if form["billing_cycle_anchor"] != strconv.FormatInt(anchor.Unix(), 10) || form["proration_behavior"] != cashier.ProrationAlwaysInvoice || form["trial_end"] != "now" {
		t.Fatalf("Stripe got %v", form)
	}
	// A pending update can't also resume a canceled subscription.
	if _, ok := form["cancel_at_period_end"]; ok || form["payment_behavior"] != cashier.PaymentBehaviorPendingIfIncomplete {
		t.Fatalf("Stripe got %v", form)
	}

	subscription.WithPromotionCode("promo_back").SetPaymentBehavior(cashier.PaymentBehaviorErrorIfIncomplete).SetProrationBehavior(cashier.ProrationNone)
	check(t, subscription.Swap(ctx, monthly))
	form = fake.LastRequest(t, "POST", path).Form
	discounts, _ = form["discounts"].([]any)
	if len(discounts) != 1 || discounts[0].(map[string]any)["promotion_code"] != "promo_back" || form["cancel_at_period_end"] != "false" {
		t.Fatalf("Stripe got %v", form)
	}
	if form["payment_behavior"] != cashier.PaymentBehaviorErrorIfIncomplete || form["proration_behavior"] != cashier.ProrationNone {
		t.Fatalf("Stripe got %v", form)
	}
}
