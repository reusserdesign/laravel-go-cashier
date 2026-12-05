package cashiertest

import (
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// outcome is what happens to a payment with a payment method.
func outcome(paymentMethod string) string {
	switch paymentMethod {
	case "":
		return "requires_payment_method"
	case CardDeclined:
		return "requires_payment_method"
	case CardThreeDSecure:
		return "requires_action"
	}

	return "succeeded"
}

func declined() *apiError {
	return &apiError{status: http.StatusPaymentRequired, kind: "card_error", code: "card_declined", msg: "Your card was declined."}
}

// Payment intents.

func (f *Fake) newPaymentIntent(amount int64, currency, customer, paymentMethod, status string) map[string]any {
	id := f.newID("pi")
	intent := map[string]any{
		"id": id, "object": "payment_intent", "amount": amount, "currency": currency,
		"customer": nilIfEmpty(customer), "payment_method": nilIfEmpty(paymentMethod), "status": status,
		"client_secret": id + "_secret_fake", "payment_method_types": []any{"card"}, "created": f.unix(),
	}

	return f.put("payment_intent", intent)
}

func (f *Fake) createPaymentIntent(form map[string]any) (any, *apiError) {
	amount := toInt(form["amount"])
	if amount <= 0 {
		return nil, invalid("Missing required param: amount.")
	}
	customer := str(form, "customer")
	if customer != "" {
		if _, err := f.find("customer", customer); err != nil {
			return nil, err
		}
	}
	paymentMethod := str(form, "payment_method")
	status := "requires_payment_method"
	if paymentMethod != "" {
		status = "requires_confirmation"
	}
	if str(form, "confirm") == "true" {
		if paymentMethod == CardDeclined {
			return nil, declined()
		}
		status = outcome(paymentMethod)
		if str(form, "capture_method") == "manual" && status == "succeeded" {
			status = "requires_capture"
		}
	}
	intent := f.newPaymentIntent(amount, orDefault(str(form, "currency"), "usd"), customer, paymentMethod, status)
	if types := list(form, "payment_method_types"); types != nil {
		intent["payment_method_types"] = types
	}
	intent["metadata"] = metadata(nil, form)
	intent["description"] = nilIfEmpty(str(form, "description"))

	return intent, nil
}

func (f *Fake) paymentIntentAction(id, action string, form map[string]any) (any, *apiError) {
	intent, err := f.find("payment_intent", id)
	if err != nil {
		return nil, err
	}
	switch action {
	case "confirm":
		paymentMethod := str(form, "payment_method")
		if paymentMethod == "" {
			paymentMethod, _ = intent["payment_method"].(string)
		}
		intent["payment_method"] = nilIfEmpty(paymentMethod)
		if paymentMethod == CardDeclined {
			intent["status"] = "requires_payment_method"

			return nil, declined()
		}
		intent["status"] = outcome(paymentMethod)
		if intent["status"] == "succeeded" {
			f.paymentSucceeded(id)
		}
	case "capture":
		intent["status"] = "succeeded"
	case "cancel":
		intent["status"] = "canceled"
	default:
		return nil, invalid("Unknown payment intent action %s.", action)
	}

	return intent, nil
}

// paymentSucceeded marks the invoice the payment intent pays as paid, and
// its subscription active, as Stripe does.
func (f *Fake) paymentSucceeded(intentID string) {
	for _, invoice := range f.objects["invoice"] {
		for _, payment := range invoice["payments"].(map[string]any)["data"].([]any) {
			if payment.(map[string]any)["payment"].(map[string]any)["payment_intent"] != intentID {
				continue
			}
			invoice["status"], invoice["amount_paid"], invoice["amount_due"] = "paid", invoice["total"], 0
			if subscription := f.objects["subscription"][fmt.Sprint(invoice["subscription"])]; subscription != nil {
				if status := subscription["status"]; status == "incomplete" || status == "past_due" {
					subscription["status"] = "active"
				}
			}
		}
	}
}

func (f *Fake) createRefund(form map[string]any) (any, *apiError) {
	intent, err := f.find("payment_intent", str(form, "payment_intent"))
	if err != nil {
		return nil, err
	}
	amount := toInt(form["amount"])
	if amount == 0 {
		amount = toInt(intent["amount"])
	}

	return f.put("refund", map[string]any{
		"id": f.newID("re"), "object": "refund", "amount": amount, "currency": intent["currency"],
		"payment_intent": intent["id"], "status": "succeeded", "reason": nilIfEmpty(str(form, "reason")), "created": f.unix(),
	}), nil
}

// Subscriptions.

func (f *Fake) newItem(subscriptionID string, price map[string]any, form map[string]any, start, end int64) map[string]any {
	item := map[string]any{
		"id": f.newID("si"), "object": "subscription_item", "subscription": subscriptionID, "price": price,
		"current_period_start": start, "current_period_end": end, "tax_rates": taxRates(form),
		"metadata": metadata(nil, form),
	}
	if price["recurring"].(map[string]any)["usage_type"] != "metered" {
		quantity := int64(1)
		if has(form, "quantity") {
			quantity = toInt(form["quantity"])
		}
		item["quantity"] = quantity
	}

	return item
}

func taxRates(form map[string]any) []any {
	rates := []any{}
	for _, rate := range list(form, "tax_rates") {
		rates = append(rates, map[string]any{"id": rate, "object": "tax_rate", "inclusive": false, "percentage": 0})
	}

	return rates
}

func (f *Fake) createSubscription(form map[string]any) (any, *apiError) {
	customerID := str(form, "customer")
	if _, err := f.find("customer", customerID); err != nil {
		return nil, err
	}
	forms := list(form, "items")
	if len(forms) == 0 {
		return nil, invalid("Missing required param: items.")
	}
	now := f.now()
	start, end := now.Unix(), now.AddDate(0, 1, 0).Unix()
	id := f.newID("sub")
	var items []any
	for _, raw := range forms {
		itemForm, _ := raw.(map[string]any)
		price, err := f.find("price", str(itemForm, "price"))
		if err != nil {
			return nil, err
		}
		items = append(items, f.newItem(id, price, itemForm, start, end))
	}

	subscription := map[string]any{
		"id": id, "object": "subscription", "customer": customerID, "created": start,
		"items":    map[string]any{"object": "list", "data": items, "has_more": false},
		"metadata": metadata(nil, form), "cancel_at_period_end": false, "cancel_at": nil, "canceled_at": nil, "ended_at": nil,
		"trial_end": nil, "billing_mode": map[string]any{"type": orDefault(str(form, "billing_mode", "type"), "classic")},
		"collection_method": orDefault(str(form, "collection_method"), "charge_automatically"),
		"default_tax_rates": taxRates(map[string]any{"tax_rates": get(form, "default_tax_rates")}),
		"discounts":         f.discounts(form), "pending_update": nil, "status": "active", "latest_invoice": nil,
		"default_payment_method": nilIfEmpty(str(form, "default_payment_method")),
	}

	trialing := false
	if trialEnd := str(form, "trial_end"); trialEnd != "" && trialEnd != "now" {
		if end := toInt(trialEnd); end > start {
			subscription["trial_end"], subscription["status"] = end, "trialing"
			trialing = true
		}
	}

	paymentMethod := str(form, "default_payment_method")
	if paymentMethod == "" {
		paymentMethod = f.defaultPaymentMethod(customerID)
	}
	invoice := f.newInvoice(customerID, id, subscription["collection_method"].(string))
	invoice["lines"] = map[string]any{"object": "list", "data": f.subscriptionLines(items), "has_more": false}
	total := int64(0)
	if !trialing {
		total = linesTotal(invoice)
	}
	invoice["total"], invoice["subtotal"], invoice["amount_due"] = total, total, total

	switch {
	case trialing || total == 0:
		invoice["status"] = "paid"
	case subscription["collection_method"] == "send_invoice":
		invoice["status"] = "open"
	default:
		result := outcome(paymentMethod)
		if result != "succeeded" && str(form, "payment_behavior") == "error_if_incomplete" {
			return nil, declined()
		}
		intent := f.newPaymentIntent(total, "usd", customerID, paymentMethod, result)
		f.addPayment(invoice, intent)
		if result == "succeeded" {
			invoice["status"], invoice["amount_paid"], invoice["amount_due"] = "paid", total, 0
		} else {
			invoice["status"] = "open"
			subscription["status"] = "incomplete"
		}
	}
	subscription["latest_invoice"] = invoice["id"]
	f.put("subscription", subscription)

	return f.subscription(id)
}

func (f *Fake) discounts(form map[string]any) []any {
	discounts := []any{}
	for _, raw := range list(form, "discounts") {
		discount, _ := raw.(map[string]any)
		rendered := map[string]any{"id": f.newID("di"), "object": "discount", "promotion_code": nilIfEmpty(str(discount, "promotion_code"))}
		coupon := str(discount, "coupon")
		if code := f.objects["promotion_code"][str(discount, "promotion_code")]; code != nil {
			coupon = str(code, "promotion", "coupon")
		}
		rendered["source"] = map[string]any{"type": "coupon", "coupon": nilIfEmpty(coupon)}
		discounts = append(discounts, rendered)
	}

	return discounts
}

func (f *Fake) subscriptionLines(items []any) []any {
	lines := []any{}
	for _, raw := range items {
		item := raw.(map[string]any)
		price := item["price"].(map[string]any)
		quantity := toInt(item["quantity"])
		lines = append(lines, map[string]any{
			"id": f.newID("il"), "object": "line_item", "amount": toInt(price["unit_amount"]) * quantity, "quantity": quantity,
			"currency": price["currency"], "description": fmt.Sprintf("%d × %s", quantity, price["id"]),
			"pricing": map[string]any{"type": "price_details", "price_details": map[string]any{"price": price["id"], "product": price["product"]}},
		})
	}

	return lines
}

func linesTotal(invoice map[string]any) int64 {
	var total int64
	for _, line := range invoice["lines"].(map[string]any)["data"].([]any) {
		total += toInt(line.(map[string]any)["amount"])
	}

	return total
}

// subscription renders a subscription, expanding its latest invoice.
func (f *Fake) subscription(id string) (map[string]any, *apiError) {
	subscription, err := f.find("subscription", id)
	if err != nil {
		return nil, err
	}
	rendered := shallowCopy(subscription)
	if invoiceID, ok := subscription["latest_invoice"].(string); ok {
		rendered["latest_invoice"] = f.renderInvoice(f.objects["invoice"][invoiceID])
	}

	return rendered, nil
}

func (f *Fake) subscriptionItems(subscription map[string]any) []any {
	return subscription["items"].(map[string]any)["data"].([]any)
}

func (f *Fake) setSubscriptionItems(subscription map[string]any, items []any) {
	subscription["items"] = map[string]any{"object": "list", "data": items, "has_more": false}
}

func (f *Fake) updateSubscription(id string, form map[string]any) (any, *apiError) {
	subscription, err := f.find("subscription", id)
	if err != nil {
		return nil, err
	}
	if subscription["status"] == "canceled" {
		return nil, invalid("A canceled subscription can only update its cancellation_details and metadata.")
	}
	items := f.subscriptionItems(subscription)
	start, end := f.unix(), f.now().AddDate(0, 1, 0).Unix()
	if len(items) > 0 {
		start, end = toInt(items[0].(map[string]any)["current_period_start"]), toInt(items[0].(map[string]any)["current_period_end"])
	}
	for _, raw := range list(form, "items") {
		itemForm, _ := raw.(map[string]any)
		itemID := str(itemForm, "id")
		if itemID == "" {
			price, err := f.find("price", str(itemForm, "price"))
			if err != nil {
				return nil, err
			}
			items = append(items, f.newItem(id, price, itemForm, start, end))

			continue
		}
		index := -1
		for i, item := range items {
			if item.(map[string]any)["id"] == itemID {
				index = i
			}
		}
		if index < 0 {
			return nil, missing("subscription_item", itemID)
		}
		if str(itemForm, "deleted") == "true" {
			items = append(items[:index], items[index+1:]...)

			continue
		}
		if err := f.changeItem(items[index].(map[string]any), itemForm); err != nil {
			return nil, err
		}
	}
	f.setSubscriptionItems(subscription, items)

	if value := str(form, "cancel_at_period_end"); value != "" {
		subscription["cancel_at_period_end"] = value == "true"
		subscription["cancel_at"] = nil
		if value == "true" {
			subscription["cancel_at"] = end
		}
	}
	if value := str(form, "cancel_at"); value != "" {
		subscription["cancel_at"], subscription["cancel_at_period_end"] = toInt(value), false
	}
	switch value := str(form, "trial_end"); {
	case value == "now":
		subscription["trial_end"] = nil
		if subscription["status"] == "trialing" {
			subscription["status"] = "active"
		}
	case value != "":
		subscription["trial_end"] = toInt(value)
		if toInt(value) > f.unix() {
			subscription["status"] = "trialing"
		}
	}
	if _, ok := form["metadata"]; ok {
		subscription["metadata"] = metadata(subscription["metadata"], form)
	}
	if _, ok := form["discounts"]; ok {
		subscription["discounts"] = f.discounts(form)
	}
	if _, ok := form["default_tax_rates"]; ok {
		subscription["default_tax_rates"] = taxRates(map[string]any{"tax_rates": get(form, "default_tax_rates")})
	}

	return f.subscription(id)
}

func (f *Fake) changeItem(item map[string]any, form map[string]any) *apiError {
	if priceID := str(form, "price"); priceID != "" {
		price, err := f.find("price", priceID)
		if err != nil {
			return err
		}
		item["price"] = price
		if price["recurring"].(map[string]any)["usage_type"] == "metered" {
			delete(item, "quantity")
		} else if _, ok := item["quantity"]; !ok {
			item["quantity"] = int64(1)
		}
	}
	if has(form, "quantity") {
		item["quantity"] = toInt(form["quantity"])
	}
	if _, ok := form["tax_rates"]; ok {
		item["tax_rates"] = taxRates(form)
	}

	return nil
}

func (f *Fake) cancelSubscription(id string, form map[string]any) (any, *apiError) {
	subscription, err := f.find("subscription", id)
	if err != nil {
		return nil, err
	}
	now := f.unix()
	subscription["status"], subscription["canceled_at"], subscription["ended_at"] = "canceled", now, now
	if str(form, "invoice_now") == "true" {
		invoice := f.newInvoice(fmt.Sprint(subscription["customer"]), id, "charge_automatically")
		invoice["status"] = "paid"
		subscription["latest_invoice"] = invoice["id"]
	}

	return f.subscription(id)
}

func (f *Fake) createSubscriptionItem(form map[string]any) (any, *apiError) {
	subscription, err := f.find("subscription", str(form, "subscription"))
	if err != nil {
		return nil, err
	}
	price, err := f.find("price", str(form, "price"))
	if err != nil {
		return nil, err
	}
	items := f.subscriptionItems(subscription)
	start, end := f.unix(), f.now().AddDate(0, 1, 0).Unix()
	if len(items) > 0 {
		start, end = toInt(items[0].(map[string]any)["current_period_start"]), toInt(items[0].(map[string]any)["current_period_end"])
	}
	item := f.newItem(subscription["id"].(string), price, form, start, end)
	f.setSubscriptionItems(subscription, append(items, item))

	return item, nil
}

func (f *Fake) subscriptionItem(method, id string, form map[string]any) (any, *apiError) {
	for _, subscription := range f.objects["subscription"] {
		items := f.subscriptionItems(subscription)
		for i, raw := range items {
			item := raw.(map[string]any)
			if item["id"] != id {
				continue
			}
			switch method {
			case http.MethodGet:
				return item, nil
			case http.MethodDelete:
				f.setSubscriptionItems(subscription, append(items[:i:i], items[i+1:]...))

				return map[string]any{"id": id, "object": "subscription_item", "deleted": true}, nil
			}
			if err := f.changeItem(item, form); err != nil {
				return nil, err
			}

			return item, nil
		}
	}

	return nil, missing("subscription_item", id)
}

// Usage.

func (f *Fake) createMeterEvent(form map[string]any) map[string]any {
	timestamp, _ := form["timestamp"].(string)
	if timestamp == "" {
		timestamp = f.now().UTC().Format(time.RFC3339)
	}
	payload, _ := form["payload"].(map[string]any)
	event := map[string]any{
		"object": "v2.billing.meter_event", "event_name": form["event_name"], "identifier": form["identifier"],
		"payload": payload, "timestamp": timestamp, "created": f.now().UTC().Format(time.RFC3339), "livemode": false,
	}
	identifier, _ := form["identifier"].(string)
	event["id"] = orDefault(identifier, f.newID("mtrevt"))
	f.put("v2.billing.meter_event", event)

	return event
}

func (f *Fake) eventSummaries(meterID string, form map[string]any) (any, *apiError) {
	meter, err := f.find("billing.meter", meterID)
	if err != nil {
		return nil, err
	}
	start, end := toInt(form["start_time"]), toInt(form["end_time"])
	var total float64
	for _, id := range f.order["v2.billing.meter_event"] {
		event := f.objects["v2.billing.meter_event"][id]
		payload, _ := event["payload"].(map[string]any)
		if event["event_name"] != meter["event_name"] || payload["stripe_customer_id"] != str(form, "customer") {
			continue
		}
		at, _ := time.Parse(time.RFC3339, fmt.Sprint(event["timestamp"]))
		if at.Unix() < start || (end > 0 && at.Unix() > end) {
			continue
		}
		value, _ := strconv.ParseFloat(fmt.Sprint(payload["value"]), 64)
		total += value
	}

	return listObject([]any{map[string]any{
		"id": f.newID("mtrusg"), "object": "billing.meter_event_summary", "aggregated_value": total,
		"start_time": start, "end_time": end, "meter": meterID, "livemode": false,
	}}), nil
}

// Checkout and the billing portal.

func (f *Fake) createCheckoutSession(form map[string]any) map[string]any {
	id := f.newID("cs")
	session := map[string]any{
		"id": id, "object": "checkout.session", "url": "https://checkout.stripe.com/c/pay/" + id,
		"mode": str(form, "mode"), "customer": nilIfEmpty(str(form, "customer")), "status": "open",
		"success_url": nilIfEmpty(str(form, "success_url")), "cancel_url": nilIfEmpty(str(form, "cancel_url")),
		"return_url": nilIfEmpty(str(form, "return_url")), "ui_mode": orDefault(str(form, "ui_mode"), "hosted_page"),
		"metadata": metadata(nil, form), "client_secret": nil,
	}
	if session["ui_mode"] != "hosted_page" {
		session["client_secret"], session["url"] = id+"_secret_fake", nil
	}

	return f.put("checkout.session", session)
}

func (f *Fake) createPortalSession(form map[string]any) map[string]any {
	id := f.newID("bps")

	return f.put("billing_portal.session", map[string]any{
		"id": id, "object": "billing_portal.session", "customer": str(form, "customer"),
		"return_url": str(form, "return_url"), "url": "https://billing.stripe.com/p/session/" + id,
	})
}

func (f *Fake) createWebhookEndpoint(form map[string]any) map[string]any {
	return f.put("webhook_endpoint", map[string]any{
		"id": f.newID("we"), "object": "webhook_endpoint", "url": str(form, "url"), "enabled_events": list(form, "enabled_events"),
		"api_version": nilIfEmpty(str(form, "api_version")), "status": "enabled", "secret": "whsec_cashiertest",
	})
}

func (f *Fake) updateWebhookEndpoint(id string, form map[string]any) (any, *apiError) {
	endpoint, err := f.find("webhook_endpoint", id)
	if err != nil {
		return nil, err
	}
	if value := str(form, "disabled"); value != "" {
		endpoint["status"] = map[bool]string{true: "disabled", false: "enabled"}[value == "true"]
	}

	return endpoint, nil
}
