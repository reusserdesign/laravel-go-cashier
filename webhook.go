package cashier

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/stripe/stripe-go/v87"

	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/event"
	"go.laravel.com/mail"
	"go.laravel.com/model"
	"go.laravel.com/notification"
	"go.laravel.com/urls"
	"go.laravel.com/web"
)

// maxWebhookBytes bounds a webhook's body. Stripe's events are far smaller.
const maxWebhookBytes = 1 << 20

// WebhookReceived is dispatched for every webhook Stripe sends that passes
// the signature check, handled by Cashier or not. Listen for it to handle
// other events:
//
//	event.Listen(func(ctx context.Context, e cashier.WebhookReceived) error {
//		if e.Type() == "invoice.paid" { ... }
//		return nil
//	})
type WebhookReceived struct {
	// Payload is the event's JSON, decoded.
	Payload map[string]any `json:"payload"`
}

// Type is the event's type, such as customer.subscription.updated.
func (e WebhookReceived) Type() string { return eventType(e.Payload) }

// WebhookHandled is dispatched after Cashier handles one of the events it
// knows.
type WebhookHandled struct {
	Payload map[string]any `json:"payload"`
}

// Type is the event's type.
func (e WebhookHandled) Type() string { return eventType(e.Payload) }

func eventType(payload map[string]any) string {
	kind, _ := payload["type"].(string)

	return kind
}

// ErrInvalidSignature is a webhook whose Stripe-Signature header doesn't
// match its body.
var ErrInvalidSignature = errors.New("cashier: the webhook's signature is invalid")

// VerifySignature checks a webhook's Stripe-Signature header against its
// body with the endpoint's secret, allowing tolerance between the time it was
// signed and now, as Stripe's libraries do.
func VerifySignature(payload []byte, header, secret string, tolerance time.Duration, now time.Time) error {
	var timestamp int64
	var signatures [][]byte
	for part := range strings.SplitSeq(header, ",") {
		key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		switch key {
		case "t":
			parsed, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				return ErrInvalidSignature
			}
			timestamp = parsed
		case "v1":
			signature, err := hex.DecodeString(value)
			if err == nil {
				signatures = append(signatures, signature)
			}
		}
	}
	if timestamp == 0 || len(signatures) == 0 {
		return ErrInvalidSignature
	}
	if tolerance > 0 && now.Sub(time.Unix(timestamp, 0)).Abs() > tolerance {
		return errors.New("cashier: the webhook's timestamp is outside the tolerance zone")
	}
	expected := computeSignature(time.Unix(timestamp, 0), payload, secret)
	for _, signature := range signatures {
		if hmac.Equal(expected, signature) {
			return nil
		}
	}

	return ErrInvalidSignature
}

// computeSignature is Stripe's v1 signature of payload signed at t.
func computeSignature(t time.Time, payload []byte, secret string) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(t.Unix(), 10)))
	mac.Write([]byte("."))
	mac.Write(payload)

	return mac.Sum(nil)
}

// SignPayload returns the Stripe-Signature header Stripe would send with
// payload, signed with secret at t, for tests.
func SignPayload(payload []byte, secret string, t time.Time) string {
	return "t=" + strconv.FormatInt(t.Unix(), 10) + ",v1=" + hex.EncodeToString(computeSignature(t, payload, secret))
}

// Webhook answers POST /stripe/webhook: it checks the signature when
// STRIPE_WEBHOOK_SECRET is set, dispatches [WebhookReceived], keeps the
// subscriptions table and users' billing columns in step with the events
// Cashier knows, then dispatches [WebhookHandled].
func (c *Cashier[U]) Webhook(r *web.Request) *web.Response {
	body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxWebhookBytes))
	if err != nil {
		return web.Abort(http.StatusRequestEntityTooLarge)
	}
	cfg := From(r).config
	if cfg.Webhook.Secret != "" {
		err := VerifySignature(body, r.Header.Get("Stripe-Signature"), cfg.Webhook.Secret, cfg.Webhook.Tolerance, date.Now(r))
		if err != nil {
			return web.Abortf(http.StatusForbidden, "%s", err.Error())
		}
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return web.Abort(http.StatusBadRequest)
	}
	var stripeEvent stripe.Event
	if err := json.Unmarshal(body, &stripeEvent); err != nil || stripeEvent.Data == nil {
		return web.Abort(http.StatusBadRequest)
	}

	if err := event.Dispatch(r, WebhookReceived{Payload: payload}); err != nil {
		return web.Fail(err)
	}
	handle, ok := c.webhookHandlers()[eventType(payload)]
	if !ok {
		return web.Text("")
	}
	hook := &webhookEvent{payload: payload, object: stripeEvent.Data.Object, raw: stripeEvent.Data.Raw}
	if err := handle(r, hook); err != nil {
		return web.Fail(err)
	}
	if err := event.Dispatch(r, WebhookHandled{Payload: payload}); err != nil {
		return web.Fail(err)
	}

	return web.Text("Webhook Handled")
}

// webhookEvent is an event being handled: the whole payload, and its
// data.object both as a map, to tell missing keys from null ones, and raw.
type webhookEvent struct {
	payload map[string]any
	object  map[string]any
	raw     json.RawMessage
}

func (e *webhookEvent) string(key string) string {
	value, _ := e.object[key].(string)

	return value
}

// path reads a nested value of data.object, such as
// parent.subscription_details.subscription.
func (e *webhookEvent) path(keys ...string) any {
	var current any = e.object
	for _, key := range keys {
		m, ok := current.(map[string]any)
		if !ok {
			return nil
		}
		current = m[key]
	}

	return current
}

type webhookHandler func(ctx context.Context, e *webhookEvent) error

func (c *Cashier[U]) webhookHandlers() map[string]webhookHandler {
	return map[string]webhookHandler{
		"customer.subscription.created":        c.handleSubscriptionCreated,
		"customer.subscription.updated":        c.handleSubscriptionUpdated,
		"customer.subscription.deleted":        c.handleSubscriptionDeleted,
		"customer.updated":                     c.handleCustomerUpdated,
		"customer.deleted":                     c.handleCustomerDeleted,
		"payment_method.automatically_updated": c.handlePaymentMethodUpdated,
		"invoice.payment_action_required":      c.handleInvoicePaymentActionRequired,
		"invoice.payment_succeeded":            c.handleInvoicePaymentSucceeded,
	}
}

// subscriptionType names a subscription from its metadata's type, or its
// legacy name, or NewSubscriptionType.
func subscriptionType(ctx context.Context, e *webhookEvent) string {
	for _, key := range []string{"type", "name"} {
		if value, ok := e.path("metadata", key).(string); ok && value != "" {
			return value
		}
	}
	if newType := From(ctx).config.Webhook.NewSubscriptionType; newType != nil {
		return newType(ctx, e.payload)
	}

	return DefaultType
}

func (c *Cashier[U]) handleSubscriptionCreated(ctx context.Context, e *webhookEvent) error {
	var data stripe.Subscription
	if err := json.Unmarshal(e.raw, &data); err != nil {
		return err
	}
	user, err := findBillable[U](ctx, e.string("customer"))
	if err != nil || user == nil {
		return err
	}
	billable := forAny(user)
	userID, err := billable.key()
	if err != nil {
		return err
	}
	exists, err := model.Query[Subscription]().WhereEq("user_id", userID).WhereEq("stripe_id", data.ID).Exists(ctx)
	if err != nil {
		return err
	}
	if !exists && data.Items != nil && len(data.Items.Data) > 0 {
		values := subscriptionValues(&data)
		values["user_id"] = userID
		values["type"] = subscriptionType(ctx, e)
		values["trial_ends_at"] = nil
		if data.TrialEnd != 0 {
			values["trial_ends_at"] = time.Unix(data.TrialEnd, 0).UTC()
		}
		values["ends_at"] = nil
		subscription, _, err := model.UpdateOrCreate[Subscription](ctx, db.Values{"stripe_id": data.ID}, values)
		if err != nil {
			return err
		}
		if err := subscription.syncItems(ctx, &data, false); err != nil {
			return err
		}
	}

	// A subscription ends the user's generic trial.
	if billable.customer.TrialEndsAt != nil {
		return billable.save(ctx, db.Values{"trial_ends_at": nil})
	}

	return nil
}

// subscriptionValues are the status, price and quantity columns of a Stripe
// subscription.
func subscriptionValues(data *stripe.Subscription) db.Values {
	values := db.Values{"stripe_status": string(data.Status), "stripe_price": nil, "quantity": nil}
	if data.Items != nil && len(data.Items.Data) == 1 {
		first := data.Items.Data[0]
		values["stripe_price"] = first.Price.ID
		values["quantity"] = quantityPointer(first)
	}

	return values
}

func (c *Cashier[U]) handleSubscriptionUpdated(ctx context.Context, e *webhookEvent) error {
	var data stripe.Subscription
	if err := json.Unmarshal(e.raw, &data); err != nil {
		return err
	}
	user, err := findBillable[U](ctx, e.string("customer"))
	if err != nil || user == nil {
		return err
	}
	userID, err := forAny(user).key()
	if err != nil {
		return err
	}
	subscription, err := model.Query[Subscription]().WhereEq("user_id", userID).WhereEq("stripe_id", data.ID).First(ctx)
	found := err == nil
	if err != nil && !db.IsNotFound(err) {
		return err
	}

	if data.Status == stripe.SubscriptionStatusIncompleteExpired {
		if !found {
			return nil
		}
		if _, err := model.Query[SubscriptionItem]().WhereEq("subscription_id", subscription.ID).Delete(ctx); err != nil {
			return err
		}

		return model.Delete(ctx, &subscription)
	}

	if !found {
		subscription = Subscription{UserID: userID, StripeID: data.ID, Type: subscriptionType(ctx, e)}
	}
	values := subscriptionValues(&data)
	if _, ok := e.object["status"]; !ok {
		delete(values, "stripe_status")
		if !found {
			values["stripe_status"] = ""
		}
	}
	if _, ok := e.object["trial_end"]; ok {
		values["trial_ends_at"] = nil
		if data.TrialEnd != 0 {
			trialEnd := time.Unix(data.TrialEnd, 0).UTC()
			values["trial_ends_at"] = trialEnd
			subscription.TrialEndsAt = &trialEnd
		} else {
			subscription.TrialEndsAt = nil
		}
	}
	switch {
	case data.CancelAtPeriodEnd:
		if subscription.OnTrial(ctx) {
			values["ends_at"] = *subscription.TrialEndsAt
		} else {
			values["ends_at"] = latestPeriodEnd(&data)
		}
	case data.CancelAt != 0:
		values["ends_at"] = time.Unix(data.CancelAt, 0).UTC()
	case data.CanceledAt != 0:
		values["ends_at"] = time.Unix(data.CanceledAt, 0).UTC()
	default:
		values["ends_at"] = nil
	}

	if found {
		err = subscription.save(ctx, values)
	} else {
		subscription, _, err = model.UpdateOrCreate[Subscription](ctx, db.Values{"stripe_id": data.ID}, mergeValues(db.Values{
			"user_id": userID, "type": subscription.Type,
		}, values))
	}
	if err != nil {
		return err
	}
	if _, ok := e.object["items"]; ok && data.Items != nil {
		return subscription.syncItems(ctx, &data, false)
	}

	return nil
}

// latestPeriodEnd is the latest end of the current period of a Stripe
// subscription's items, or nil.
func latestPeriodEnd(data *stripe.Subscription) *time.Time {
	var latest int64
	if data.Items != nil {
		for _, item := range data.Items.Data {
			latest = max(latest, item.CurrentPeriodEnd)
		}
	}
	if latest == 0 {
		return nil
	}
	t := time.Unix(latest, 0).UTC()

	return &t
}

func mergeValues(a, b db.Values) db.Values {
	for key, value := range b {
		a[key] = value
	}

	return a
}

func (c *Cashier[U]) handleSubscriptionDeleted(ctx context.Context, e *webhookEvent) error {
	user, err := findBillable[U](ctx, e.string("customer"))
	if err != nil || user == nil {
		return err
	}
	subscriptions, err := forAny(user).Subscriptions(ctx)
	if err != nil {
		return err
	}
	for i := range subscriptions {
		if subscriptions[i].StripeID == e.string("id") {
			if err := subscriptions[i].markAsCanceledSkippingTrial(ctx); err != nil {
				return err
			}
		}
	}

	return nil
}

// markAsCanceledSkippingTrial ends the subscription and its trial now.
func (s *Subscription) markAsCanceledSkippingTrial(ctx context.Context) error {
	return s.save(ctx, db.Values{"stripe_status": StatusCanceled, "ends_at": date.Now(ctx), "trial_ends_at": nil})
}

func (c *Cashier[U]) handleCustomerUpdated(ctx context.Context, e *webhookEvent) error {
	user, err := findBillable[U](ctx, e.string("id"))
	if err != nil || user == nil {
		return err
	}

	return forAny(user).UpdateDefaultPaymentMethodFromStripe(ctx)
}

func (c *Cashier[U]) handleCustomerDeleted(ctx context.Context, e *webhookEvent) error {
	user, err := findBillable[U](ctx, e.string("id"))
	if err != nil || user == nil {
		return err
	}
	billable := forAny(user)
	subscriptions, err := billable.Subscriptions(ctx)
	if err != nil {
		return err
	}
	for i := range subscriptions {
		if err := subscriptions[i].markAsCanceledSkippingTrial(ctx); err != nil {
			return err
		}
	}

	return billable.save(ctx, db.Values{"stripe_id": nil, "trial_ends_at": nil, "pm_type": nil, "pm_last_four": nil})
}

func (c *Cashier[U]) handlePaymentMethodUpdated(ctx context.Context, e *webhookEvent) error {
	user, err := findBillable[U](ctx, e.string("customer"))
	if err != nil || user == nil {
		return err
	}

	return forAny(user).UpdateDefaultPaymentMethodFromStripe(ctx)
}

// invoiceIsOnSessionCheckout reports whether a Checkout session made the
// invoice, whose customer is there to pay it.
func invoiceIsOnSessionCheckout(e *webhookEvent) bool {
	return truthy(e.path("metadata", "is_on_session_checkout")) ||
		truthy(e.path("parent", "subscription_details", "metadata", "is_on_session_checkout"))
}

func truthy(value any) bool {
	switch v := value.(type) {
	case string:
		return v != "" && v != "0" && v != "false"
	case bool:
		return v
	}

	return false
}

func (c *Cashier[U]) handleInvoicePaymentActionRequired(ctx context.Context, e *webhookEvent) error {
	if !From(ctx).config.PaymentNotification || invoiceIsOnSessionCheckout(e) {
		return nil
	}
	user, err := findBillable[U](ctx, e.string("customer"))
	if err != nil || user == nil {
		return err
	}
	if _, ok := any(user).(mail.Recipient); !ok {
		return nil
	}
	params := &stripe.InvoiceRetrieveParams{}
	params.AddExpand("payments")
	invoice, err := Stripe(ctx).V1Invoices.Retrieve(ctx, e.string("id"), params)
	if err != nil {
		return err
	}
	payment, err := latestPaymentOf(ctx, invoice)
	if err != nil || payment == nil {
		return err
	}

	url, err := urls.Route(ctx, "cashier.payment", "id", payment.ID())
	if err != nil {
		return err
	}

	return notification.Queue(ctx, ConfirmPayment[U]{PaymentID: payment.ID(), Amount: payment.Amount(ctx), URL: url}, user)
}

func (c *Cashier[U]) handleInvoicePaymentSucceeded(ctx context.Context, e *webhookEvent) error {
	if !invoiceIsOnSessionCheckout(e) {
		return nil
	}
	subscriptionID, _ := e.path("parent", "subscription_details", "subscription").(string)
	if subscriptionID == "" {
		return nil
	}
	user, err := findBillable[U](ctx, e.string("customer"))
	if err != nil || user == nil {
		return err
	}
	_, err = Stripe(ctx).V1Subscriptions.Update(ctx, subscriptionID, &stripe.SubscriptionUpdateParams{
		Metadata: map[string]string{"is_on_session_checkout": ""},
	})

	return err
}
