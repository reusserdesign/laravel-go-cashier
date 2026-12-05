# Cashier for Laravel for Go

Stripe billing for [Laravel for Go](https://go.laravel.com), after [Laravel Cashier (Stripe)](https://github.com/laravel/cashier-stripe): customers, payment methods, subscriptions with several prices, quantities, trials, swaps, cancellation and resumption, Stripe Checkout, invoices, one-off charges and refunds, metered billing through billing meters, Stripe Tax, the billing portal, and the webhook that keeps your database in step with Stripe.

It uses Laravel Cashier's table and column names (`subscriptions`, `subscription_items`, and `stripe_id`, `pm_type`, `pm_last_four`, `trial_ends_at` on `users`), so an application moving from PHP keeps its data. It's built on [stripe-go](https://github.com/stripe/stripe-go) v87.

## Install

```shell
go get github.com/reusserdesign/laravel-go-cashier
```

In `bootstrap/app.go`, install the package for your user type:

```go
import cashier "github.com/reusserdesign/laravel-go-cashier"

Packages: []laravel.Package{
	cashier.New[models.User](),
},
```

Embed `cashier.Customer` in the user model. It holds the billing columns, and gives `*User` what `cashier.For` needs. The user's key must be an integer, which subscriptions keep in `user_id`:

```go
type User struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
	// ...
	cashier.Customer
}
```

Then run the migrations, which add the columns to `users` and create the two tables:

```shell
laravel migrate
```

## Configuration

| Variable | Default | |
| --- | --- | --- |
| `STRIPE_KEY` | none | The publishable key, for Stripe.js on the payment page |
| `STRIPE_SECRET` | none | The secret key Cashier calls Stripe with |
| `STRIPE_WEBHOOK_SECRET` | none | The webhook endpoint's signing secret. Without it, webhooks aren't verified, as in Laravel Cashier: set it in production. |
| `STRIPE_WEBHOOK_TOLERANCE` | `300` | Seconds a webhook's signature may be from now |
| `CASHIER_PATH` | `stripe` | Where Cashier's routes live |
| `CASHIER_CURRENCY` | `usd` | |
| `CASHIER_CURRENCY_LOCALE` | `en` | Passed to `Config.FormatAmount` |
| `CASHIER_PAYMENT_NOTIFICATION` | `false` | Email customers whose payment needs confirming. The user type must implement `mail.Recipient`. |
| `STRIPE_API_BASE` | `https://api.stripe.com` | Another Stripe API, such as `cashiertest`'s fake or stripe-mock |

Laravel Cashier's static switches are settings, changed in code:

```go
cashier.New[models.User](func(cfg *cashier.Config) {
	cfg.CalculateTaxes = true          // Cashier::calculateTaxes()
	cfg.DeactivatePastDue = false      // Cashier::keepPastDueSubscriptionsActive()
	cfg.DeactivateIncomplete = false   // Cashier::keepIncompleteSubscriptionsActive()
	cfg.RegisterRoutes = false         // Cashier::ignoreRoutes()
	cfg.FormatAmount = myFormatter     // Cashier::formatCurrencyUsing()
	cfg.Backends = stripe.NewBackendsWithConfig(...) // any Stripe backend
})
```

The user type may implement the methods Laravel Cashier lets a model override: `StripeName`, `StripeEmail`, `StripePhone`, `StripeAddress`, `StripePreferredLocales`, `StripeMetadata`, `PreferredCurrency`, `TaxRates` and `PriceTaxRates`. Without them, the name, email and phone come from the user's `Name`, `Email` and `Phone` fields.

## Billing a user

`cashier.For(&user)` returns the user's `Billable`. Its methods take a context first, the request in a handler, and Stripe's typed parameters where Laravel Cashier takes an options array; pass `nil` for none.

```go
billable := cashier.For(&user)

// Subscriptions
subscription, err := billable.NewSubscription("default", "price_monthly").
	TrialDays(r, 14).
	WithCoupon("launch").
	Create(r, paymentMethodID)

subscribed, err := billable.Subscribed(r, "default", "")
err = subscription.Swap(r, "price_yearly")
err = subscription.IncrementQuantity(r, 1, "")
err = subscription.AddPrice(r, "price_seats", stripe.Int64(5), nil)
err = subscription.Cancel(r)
err = subscription.Resume(r)

// Payment methods
intent, err := billable.CreateSetupIntent(r, nil)
method, err := billable.UpdateDefaultPaymentMethod(r, paymentMethodID)

// One-off charges, Checkout, invoices
payment, err := billable.Charge(r, 1500, paymentMethodID, nil)
checkout, err := billable.Checkout(r, []cashier.CheckoutItem{{Price: "price_tshirt"}}, nil, nil)
return checkout.Redirect()
invoices, err := billable.Invoices(r, false, nil)

// Metered billing
_, err = subscription.ReportUsage(r, 15, time.Time{}, "")
```

A payment that needs the customer, such as for 3D Secure, comes back as a `*cashier.IncompletePaymentError`. Send the customer to the payment page to finish it:

```go
var incomplete *cashier.IncompletePaymentError
if errors.As(err, &incomplete) {
	return web.RedirectRoute("cashier.payment", "id", incomplete.Payment.ID())
}
```

Laravel Cashier's query scopes are scope functions for `model.Query`, such as `model.Query[cashier.Subscription]().Scope(cashier.ActiveScope(r))`.

## Routes

| Route | Name | |
| --- | --- | --- |
| `GET /stripe/payment/{id}` | `cashier.payment` | The page where a customer confirms a payment. Its `redirect` parameter must stay on the site. |
| `POST /stripe/webhook` | `cashier.webhook` | Stripe's webhooks |

Both are bare routes, outside the web group's session and CSRF middleware. Override the payment page at `resources/views/vendor/cashier/payment.html`; it receives a `cashier.PaymentPage`.

## Webhooks

Create the endpoint in Stripe, subscribed to the events Cashier handles, then put its signing secret in `STRIPE_WEBHOOK_SECRET`:

```shell
laravel cashier:webhook [--url=...] [--api-version=...] [--disabled]
```

Cashier handles `customer.subscription.created`, `.updated` and `.deleted`, `customer.updated`, `customer.deleted`, `payment_method.automatically_updated`, `invoice.payment_action_required` and `invoice.payment_succeeded`. Every verified webhook dispatches `cashier.WebhookReceived`, and each handled one `cashier.WebhookHandled`; listen for them with `event.Listen` to handle other events.

## Testing an application

`cashiertest` runs a fake Stripe API in the test process. It keeps customers, subscriptions, invoices and the rest in memory, knows Stripe's test payment methods (`cashiertest.CardVisa`, `CardDeclined`, `CardThreeDSecure`), records requests, and signs webhooks:

```go
func TestSubscribing(t *testing.T) {
	stripe := cashiertest.New(t)
	stripe.AddPrice(cashiertest.Price{ID: "price_monthly", Product: "prod_app", UnitAmount: 1000})
	client := laraveltest.New(t, bootstrap.Options(), laraveltest.Env(stripe.Env()))
	user := factory.Create[models.User](client)

	_, err := cashier.For(&user).NewSubscription("default", "price_monthly").Create(client.Context(), cashiertest.CardVisa)
	// ...
	form := stripe.LastRequest(t, "POST", "/v1/subscriptions").Form

	// Stripe changed the subscription; tell the application, as Stripe would.
	stripe.Webhook(t, client, "customer.subscription.updated", "subscription", subscriptionID)
}
```

Set `STRIPE_WEBHOOK_SECRET` to `cashiertest.WebhookSecret` in tests that post webhooks.

## Differences from Laravel Cashier

- Billing is a helper, `cashier.For(&user)`, rather than a trait, and the user embeds `cashier.Customer`. Subscriptions are queried through it (`Subscriptions`, `Subscription`) rather than a `subscriptions` relationship on the user.
- Options arrays are stripe-go's typed parameters. Values Cashier sets, such as the customer and proration behavior, fill in what the parameters leave unset.
- Invoices have no PDF rendering, `downloadInvoice` or invoice view: list them and link to Stripe's `HostedInvoiceURL` or `InvoicePDF`. The `CASHIER_INVOICE_RENDERER`, `CASHIER_PAPER` and `CASHIER_REMOTE_ENABLED` settings don't exist.
- `cursorPaginateInvoices` isn't ported; pass `StartingAfter` and `EndingBefore` in `stripe.InvoiceListParams`.
- Amounts are formatted the English way (`$10.00`) unless `Config.FormatAmount` is set; Go has no `intl`.
- `CASHIER_LOGGER` doesn't exist: the Stripe client logs through the application's `slog` logger, at debug level for requests and errors (which are returned to the caller).
- Webhooks are handled by Cashier itself; to handle other events, listen for `WebhookReceived` instead of extending the controller. Subscriptions created by webhook take their type from `Config.Webhook.NewSubscriptionType`, as `newSubscriptionType` does. Signatures are checked against the application's clock.
- With Stripe Tax, the customer's IP address and estimated address (`WithTaxIPAddress`, `WithTaxAddress`) go to invoice previews, the only call Stripe's current API takes them on.
- `STRIPE_API_BASE` is new, replacing `Cashier::$apiBaseUrl`.
- The payment page keeps Laravel Cashier's Vue and Stripe.js page; its strings aren't translated.

## Testing this package

```shell
go test -race ./...
```

The tests run against `cashiertest`'s fake on SQLite in memory. Set `CASHIER_TEST_DATABASE_URL` to run them on PostgreSQL or MySQL, as CI does; they wipe that database.

## License

MIT. The payment page is translated from Laravel Cashier's, Copyright (c) Taylor Otwell, under the MIT license.
