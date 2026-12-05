package cashiertest

import (
	"encoding/json"
	"testing"
	"time"

	"go.laravel.com/laraveltest"
	"go.laravel.com/webtest"

	cashier "github.com/reusserdesign/laravel-go-cashier"
)

// WebhookSecret is the signing secret to give STRIPE_WEBHOOK_SECRET in tests
// that post webhooks with [PostWebhook].
const WebhookSecret = "whsec_cashiertest"

// Event returns the JSON of a Stripe event of eventType about object, such
// as a subscription from [Fake.Object].
func Event(eventType string, object map[string]any) []byte {
	payload, err := json.Marshal(map[string]any{
		"id": "evt_cashiertest", "object": "event", "type": eventType, "api_version": "cashiertest",
		"created": time.Now().Unix(), "livemode": false, "data": map[string]any{"object": object},
	})
	if err != nil {
		panic(err)
	}

	return payload
}

// PostWebhook posts payload to the cashier.webhook route, signed with
// [WebhookSecret] at the client's current time, as Stripe sends webhooks.
func PostWebhook(t testing.TB, client *laraveltest.Client, payload []byte) *webtest.Response {
	t.Helper()
	signature := cashier.SignPayload(payload, WebhookSecret, client.Now())

	return client.WithHeader("Stripe-Signature", signature).PostBody(client.Route("cashier.webhook"), "application/json", payload)
}

// Webhook posts an event of eventType about the fake's object of kind with
// id, such as customer.subscription.updated about a subscription, as Stripe
// would after a change.
func (f *Fake) Webhook(t testing.TB, client *laraveltest.Client, eventType, kind, id string) *webtest.Response {
	t.Helper()
	object := f.Object(kind, id)
	if object == nil {
		t.Fatalf("cashiertest: the fake has no %s %s", kind, id)
	}

	return PostWebhook(t, client, Event(eventType, object))
}
