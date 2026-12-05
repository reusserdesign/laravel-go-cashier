package cashier

import (
	"context"
	"flag"

	"github.com/stripe/stripe-go/v87"

	"go.laravel.com/console"
	"go.laravel.com/urls"
)

// WebhookCommand is cashier:webhook, which creates the Stripe webhook
// endpoint that sends Cashier the events it handles.
type WebhookCommand struct {
	disabled   bool
	url        string
	apiVersion string
}

// Name is cashier:webhook.
func (*WebhookCommand) Name() string { return "cashier:webhook" }

// Description describes the command.
func (*WebhookCommand) Description() string {
	return "Create the Stripe webhook to interact with Cashier"
}

// Flags are --disabled, --url and --api-version.
func (c *WebhookCommand) Flags(f *flag.FlagSet) {
	f.BoolVar(&c.disabled, "disabled", false, "Immediately disable the webhook after creation")
	f.StringVar(&c.url, "url", "", "The URL endpoint for the webhook")
	f.StringVar(&c.apiVersion, "api-version", "", "The Stripe API version the webhook should use")
}

// Run creates the endpoint, for the cashier.webhook route unless --url names
// another.
func (c *WebhookCommand) Run(ctx context.Context, out *console.Console) error {
	service := From(ctx)
	endpoint := c.url
	if endpoint == "" {
		var err error
		if endpoint, err = urls.Route(ctx, "cashier.webhook"); err != nil {
			return err
		}
	}
	events := service.config.Webhook.Events
	if len(events) == 0 {
		events = DefaultWebhookEvents
	}
	version := c.apiVersion
	if version == "" {
		version = stripe.APIVersion
	}
	created, err := service.client.V1WebhookEndpoints.Create(ctx, &stripe.WebhookEndpointCreateParams{
		EnabledEvents: stripe.StringSlice(events),
		URL:           stripe.String(endpoint),
		APIVersion:    stripe.String(version),
	})
	if err != nil {
		return err
	}
	out.Info("The Stripe webhook was created successfully. Retrieve the webhook secret in your Stripe dashboard and define it as an environment variable.")

	if c.disabled {
		if _, err := service.client.V1WebhookEndpoints.Update(ctx, created.ID, &stripe.WebhookEndpointUpdateParams{Disabled: stripe.Bool(true)}); err != nil {
			return err
		}
		out.Info("The Stripe webhook was disabled as requested. You may enable the webhook via the Stripe dashboard when needed.")
	}

	return nil
}
