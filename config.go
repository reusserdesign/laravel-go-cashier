package cashier

import (
	"context"
	"time"

	"github.com/stripe/stripe-go/v87"

	"go.laravel.com/config"
)

// Config is Cashier's settings. Register reads them from the environment,
// then hands them to each function given to [New]:
//
//	cashier.New[models.User](func(cfg *cashier.Config) {
//		cfg.CalculateTaxes = true
//	})
type Config struct {
	// Key is the publishable key, which Stripe.js uses in the browser.
	// STRIPE_KEY sets it.
	Key string
	// Secret is the secret key Cashier calls Stripe's API with. STRIPE_SECRET
	// sets it.
	Secret string
	// Path is where Cashier's routes live: stripe unless CASHIER_PATH sets it,
	// so the webhook is POST /stripe/webhook.
	Path string

	// Webhook is how Cashier checks and answers Stripe's webhooks.
	Webhook WebhookConfig

	// Currency is the currency of charges, balances and invoices that don't
	// name one. CASHIER_CURRENCY sets it, usd unless set.
	Currency string
	// CurrencyLocale is CASHIER_CURRENCY_LOCALE, en unless set. The built-in
	// formatter writes amounts the English way; set FormatAmount to format
	// for another locale.
	CurrencyLocale string
	// FormatAmount, when set, formats every amount Cashier shows, after
	// Laravel Cashier's Cashier::formatCurrencyUsing. It receives the amount
	// in the currency's smallest unit, the currency, and CurrencyLocale.
	FormatAmount func(amount int64, currency, locale string) string

	// PaymentNotification emails a user whose payment needs extra
	// confirmation, when Stripe sends invoice.payment_action_required.
	// CASHIER_PAYMENT_NOTIFICATION turns it on. The user type must implement
	// mail.Recipient.
	PaymentNotification bool

	// RegisterRoutes adds the webhook and payment routes. Turn it off, as
	// Laravel Cashier's Cashier::ignoreRoutes does, to define them yourself
	// with [Cashier.Webhook] and [Cashier.ShowPayment].
	RegisterRoutes bool
	// DeactivatePastDue treats past_due subscriptions as inactive. Turn it
	// off, as Cashier::keepPastDueSubscriptionsActive does, to keep them.
	DeactivatePastDue bool
	// DeactivateIncomplete treats incomplete subscriptions as inactive. Turn
	// it off, as Cashier::keepIncompleteSubscriptionsActive does, to keep them.
	DeactivateIncomplete bool
	// CalculateTaxes turns on Stripe Tax for new subscriptions, checkouts and
	// invoices, as Cashier::calculateTaxes does.
	CalculateTaxes bool

	// APIBase is the URL of Stripe's API: https://api.stripe.com unless
	// STRIPE_API_BASE sets it, such as to a cashiertest fake or stripe-mock.
	APIBase string
	// Backends, when set, replaces the HTTP backends Cashier's Stripe client
	// uses, and APIBase is ignored.
	Backends *stripe.Backends
	// MaxNetworkRetries is how often the Stripe client retries a request that
	// failed for a network reason: 2, as Stripe's libraries default to.
	MaxNetworkRetries int64
}

// WebhookConfig is how Cashier checks and answers Stripe's webhooks.
type WebhookConfig struct {
	// Secret is the endpoint's signing secret. STRIPE_WEBHOOK_SECRET sets it.
	// Without one, webhooks aren't verified, as in Laravel Cashier: set it in
	// production.
	Secret string
	// Tolerance is how far a signature's time may be from now:
	// STRIPE_WEBHOOK_TOLERANCE seconds, 300 unless set.
	Tolerance time.Duration
	// Events are the events cashier:webhook subscribes the endpoint to.
	Events []string
	// NewSubscriptionType names a subscription created outside Cashier, such
	// as in Stripe's dashboard, that carries no type in its metadata, from the
	// webhook's payload. Subscriptions are named default unless it's set.
	NewSubscriptionType func(ctx context.Context, payload map[string]any) string
}

// DefaultWebhookEvents are the events Cashier handles, which cashier:webhook
// subscribes a new endpoint to.
var DefaultWebhookEvents = []string{
	"customer.subscription.created",
	"customer.subscription.updated",
	"customer.subscription.deleted",
	"customer.updated",
	"customer.deleted",
	"payment_method.automatically_updated",
	"invoice.payment_action_required",
	"invoice.payment_succeeded",
}

func configFromEnv(env *config.Env) Config {
	return Config{
		Key:    env.String("STRIPE_KEY", ""),
		Secret: env.String("STRIPE_SECRET", ""),
		Path:   env.String("CASHIER_PATH", "stripe"),
		Webhook: WebhookConfig{
			Secret:    env.String("STRIPE_WEBHOOK_SECRET", ""),
			Tolerance: time.Duration(env.Int("STRIPE_WEBHOOK_TOLERANCE", 300)) * time.Second,
			Events:    append([]string(nil), DefaultWebhookEvents...),
		},
		Currency:             env.String("CASHIER_CURRENCY", "usd"),
		CurrencyLocale:       env.String("CASHIER_CURRENCY_LOCALE", "en"),
		PaymentNotification:  env.Bool("CASHIER_PAYMENT_NOTIFICATION", false),
		RegisterRoutes:       true,
		DeactivatePastDue:    true,
		DeactivateIncomplete: true,
		APIBase:              env.String("STRIPE_API_BASE", ""),
		MaxNetworkRetries:    2,
	}
}
