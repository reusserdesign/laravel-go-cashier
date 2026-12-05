// Package cashier is Stripe billing for Laravel for Go, after Laravel Cashier
// (Stripe): customers, payment methods, subscriptions with several prices,
// quantities, trials, swaps, cancellation and resumption, Checkout, invoices,
// one-off charges and refunds, metered billing, taxes, and the webhook that
// keeps the subscriptions table in step with Stripe.
//
// Install it in bootstrap/app.go for the application's user type, and embed
// [Customer] in that type for the stripe_id, pm_type, pm_last_four and
// trial_ends_at columns:
//
//	Packages: []laravel.Package{cashier.New[models.User]()},
//
//	type User struct {
//		ID int64 `json:"id"`
//		// ...
//		cashier.Customer
//	}
//
// Then bill a user through [For]:
//
//	subscription, err := cashier.For(&user).NewSubscription("default", "price_monthly").Create(r, paymentMethod)
package cashier

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"log/slog"
	"strings"

	"github.com/stripe/stripe-go/v87"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/routing"

	"github.com/reusserdesign/laravel-go-cashier/migrations"
)

//go:embed views
var viewsFS embed.FS

// Version is the Laravel Cashier release this package follows.
const Version = "16.11.0"

// Cashier is the package, for the application's user type U. U must embed
// [Customer], or otherwise have the methods its pointer gets from it.
type Cashier[U any] struct {
	configure []func(cfg *Config)
}

// New returns the package. Each configure function changes the settings read
// from the environment.
func New[U any](configure ...func(cfg *Config)) *Cashier[U] {
	return &Cashier[U]{configure: configure}
}

// Service is Cashier's state that doesn't depend on the user type: its
// settings and Stripe client. Handlers, jobs and commands reach it with
// [From].
type Service struct {
	config Config
	client *stripe.Client
	// findBillable returns the user whose stripe_id is id, for code that
	// doesn't know the user type, such as [Payment.Customer].
	findBillable func(ctx context.Context, id string) (any, error)
	// findOwner returns the user whose key is id, for subscriptions.
	findOwner func(ctx context.Context, id int64) (Owner, error)
}

// From returns the Service that ctx's application installed. It panics when
// the application didn't install Cashier.
func From(ctx context.Context) *Service {
	return laravel.ServicesOf[*Service](ctx)
}

// Stripe returns the Stripe client that ctx's application set up with
// STRIPE_SECRET, as Laravel Cashier's Cashier::stripe does.
func Stripe(ctx context.Context) *stripe.Client {
	return From(ctx).client
}

// Config returns the settings.
func (s *Service) Config() *Config {
	return &s.config
}

// Client returns the Stripe client.
func (s *Service) Client() *stripe.Client {
	return s.client
}

// FindBillable returns the user whose stripe_id is stripeID, or nil when
// there's none, as Cashier::findBillable does. The result is a *U for the
// user type Cashier was installed for.
func (s *Service) FindBillable(ctx context.Context, stripeID string) (any, error) {
	if stripeID == "" {
		return nil, nil
	}

	return s.findBillable(ctx, stripeID)
}

// FormatAmount formats amount, in currency's smallest unit, for display, as
// Cashier::formatAmount does. An empty currency is the configured one.
func (s *Service) FormatAmount(amount int64, currency string) string {
	if currency == "" {
		currency = s.config.Currency
	}
	if s.config.FormatAmount != nil {
		return s.config.FormatAmount(amount, currency, s.config.CurrencyLocale)
	}

	return formatCents(amount, currency)
}

// newClient builds the Stripe client the settings describe.
func newClient(cfg *Config) *stripe.Client {
	backends := cfg.Backends
	if backends == nil {
		backendConfig := &stripe.BackendConfig{
			LeveledLogger:     slogLogger{},
			MaxNetworkRetries: stripe.Int64(cfg.MaxNetworkRetries),
		}
		if cfg.APIBase != "" {
			backendConfig.URL = stripe.String(strings.TrimRight(cfg.APIBase, "/"))
		}
		backends = stripe.NewBackendsWithConfig(backendConfig)
	}

	return stripe.NewClient(cfg.Secret, stripe.WithBackends(backends))
}

// Register installs the package. Its routes, under CASHIER_PATH:
//
//	GET  /stripe/payment/{id}   cashier.payment, confirm a payment that needs it
//	POST /stripe/webhook        cashier.webhook, Stripe's webhooks
//
// Both are bare routes, outside the web group's session and CSRF middleware,
// as in Laravel Cashier.
func (c *Cashier[U]) Register(app *laravel.Registrar) error {
	cfg := configFromEnv(app.Env())
	for _, change := range c.configure {
		change(&cfg)
	}
	if err := checkUserType[U](); err != nil {
		return err
	}

	service := &Service{
		config: cfg,
		client: newClient(&cfg),
		findBillable: func(ctx context.Context, id string) (any, error) {
			user, err := findBillable[U](ctx, id)
			if user == nil {
				return nil, err
			}

			return user, err
		},
		findOwner: findOwnerOf[U],
	}

	app.Services(c)
	app.Services(service)
	app.Migrations(migrations.All...)
	app.Commands(&WebhookCommand{})
	views, err := fs.Sub(viewsFS, "views")
	if err != nil {
		return err
	}
	app.Views("cashier", views)

	if cfg.RegisterRoutes {
		prefix := "/" + strings.Trim(cfg.Path, "/")
		app.Bare(func(route *routing.Router, _ *config.Config) {
			route.Get(prefix+"/payment/{id}", c.ShowPayment).Middleware(VerifyRedirectURL{}).Name("cashier.payment")
			route.Post(prefix+"/webhook", c.Webhook).Name("cashier.webhook")
		})
	}

	return nil
}

var _ laravel.Package = (*Cashier[struct{ Customer }])(nil)

// slogLogger sends the Stripe client's log lines to the application's
// logger, with the request's context.
type slogLogger struct{}

func (slogLogger) Debugf(ctx context.Context, format string, v ...any) {
	slog.DebugContext(ctx, fmt.Sprintf(format, v...), "package", "cashier")
}

func (slogLogger) Infof(ctx context.Context, format string, v ...any) {
	slog.DebugContext(ctx, fmt.Sprintf(format, v...), "package", "cashier")
}

func (slogLogger) Warnf(ctx context.Context, format string, v ...any) {
	slog.WarnContext(ctx, fmt.Sprintf(format, v...), "package", "cashier")
}

// Errorf logs at debug level too: the error is returned to the caller, which
// decides whether it matters, such as a lookup for an ID Stripe doesn't know.
func (slogLogger) Errorf(ctx context.Context, format string, v ...any) {
	slog.DebugContext(ctx, fmt.Sprintf(format, v...), "package", "cashier")
}
